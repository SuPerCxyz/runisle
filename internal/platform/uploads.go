package platform

import (
	"context"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const maxUploadChunks = 4096

type MissingChunk struct {
	Index int `json:"index"`
	ObjectRef
}

type Upload struct {
	ID                  string         `json:"upload_id"`
	ProjectID           string         `json:"project_id"`
	ExpiresAt           time.Time      `json:"expires_at"`
	MissingChunks       []MissingChunk `json:"missing_chunks"`
	RequiredUploadBytes int64          `json:"required_upload_bytes"`
}

type uploadRecord struct {
	Upload
	chunks []ObjectRef
}

type queryRows interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func missingChunks(ctx context.Context, query queryRows, store *objectAccess, actor Actor, upload uploadRecord) (Upload, error) {
	requested := make([]string, 0, len(upload.chunks))
	for _, ref := range upload.chunks {
		requested = append(requested, ref.SHA256)
	}
	rows, err := query.Query(ctx, `SELECT digest,size_bytes FROM project_objects WHERE tenant_id=$1 AND project_id=$2 AND digest=ANY($3)`,
		actor.TenantID, upload.ProjectID, requested)
	if err != nil {
		return Upload{}, err
	}
	defer rows.Close()
	present := make(map[string]int64, len(requested))
	for rows.Next() {
		var ref ObjectRef
		if err := rows.Scan(&ref.SHA256, &ref.Size); err != nil {
			return Upload{}, err
		}
		present[ref.SHA256] = ref.Size
	}
	if err := rows.Err(); err != nil {
		return Upload{}, err
	}
	rows.Close()
	upload.MissingChunks = make([]MissingChunk, 0)
	for i, ref := range upload.chunks {
		size, exists := present[ref.SHA256]
		if exists && size != ref.Size {
			return Upload{}, conflicts("CONTENT_CONFLICT", "Object digest is already bound to a different size.")
		}
		available := false
		if exists {
			available, err = store.verified(ctx, actor.TenantID, ref)
			if err != nil {
				return Upload{}, err
			}
		}
		if !available {
			upload.MissingChunks = append(upload.MissingChunks, MissingChunk{Index: i, ObjectRef: ref})
			upload.RequiredUploadBytes += ref.Size
		}
	}
	return upload.Upload, nil
}

func (s *Service) BeginUpload(ctx context.Context, cmd Command, projectID string, chunks []ObjectRef) (Upload, error) {
	if _, err := s.objectStore(); err != nil {
		return Upload{}, err
	}
	if !ValidID(projectID) || len(chunks) == 0 || len(chunks) > maxUploadChunks {
		return Upload{}, Invalid("A project and a bounded chunk list are required.")
	}
	seen := make(map[string]bool, len(chunks))
	for _, chunk := range chunks {
		if !chunk.valid() || seen[chunk.SHA256] {
			return Upload{}, Invalid("Each chunk must have a unique SHA-256 and a supported size.")
		}
		seen[chunk.SHA256] = true
	}
	upload, err := mutate(ctx, s, cmd, "storage.upload", []any{projectID, chunks}, func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, projectID)
	}, func(tx pgx.Tx, actor Actor) (Upload, error) {
		var state string
		if err := tx.QueryRow(ctx, `SELECT state FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, projectID).Scan(&state); err != nil {
			return Upload{}, err
		}
		if state != "active" {
			return Upload{}, conflicts("INVALID_STATE", "Only active projects accept uploads.")
		}
		upload := uploadRecord{Upload: Upload{ID: NewID("upload"), ProjectID: projectID}, chunks: chunks}
		err := tx.QueryRow(ctx, `INSERT INTO uploads(tenant_id,id,project_id,user_id,chunks,expires_at,creator_key_id)
			VALUES($1,$2,$3,$4,$5,clock_timestamp()+interval '30 minutes',$6) RETURNING expires_at`,
			actor.TenantID, upload.ID, projectID, actor.UserID, chunks, actor.KeyID).Scan(&upload.ExpiresAt)
		if err != nil {
			return Upload{}, err
		}
		return upload.Upload, nil
	})
	if err != nil {
		return Upload{}, err
	}
	return s.GetUpload(ctx, cmd.Actor, upload.ID)
}

const uploadFields = `SELECT u.id,u.project_id,u.expires_at,u.chunks FROM uploads u JOIN projects p
	ON p.tenant_id=u.tenant_id AND p.id=u.project_id WHERE u.tenant_id=$1 AND u.user_id=$2 AND u.id=$4
	AND u.expires_at>clock_timestamp() AND p.state='active' AND ` + writeProjectPermission

func scanUpload(row pgx.Row) (uploadRecord, error) {
	var upload uploadRecord
	err := row.Scan(&upload.ID, &upload.ProjectID, &upload.ExpiresAt, &upload.chunks)
	return upload, visibleError(err)
}

func (s *Service) GetUpload(ctx context.Context, actor Actor, id string) (Upload, error) {
	if !ValidID(id) {
		return Upload{}, Invalid("Invalid upload ID.")
	}
	store, err := s.objectStore()
	if err != nil {
		return Upload{}, err
	}
	upload, err := scanUpload(s.pool.QueryRow(ctx, uploadFields, actor.TenantID, actor.UserID, actor.Role, id))
	if err != nil {
		return Upload{}, err
	}
	result, err := missingChunks(ctx, s.pool, store, actor, upload)
	if err != nil {
		return Upload{}, err
	}
	// 读取对象可能跨越撤权或上传到期，返回缺块明细前重新检查。
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		_, current, err := lockUpload(ctx, tx, Command{Actor: actor}, id)
		if err != nil {
			return err
		}
		if current.ProjectID != upload.ProjectID || !current.ExpiresAt.Equal(upload.ExpiresAt) || !slices.Equal(current.chunks, upload.chunks) {
			return NotFound()
		}
		_, err = currentActor(ctx, tx, actor)
		return err
	})
	if err != nil {
		return Upload{}, err
	}
	return result, nil
}

func (s *Service) PutChunk(ctx context.Context, cmd Command, uploadID string, index int, data io.Reader) error {
	store, err := s.objectStore()
	if err != nil {
		return err
	}
	if !ValidID(uploadID) || index < 0 || index >= maxUploadChunks {
		return Invalid("Invalid chunk position.")
	}
	ref, reservation, err := s.reserveChunk(ctx, cmd, uploadID, index, store)
	if err != nil {
		return err
	}
	if reservation == "" {
		if err := verifyUpload(ctx, ref, data, io.Discard); err != nil {
			return err
		}
	} else if err := store.stage(ctx, cmd.Actor.TenantID, reservation, ref, data); err != nil {
		s.discardStaging(ctx, cmd.Actor.TenantID, reservation)
		return err
	}
	return s.commitChunk(ctx, cmd, uploadID, index, reservation, ref, store)
}

func lockUpload(ctx context.Context, tx pgx.Tx, cmd Command, id string) (Actor, uploadRecord, error) {
	actor, err := currentActor(ctx, tx, cmd.Actor)
	if err != nil {
		return Actor{}, uploadRecord{}, err
	}
	upload, err := scanUpload(tx.QueryRow(ctx, uploadFields, actor.TenantID, actor.UserID, actor.Role, id))
	if err != nil {
		return Actor{}, uploadRecord{}, err
	}
	if err := authorizeProject(ctx, tx, actor, upload.ProjectID, ` FOR SHARE OF p`); err != nil {
		return Actor{}, uploadRecord{}, err
	}
	upload, err = scanUpload(tx.QueryRow(ctx, uploadFields+` FOR KEY SHARE OF u`, actor.TenantID, actor.UserID, actor.Role, id))
	return actor, upload, err
}

func (s *Service) commitChunk(ctx context.Context, cmd Command, uploadID string, index int, reservation string, ref ObjectRef, store *objectAccess) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		actor, upload, err := lockUpload(ctx, tx, cmd, uploadID)
		if err != nil {
			return err
		}
		if index >= len(upload.chunks) || upload.chunks[index] != ref {
			return NotFound()
		}
		if _, err := lockStorageBudget(ctx, tx, actor.TenantID); err != nil {
			return err
		}
		if !upload.ExpiresAt.After(time.Now()) {
			return NotFound()
		}
		if reservation != "" {
			var live bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM object_upload_reservations
				WHERE tenant_id=$1 AND id=$2 AND upload_id=$3 AND digest=$4 AND expires_at>clock_timestamp())`,
				actor.TenantID, reservation, uploadID, ref.SHA256).Scan(&live); err != nil {
				return err
			}
			if !live {
				return conflicts("UPLOAD_EXPIRED", "The content reservation has expired.")
			}
		}
		healthy, err := store.verified(ctx, actor.TenantID, ref)
		if err != nil {
			return err
		}
		if !healthy {
			if reservation == "" {
				return conflicts("NEEDS_SYNC", "Stored content changed. Retry the same upload with the original bytes.")
			}
			if err := store.publishObject(ctx, actor.TenantID, reservation, ref); err != nil {
				return err
			}
		} else if reservation != "" {
			if err := store.remove(ctx, actor.TenantID, reservation); err != nil {
				return err
			}
		}
		// I/O may have outlived a key or reservation even while row locks prevent revocation.
		if _, err := currentActor(ctx, tx, actor); err != nil {
			return err
		}
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM uploads WHERE tenant_id=$1 AND id=$2 AND expires_at>clock_timestamp())
        AND ($3::text='' OR EXISTS (SELECT 1 FROM object_upload_reservations WHERE tenant_id=$1 AND id=$3 AND upload_id=$2 AND expires_at>clock_timestamp()))`, actor.TenantID, uploadID, reservation).Scan(&active); err != nil {
			return err
		}
		if !active {
			return conflicts("UPLOAD_EXPIRED", "The content reservation has expired.")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO content_objects(tenant_id,digest,size_bytes) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`,
			actor.TenantID, ref.SHA256, ref.Size); err != nil {
			return err
		}
		var size int64
		if err := tx.QueryRow(ctx, `SELECT size_bytes FROM content_objects WHERE tenant_id=$1 AND digest=$2`, actor.TenantID, ref.SHA256).Scan(&size); err != nil {
			return err
		}
		if size != ref.Size {
			return errors.New("inconsistent immutable object metadata")
		}
		if cmd.fetchScope != "" {
			_, err = tx.Exec(ctx, `INSERT INTO remote_fetch_staged(tenant_id,project_id,scope_hash,digest,size_bytes) VALUES($1,$2,$3,$4,$5) ON CONFLICT (tenant_id,project_id,scope_hash,digest) DO UPDATE SET expires_at=excluded.expires_at`, actor.TenantID, upload.ProjectID, cmd.fetchScope, ref.SHA256, ref.Size)
		} else {
			_, err = tx.Exec(ctx, `INSERT INTO project_objects(tenant_id,project_id,digest,size_bytes) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
				actor.TenantID, upload.ProjectID, ref.SHA256, ref.Size)
		}
		if err != nil || reservation == "" {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM object_upload_reservations WHERE tenant_id=$1 AND id=$2`, actor.TenantID, reservation)
		return err
	})
}
