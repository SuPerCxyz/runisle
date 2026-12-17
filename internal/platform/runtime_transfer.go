package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestarchive"
)

var exportFileID = regexp.MustCompile(`^guest-export_[a-z2-7]{26}$`)

type UploadArtifact struct {
	ID        string     `json:"artifact_id"`
	Size      int64      `json:"size_bytes"`
	SHA256    string     `json:"sha256"`
	ExpiresAt *time.Time `json:"expires_at"`
}

type GuestUpload struct {
	Path       string  `json:"path"`
	ArtifactID string  `json:"artifact_id"`
	Expected   *string `json:"expected_sha256"`
	Version    *int    `json:"expected_version,omitempty"`
}

func (s *Service) HasGuestTransfers(actor Actor) bool {
	return s.objects != nil && s.HasGuestFiles(actor)
}

// A single validated upload is the artifact. Neither a content hash nor a
// guessed project object grants authority to publish a Guest file.
func authorizeArtifact(ctx context.Context, tx pgx.Tx, cmd Command, id, project string, sealed bool) (UploadArtifact, error) {
	actor, upload, err := lockUpload(ctx, tx, cmd, id)
	if err != nil {
		return UploadArtifact{}, err
	}
	if project != "" && upload.ProjectID != project {
		return UploadArtifact{}, NotFound()
	}
	if len(upload.chunks) != 1 || !upload.chunks[0].valid() {
		return UploadArtifact{}, Invalid("A file artifact requires one chunk of up to 8 MiB.")
	}
	ref := upload.chunks[0]
	var ready bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM project_objects p WHERE p.tenant_id=u.tenant_id AND p.project_id=u.project_id
   AND p.digest=$4 AND p.size_bytes=$5) FROM uploads u WHERE u.tenant_id=$1 AND u.id=$2 AND u.creator_key_id=$3
   AND (NOT $6::bool OR u.completed_at IS NOT NULL) AND u.expires_at>clock_timestamp()`,
		actor.TenantID, id, actor.KeyID, ref.SHA256, ref.Size, sealed).Scan(&ready)
	if err != nil {
		return UploadArtifact{}, visibleError(err)
	}
	if !ready {
		return UploadArtifact{}, conflicts("UPLOAD_INCOMPLETE", "Upload the verified file before completing this artifact.")
	}
	return UploadArtifact{ID: id, SHA256: ref.SHA256, Size: ref.Size, ExpiresAt: &upload.ExpiresAt}, nil
}

func (s *Service) CompleteFileUpload(ctx context.Context, cmd Command, id string) (UploadArtifact, error) {
	if !ValidID(id) {
		return UploadArtifact{}, Invalid("Invalid upload ID.")
	}
	if _, err := s.objectStore(); err != nil {
		return UploadArtifact{}, err
	}
	var artifact UploadArtifact
	return mutate(ctx, s, cmd, "storage.upload.complete", []string{cmd.Actor.KeyID, id}, func(tx pgx.Tx, actor Actor) error {
		var err error
		artifact, err = authorizeArtifact(ctx, tx, cmd, id, "", false)
		if err != nil {
			return err
		}
		ok, err := s.objects.verified(ctx, actor.TenantID, ObjectRef{SHA256: artifact.SHA256, Size: artifact.Size})
		if err != nil {
			return err
		}
		if !ok {
			return conflicts("UPLOAD_INCOMPLETE", "The stored file is unavailable or corrupt.")
		}
		return nil
	}, func(tx pgx.Tx, actor Actor) (UploadArtifact, error) {
		tag, err := tx.Exec(ctx, `UPDATE uploads SET completed_at=coalesce(completed_at,clock_timestamp()) WHERE tenant_id=$1 AND id=$2
     AND creator_key_id=$3 AND expires_at>clock_timestamp()`, actor.TenantID, id, actor.KeyID)
		if err != nil {
			return UploadArtifact{}, err
		}
		if tag.RowsAffected() != 1 {
			return UploadArtifact{}, NotFound()
		}
		return artifact, audit(ctx, tx, cmd, "storage.upload.complete", id, "ready")
	})
}

func (s *Service) UploadSandboxFile(ctx context.Context, cmd Command, id string, input GuestUpload) (Operation, error) {
	if _, err := s.objectStore(); err != nil {
		return Operation{}, err
	}
	if !ValidID(input.ArtifactID) || !validGuestFile(input.Path) || input.Expected != nil && !digestPattern.MatchString(*input.Expected) {
		return Operation{}, Invalid("A private upload, authorized path and expected file digest are required.")
	}
	const action = "sandbox.file.upload"
	var artifact UploadArtifact
	// A saved copy follows its owner, whereas an upload follows the issuing Key.
	saved := exportFileID.MatchString(input.ArtifactID)
	keyID := cmd.Actor.KeyID
	if saved {
		keyID = ""
	}
	return mutate(ctx, s, cmd, action, []any{id, input, keyID}, func(tx pgx.Tx, actor Actor) error {
		if err := authorizeGuestWrite(ctx, tx, actor, id, nil); err != nil {
			return err
		}
		b, err := readOwnSandbox(ctx, tx, actor, id, false)
		if err != nil {
			return err
		}
		if saved {
			// Live exports have a similar ID but no row in this private collection.
			err = tx.QueryRow(ctx, "SELECT a.id,a.digest,a.size_bytes,a.expires_at"+artifactSelect+
				" AND a.ready AND a.id=$4 AND a.project_id=$5 AND p.state='active' FOR SHARE OF a",
				actor.TenantID, actor.UserID, actor.Role, input.ArtifactID, b.ProjectID).
				Scan(&artifact.ID, &artifact.SHA256, &artifact.Size, &artifact.ExpiresAt)
			return visibleError(err)
		}
		artifact, err = authorizeArtifact(ctx, tx, cmd, input.ArtifactID, b.ProjectID, true)
		return err
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		operationCtx := ctx
		if artifact.ExpiresAt != nil {
			var cancel context.CancelFunc
			operationCtx, cancel = context.WithDeadline(ctx, *artifact.ExpiresAt)
			defer cancel()
		}
		var data bytes.Buffer
		var err error
		if saved {
			if artifact.Size > MaxObjectSize {
				return Operation{}, Unsupported("Saved artifacts larger than 8 MiB cannot be copied into a sandbox. Download them and upload in 8 MiB chunks instead.")
			}
			reader, openErr := s.objects.openArtifactRange(operationCtx, actor.TenantID, artifact.ID, artifact.Size, 0, artifact.Size)
			if openErr != nil {
				if errors.Is(openErr, errObjectCorrupt) || errors.Is(openErr, errObjectUnavailable) {
					return Operation{}, conflicts("ARTIFACT_UNVERIFIED", "The saved file could not be verified.")
				}
				return Operation{}, openErr
			}
			content, readErr := io.ReadAll(io.LimitReader(operationCtxReader{operationCtx, reader}, artifact.Size+1))
			closeErr := reader.Close()
			err = errors.Join(readErr, closeErr)
			if err == nil && (int64(len(content)) != artifact.Size || guestarchive.FileDigest(content) != artifact.SHA256) {
				err = errObjectCorrupt
			}
			if err == nil {
				_, _ = data.Write(content)
			}
			if errors.Is(err, errObjectCorrupt) || errors.Is(err, errObjectUnavailable) {
				return Operation{}, conflicts("ARTIFACT_UNVERIFIED", "The saved file could not be verified.")
			}
		} else {
			err = s.objects.readFile(operationCtx, actor.TenantID, File{SHA256: artifact.SHA256, Size: artifact.Size}, &data)
			if errors.Is(err, errObjectUnavailable) {
				return Operation{}, conflicts("UPLOAD_INCOMPLETE", "The stored file is unavailable or corrupt.")
			}
		}
		if err != nil {
			return Operation{}, err
		}
		file := SandboxFileInput{Path: input.Path, ExpectedSHA256: input.Expected, Version: input.Version}
		b, _, err := s.applyGuestWrite(ctx, tx, actor, cmd, id, action, keyID, file, data.Bytes())
		if err != nil {
			return Operation{}, err
		}
		return completedSandboxOperation(ctx, tx, cmd, b, action)
	})
}

func (s *Service) DownloadSandboxFile(ctx context.Context, cmd Command, id, path string, maxBytes int64) (WorkspaceExport, error) {
	if _, err := s.objectStore(); err != nil {
		return WorkspaceExport{}, err
	}
	if !validGuestFile(path) || maxBytes < 1 || maxBytes > 10<<30 {
		return WorkspaceExport{}, Invalid("A valid Guest path and file limit are required.")
	}
	var artifact WorkspaceExport
	var data []byte
	var staged bool
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		b, file, err := s.guestFileRead(ctx, tx, actor, id, path, 0, int(min(maxBytes, guestarchive.MaxArtifactFileBytes)))
		if err != nil {
			return err
		}
		if file.Truncated || file.Size > maxBytes {
			return &Error{Code: "GUEST_FILE_LIMIT", Message: "The complete file exceeds the requested limit or 8 MiB.", Status: 422}
		}
		quota, err := lockStorageBudget(ctx, tx, actor.TenantID)
		if err != nil {
			return err
		}
		pathHash := guestarchive.FileDigest([]byte(path))
		var ready bool
		err = tx.QueryRow(ctx, `SELECT id,size_bytes,digest,expires_at,ready FROM runtime_file_exports WHERE tenant_id=$1 AND sandbox_id=$2
      AND owner_id=$3 AND key_id=$4 AND incarnation_id=$5 AND ownership_generation=$6 AND path_hash=$7 AND digest=$8
      AND expires_at>clock_timestamp() ORDER BY expires_at DESC LIMIT 1 FOR SHARE`, actor.TenantID, id, actor.UserID, actor.KeyID,
			b.Readiness.IncarnationID, b.Ownership, pathHash, file.SHA256).Scan(&artifact.ID, &artifact.Size, &artifact.SHA256, &artifact.ExpiresAt, &ready)
		if err == nil {
			if !ready {
				return conflicts("SANDBOX_BUSY", "This file is currently being exported.")
			}
			if _, err := s.loadFileExport(ctx, actor.TenantID, artifact); err != nil {
				return err
			}
			if _, _, _, err := authorizeFileExport(ctx, tx, actor, id, artifact.ID, true); err != nil {
				return err
			}
			return record(ctx, tx, cmd, &b.ProjectID, nil, "sandbox.file.download", artifact.ID, "reused")
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := reserveStorageBytes(ctx, tx, actor.TenantID, quota, file.Size, false); err != nil {
			return err
		}
		data = file.Content
		staged = true
		return tx.QueryRow(ctx, `INSERT INTO runtime_file_exports(tenant_id,id,project_id,sandbox_id,owner_id,key_id,incarnation_id,ownership_generation,path_hash,size_bytes,digest,expires_at)
    VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,LEAST(clock_timestamp()+interval '2 minutes',$12::timestamptz))
    RETURNING id,size_bytes,digest,expires_at`, actor.TenantID, NewID("guest-export"), b.ProjectID, id, actor.UserID, actor.KeyID, b.Readiness.IncarnationID,
			b.Ownership, pathHash, file.Size, file.SHA256, b.activityDeadline()).Scan(&artifact.ID, &artifact.Size, &artifact.SHA256, &artifact.ExpiresAt)
	})
	if err != nil {
		return WorkspaceExport{}, err
	}
	if staged {
		err = s.transaction(ctx, func(tx pgx.Tx) error {
			actor, b, _, err := authorizeFileExport(ctx, tx, cmd.Actor, id, artifact.ID, false)
			if err != nil {
				return err
			}
			ref := ObjectRef{SHA256: artifact.SHA256, Size: artifact.Size}
			if err := s.objects.stage(ctx, actor.TenantID, artifact.ID, ref, bytes.NewReader(data)); err != nil {
				return err
			}
			actor, b, _, err = authorizeFileExport(ctx, tx, actor, id, artifact.ID, false)
			if err != nil {
				return err
			}
			err = tx.QueryRow(ctx, `UPDATE runtime_file_exports SET ready=true,expires_at=LEAST(clock_timestamp()+interval '15 minutes',$3::timestamptz)
       WHERE tenant_id=$1 AND id=$2 AND NOT ready AND expires_at>clock_timestamp() AND $3::timestamptz>clock_timestamp() RETURNING expires_at`,
				actor.TenantID, artifact.ID, b.activityDeadline()).Scan(&artifact.ExpiresAt)
			if err != nil {
				return visibleError(err)
			}
			return record(ctx, tx, cmd, &b.ProjectID, nil, "sandbox.file.download", artifact.ID, "ready")
		})
		if err != nil {
			return WorkspaceExport{}, err
		}
	}
	artifact.URI = "microvm://sandbox/" + id + "/exports/" + artifact.ID
	return artifact, nil
}

func authorizeFileExport(ctx context.Context, tx pgx.Tx, actor Actor, id, artifactID string, ready bool) (Actor, sandboxRecord, WorkspaceExport, error) {
	var result WorkspaceExport
	actor, err := currentActor(ctx, tx, actor)
	if err != nil {
		return actor, sandboxRecord{}, result, err
	}
	b, err := readOwnSandbox(ctx, tx, actor, id, true)
	if err != nil {
		return actor, b, result, err
	}
	if b.ParentTestOperation != nil || b.canExecute() != nil || !exportFileID.MatchString(artifactID) {
		return actor, b, result, NotFound()
	}
	if err := verifyPowerSession(ctx, tx, actor, b); err != nil {
		return actor, b, result, err
	}
	err = tx.QueryRow(ctx, `SELECT id,size_bytes,digest,expires_at FROM runtime_file_exports
   WHERE tenant_id=$1 AND id=$2 AND sandbox_id=$3 AND project_id=$4 AND owner_id=$5 AND key_id=$6 AND incarnation_id=$7 AND ownership_generation=$8
   AND expires_at>clock_timestamp() AND ready=$9 FOR NO KEY UPDATE`,
		actor.TenantID, artifactID, id, b.ProjectID, actor.UserID, actor.KeyID, b.Readiness.IncarnationID, b.Ownership, ready).Scan(&result.ID, &result.Size, &result.SHA256, &result.ExpiresAt)
	if err != nil {
		return actor, b, result, visibleError(err)
	}
	return actor, b, result, nil
}

func (s *Service) loadFileExport(ctx context.Context, tenant string, artifact WorkspaceExport) ([]byte, error) {
	ref := ObjectRef{SHA256: artifact.SHA256, Size: artifact.Size}
	if !exportFileID.MatchString(artifact.ID) {
		return nil, NotFound()
	}
	var data bytes.Buffer
	if err := s.objects.read(ctx, objectKey{tenant, artifact.ID}, ref, &data); err != nil {
		if err == errObjectCorrupt {
			return nil, conflicts("GUEST_FILE_UNVERIFIED", "The stored file failed size or digest verification.")
		}
		if errors.Is(err, errObjectUnavailable) {
			return nil, NotFound()
		}
		return nil, err
	}
	if !time.Now().Before(artifact.ExpiresAt) {
		return nil, NotFound()
	}
	return data.Bytes(), nil
}

func (s *Service) OpenSandboxFile(ctx context.Context, cmd Command, id, artifactID string, maxBytes int64) ([]byte, error) {
	if _, err := s.objectStore(); err != nil {
		return nil, err
	}
	var content []byte
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		actor, b, artifact, err := authorizeFileExport(ctx, tx, cmd.Actor, id, artifactID, true)
		if err != nil {
			return err
		}
		if maxBytes > 0 && artifact.Size > maxBytes {
			return Unsupported("Use the authenticated HTTP attachment endpoint for this file size.")
		}
		content, err = s.loadFileExport(ctx, actor.TenantID, artifact)
		if err != nil {
			return err
		}
		if _, _, _, err := authorizeFileExport(ctx, tx, actor, id, artifactID, true); err != nil {
			return err
		}
		return record(ctx, tx, cmd, &b.ProjectID, nil, "sandbox.file.download.read", artifactID, "read")
	})
	if err != nil {
		return nil, err
	}
	return content, nil
}

type operationCtxReader struct {
	ctx context.Context
	r   io.Reader
}

func (r operationCtxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func (s *Service) cleanupExpiredGuestTransfers(ctx context.Context) error {
	for _, table := range []string{"runtime_file_exports", "sandbox_artifacts"} {
		if err := s.expireExportTable(ctx, table); err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) expireExportTable(ctx context.Context, table string) error {
	query := `SELECT tenant_id,id,''::text FROM runtime_file_exports WHERE expires_at<=clock_timestamp() ORDER BY expires_at LIMIT 32`
	if table == "sandbox_artifacts" {
		// Lease a bounded batch before I/O. A stalled backend or interrupted worker
		// cannot keep the oldest failed objects at the front of every cleanup pass.
		// Permanent rows (expires_at IS NULL) are never swept here.
		query = `WITH due AS (SELECT tenant_id,id,owner_id FROM sandbox_artifacts
 WHERE expires_at IS NOT NULL AND coalesce(cleanup_after,expires_at)<=clock_timestamp() AND expires_at<=clock_timestamp()
 ORDER BY coalesce(cleanup_after,expires_at),id LIMIT 32 FOR UPDATE SKIP LOCKED)
 UPDATE sandbox_artifacts a SET cleanup_after=clock_timestamp()+interval '5 minutes' FROM due d
 WHERE (a.tenant_id,a.id)=(d.tenant_id,d.id) RETURNING a.tenant_id,a.id,a.owner_id`
	}
	rows, err := s.pool.Query(ctx, query)
	if err != nil {
		return err
	}
	expired, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Tenant, ID, Owner string }])
	if err != nil {
		return err
	}
	for _, file := range expired {
		err = s.transaction(ctx, func(tx pgx.Tx) error {
			if table == "sandbox_artifacts" {
				if _, err := lockArtifactQuota(ctx, tx, file.Tenant, file.Owner); err != nil {
					return err
				}
			} else if _, err := lockStorageBudget(ctx, tx, file.Tenant); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `DELETE FROM `+pgx.Identifier{table}.Sanitize()+` WHERE tenant_id=$1 AND id=$2 AND expires_at IS NOT NULL AND expires_at<=clock_timestamp()`, file.Tenant, file.ID)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			if !exportFileID.MatchString(file.ID) {
				return Invalid("Invalid file export ID.")
			}
			if table == "sandbox_artifacts" {
				if _, err := tx.Exec(ctx, `DELETE FROM idempotency_keys WHERE tenant_id=$1 AND action=$3 AND response=to_jsonb($2::text)`,
					file.Tenant, file.ID, artifactSaveAction); err != nil {
					return err
				}
			}
			return s.objects.remove(ctx, file.Tenant, file.ID)
		})
		if err != nil {
			s.log.Error("expired file artifact cleanup delayed", "error_type", fmt.Sprintf("%T", err))
		}
	}
	return nil
}
