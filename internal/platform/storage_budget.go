package platform

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

const maxTenantStaging = 32

func lockStorageBudget(ctx context.Context, tx pgx.Tx, tenant string) (int64, error) {
	var quota int64
	err := tx.QueryRow(ctx, `SELECT object_quota_bytes FROM tenants WHERE id=$1 FOR NO KEY UPDATE`, tenant).Scan(&quota)
	return quota, err
}

func (s *Service) reserveChunk(ctx context.Context, cmd Command, uploadID string, index int, store *objectAccess) (ObjectRef, string, error) {
	var ref ObjectRef
	var reservation string
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		actor, upload, err := lockUpload(ctx, tx, cmd, uploadID)
		if err != nil {
			return err
		}
		if index >= len(upload.chunks) {
			return NotFound()
		}
		ref = upload.chunks[index]
		quota, err := lockStorageBudget(ctx, tx, actor.TenantID)
		if err != nil {
			return err
		}
		var known bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM content_objects WHERE tenant_id=$1 AND digest=$2 AND size_bytes=$3)`,
			actor.TenantID, ref.SHA256, ref.Size).Scan(&known); err != nil {
			return err
		}
		if known {
			healthy, err := store.verified(ctx, actor.TenantID, ref)
			if err != nil || healthy {
				return err
			}
		}
		if err := reserveStorageBytes(ctx, tx, actor.TenantID, quota, ref.Size, known); err != nil {
			return err
		}
		reservation = NewID("pending")
		_, err = tx.Exec(ctx, `INSERT INTO object_upload_reservations(tenant_id,id,upload_id,digest,size_bytes,expires_at)
			VALUES($1,$2,$3,$4,$5,clock_timestamp()+interval '2 minutes')`, actor.TenantID, reservation, uploadID, ref.SHA256, ref.Size)
		return err
	})
	return ref, reservation, err
}

func reserveStorageBytes(ctx context.Context, tx pgx.Tx, tenant string, quota, size int64, repairing bool) error {
	committedBytes, reservedBytes, inFlight, err := storageBytes(ctx, tx, tenant)
	if err != nil {
		return err
	}
	if repairing {
		// One chunk of transient slack allows content already charged to the tenant to be repaired at full quota.
		if reservedBytes <= MaxObjectSize-size && inFlight < maxTenantStaging {
			return nil
		}
	}
	if inFlight >= maxTenantStaging || committedBytes > quota || reservedBytes > quota-committedBytes || size > quota-committedBytes-reservedBytes {
		return &Error{Code: "QUOTA_EXCEEDED", Message: "The tenant storage or upload concurrency budget is exhausted.", Status: http.StatusTooManyRequests}
	}
	return nil
}

func storageBytes(ctx context.Context, tx pgx.Tx, tenant string) (committed, reserved int64, inFlight int, err error) {
	err = tx.QueryRow(ctx, `SELECT COALESCE((SELECT sum(size_bytes) FROM content_objects WHERE tenant_id=$1),0)
        +COALESCE((SELECT sum(CASE WHEN o.completed_at IS NULL THEN 16777216 ELSE x.out_size+x.err_size END)
        FROM runtime_execution_outputs x JOIN runtime_executions e ON (x.tenant_id,x.execution_id)=(e.tenant_id,e.id)
        JOIN operations o ON (o.tenant_id,o.id)=(e.tenant_id,e.operation_id)
        WHERE x.tenant_id=$1 AND NOT x.purged),0)
        +COALESCE((SELECT sum(size_bytes) FROM runtime_file_exports WHERE tenant_id=$1 AND ready),0)
        +COALESCE((SELECT sum((size_mb+reserved_mb)::bigint*1048576) FROM volumes WHERE tenant_id=$1 AND state<>'deleted'),0),
		COALESCE(sum(s.size_bytes),0),count(*) FROM (
            SELECT size_bytes FROM runtime_file_exports WHERE tenant_id=$1 AND NOT ready
            UNION ALL
			SELECT size_bytes FROM object_upload_reservations WHERE tenant_id=$1
			UNION ALL SELECT size_bytes FROM object_archive_reservations WHERE tenant_id=$1
		) s`, tenant).Scan(&committed, &reserved, &inFlight)
	return
}

func (s *Service) discardStaging(ctx context.Context, tenant, reservation string) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	err := s.transaction(cleanup, func(tx pgx.Tx) error {
		if _, err := lockStorageBudget(cleanup, tx, tenant); err != nil {
			return err
		}
		if err := s.objects.remove(cleanup, tenant, reservation); err != nil {
			return err
		}
		_, err := tx.Exec(cleanup, `DELETE FROM object_upload_reservations WHERE tenant_id=$1 AND id=$2`, tenant, reservation)
		return err
	})
	if err != nil {
		s.log.Error("object staging cleanup delayed", "error_type", fmt.Sprintf("%T", err))
	}
}

func (s *Service) cleanupExpiredStorage(ctx context.Context) error {
	if err := s.expireExecutionOutput(ctx); err != nil {
		return err
	}
	if s.objects == nil {
		return nil
	}
	if err := s.cleanupExpiredFetch(ctx); err != nil {
		s.log.Error("remote Git cleanup delayed", "error_type", fmt.Sprintf("%T", err))
	}
	if err := s.cleanupExpiredGuestTransfers(ctx); err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx, `SELECT tenant_id,id,digest FROM object_upload_reservations
		WHERE expires_at<=clock_timestamp() ORDER BY expires_at LIMIT 32`)
	if err != nil {
		return err
	}
	expired, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Tenant, Name, Digest string }])
	if err != nil {
		return err
	}
	for _, candidate := range expired {
		err := s.transaction(ctx, func(tx pgx.Tx) error {
			if _, err := lockStorageBudget(ctx, tx, candidate.Tenant); err != nil {
				return err
			}
			var stillExpired, keepObject bool
			if err := tx.QueryRow(ctx, `SELECT
				EXISTS(SELECT 1 FROM object_upload_reservations WHERE tenant_id=$1 AND id=$2 AND expires_at<=clock_timestamp()),
				EXISTS(SELECT 1 FROM content_objects WHERE tenant_id=$1 AND digest=$3)
				OR EXISTS(SELECT 1 FROM object_upload_reservations WHERE tenant_id=$1 AND digest=$3 AND expires_at>clock_timestamp())`,
				candidate.Tenant, candidate.Name, candidate.Digest).Scan(&stillExpired, &keepObject); err != nil || !stillExpired {
				return err
			}
			if err := s.objects.remove(ctx, candidate.Tenant, candidate.Name); err != nil {
				return err
			}
			if !keepObject {
				if err := s.objects.remove(ctx, candidate.Tenant, candidate.Digest); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, `DELETE FROM object_upload_reservations WHERE tenant_id=$1 AND id=$2`, candidate.Tenant, candidate.Name)
			return err
		})
		if err != nil {
			s.log.Error("expired object reservation cleanup failed", "error_type", fmt.Sprintf("%T", err))
		}
	}
	if _, err := s.pool.Exec(ctx, `WITH expired AS (
		SELECT tenant_id,id FROM object_archive_reservations WHERE expires_at<=clock_timestamp()
		ORDER BY expires_at LIMIT 32 FOR UPDATE SKIP LOCKED
	) DELETE FROM object_archive_reservations a USING expired e WHERE a.tenant_id=e.tenant_id AND a.id=e.id`); err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `WITH expired AS (
		SELECT tenant_id,id FROM uploads u WHERE expires_at<clock_timestamp()-interval '1 day'
		AND NOT EXISTS(SELECT 1 FROM object_upload_reservations r WHERE r.tenant_id=u.tenant_id AND r.upload_id=u.id)
		ORDER BY expires_at LIMIT 128 FOR UPDATE OF u SKIP LOCKED
	) DELETE FROM uploads u USING expired e WHERE u.tenant_id=e.tenant_id AND u.id=e.id`)
	return err
}
