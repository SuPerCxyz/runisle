package platform

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
)

func fetchObjects(f GitRepositoryRevision) []string {
	out := map[string]bool{}
	for _, v := range append(slices.Clone(f.Archive.Files), f.pack) {
		for _, chunk := range v.objects() {
			out[chunk.SHA256] = true
		}
	}
	return slices.Sorted(maps.Keys(out))
}

func (s *Service) activateFetch(ctx context.Context, tx pgx.Tx, a Actor, target remoteFetchTarget, f GitRepositoryRevision) error {
	if _, err := lockStorageBudget(ctx, tx, a.TenantID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `WITH released AS (
 DELETE FROM remote_fetch_staged WHERE tenant_id=$1 AND project_id=$2 AND scope_hash=$3 AND digest=ANY($4) AND expires_at>clock_timestamp()
 RETURNING tenant_id,project_id,digest,size_bytes)
 INSERT INTO project_objects(tenant_id,project_id,digest,size_bytes)
 SELECT tenant_id,project_id,digest,size_bytes FROM released ON CONFLICT DO NOTHING`,
		a.TenantID, target.Project, target.Scope, fetchObjects(f))
	return err
}

func (s *Service) verifyPendingFetch(ctx context.Context, a Actor, target remoteFetchTarget, f GitRepositoryRevision, b *fetchBudget) error {
	checked := errors.New("temporary verified ownership")
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		if err := s.activateFetch(ctx, tx, a, target, f); err != nil {
			return err
		}
		if err := s.verifyStoredGitArchiveWith(ctx, tx, a.TenantID, target.Project, f.Archive, f.pack, b.verifyCached); err != nil {
			return err
		}
		return checked // roll back temporary references; only publication can commit them
	})
	if errors.Is(err, checked) {
		return nil
	}
	return err
}

func (s *Service) cleanupExpiredFetch(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, `SELECT tenant_id,digest,size_bytes FROM remote_fetch_staged WHERE expires_at<=clock_timestamp() AND retry_after<=clock_timestamp() ORDER BY expires_at LIMIT 32`)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		Tenant, Digest string
		Size           int64
	}])
	if err != nil {
		return err
	}
	for _, o := range list {
		err = s.transaction(ctx, func(tx pgx.Tx) error {
			if _, err := lockStorageBudget(ctx, tx, o.Tenant); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `DELETE FROM remote_fetch_staged WHERE tenant_id=$1 AND digest=$2 AND expires_at<=clock_timestamp() AND retry_after<=clock_timestamp()`, o.Tenant, o.Digest)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			var referenced, uploading bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM remote_fetch_staged WHERE tenant_id=$1 AND digest=$2
    UNION ALL SELECT 1 FROM project_objects WHERE tenant_id=$1 AND digest=$2),
    EXISTS(SELECT 1 FROM object_upload_reservations WHERE tenant_id=$1 AND digest=$2)`, o.Tenant, o.Digest).Scan(&referenced, &uploading); err != nil {
				return err
			}
			if referenced {
				return nil
			}
			if uploading {
				return errCheckLimit
			}
			if err = s.objects.reclaim(ctx, o.Tenant, ObjectRef{SHA256: o.Digest, Size: o.Size}); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `DELETE FROM content_objects WHERE tenant_id=$1 AND digest=$2 AND size_bytes=$3`, o.Tenant, o.Digest, o.Size)
			return err
		})
		if err != nil {
			// Never extend the authorization lifetime to defer a failed unlink.
			if !errors.Is(err, errCheckLimit) {
				s.log.Error("remote Git object cleanup delayed", "error_type", fmt.Sprintf("%T", err))
			}
			if _, e := s.pool.Exec(ctx, `UPDATE remote_fetch_staged SET retry_after=clock_timestamp()+interval '5 minutes'
 WHERE tenant_id=$1 AND digest=$2 AND expires_at<=clock_timestamp() AND retry_after<=clock_timestamp()`, o.Tenant, o.Digest); e != nil {
				return e
			}
		}
	}
	_, err = s.pool.Exec(ctx, `WITH older AS (SELECT ctid FROM remote_fetch_cache WHERE revision_id IS NULL AND verified_at<=clock_timestamp()-interval '30 minutes' ORDER BY verified_at LIMIT 32) DELETE FROM remote_fetch_cache WHERE ctid IN (SELECT ctid FROM older)`)
	return err
}
