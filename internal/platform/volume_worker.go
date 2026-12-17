package platform

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

func (s *Service) processVolume(ctx context.Context, job *claim) error {
	var cancelled atomic.Bool
	work, lease, stop := s.watchRuntimeLease(ctx, job, &cancelled)
	defer stop()
	ctx, cancel := context.WithTimeout(work, 110*time.Second)
	defer cancel()
	var r runtime.VolumeRequest
	if json.Unmarshal(job.Payload, &r) != nil || r.TenantID != job.Command.Actor.TenantID || !ValidID(r.VolumeID) || job.Kind != "volume."+r.Action {
		return Invalid("Invalid local disk request.")
	}
	var provider runtime.VolumeProvider
	var dispatched bool
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(ctx, tx, job); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT provider_dispatched FROM operations WHERE tenant_id=$1 AND id=$2`, r.TenantID, job.ID).Scan(&dispatched); err != nil {
			return err
		}
		actor, err := currentActor(ctx, tx, job.Command.Actor)
		if err != nil {
			return err
		}
		if actor.Role == "viewer" || r.Action == "delete" && actor.Role != "admin" {
			return Forbidden()
		}
		if job.ProjectID != nil {
			if err = authorizeProjectWrite(ctx, tx, actor, *job.ProjectID); err != nil {
				return err
			}
		}
		v, err := readVolume(ctx, tx, actor, r.VolumeID, true)
		if err != nil {
			return err
		}
		if valueOrEmpty(v.OperationID) != job.ID || v.SandboxID != nil || v.FilesystemID != r.FilesystemID {
			return conflicts("VOLUME_BUSY", "Volume ownership changed before dispatch.")
		}
		if r.SourceID != "" {
			source, err := readVolume(ctx, tx, actor, r.SourceID, true)
			if err != nil {
				return err
			}
			if source.SandboxID != nil || source.State != "available" || source.Epoch != r.Epoch || valueOrEmpty(source.OperationID) != job.ID ||
				source.Identity != v.Identity || source.HostID != v.HostID || source.FilesystemID != v.FilesystemID {
				return conflicts("VOLUME_BUSY", "The source disk changed before copying.")
			}
		}
		binding, err := s.volumeRuntime(actor.TenantID, v.HostID, v.Identity)
		if err != nil {
			return err
		}
		if _, ok := binding.Provider.(runtime.NativeHostObserver); ok {
			h, err := readNativeHost(ctx, tx, actor.TenantID, binding.InstanceID, true)
			if err != nil {
				return err
			}
			if err = h.checkAvailability(binding, false); err != nil {
				return err
			}
		}
		provider = binding.Provider.(runtime.VolumeProvider)
		if _, err = currentActor(ctx, tx, actor); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE operations o SET provider_dispatched=true WHERE tenant_id=$1 AND id=$2
			AND (kind<>'volume.delete' OR EXISTS (
			 SELECT 1 FROM volumes v JOIN tenant_memberships m ON m.tenant_id=v.tenant_id AND m.user_id=o.user_id
			 WHERE v.tenant_id=o.tenant_id AND v.id=o.resource_id AND v.delete_grant_key=o.key_id
			  AND v.delete_grant_version=v.version-1 AND v.retain_until<=clock_timestamp() AND v.delete_grant_membership=m.version
			  AND v.delete_grant_until>clock_timestamp()))`, r.TenantID, job.ID)
		if err == nil && tag.RowsAffected() != 1 {
			return conflicts("APPROVAL_REQUIRED", "The version-bound volume grant expired.")
		}
		return err
	})
	if errors.Is(err, errLeaseLost) {
		return err
	}
	// Losing the original actor after an RPC never authorizes a new write.
	// The worker may only settle a receipt for this exact persisted operation.
	if err != nil && dispatched {
		var host, identity string
		if readErr := s.pool.QueryRow(ctx, `SELECT host_id,host_identity FROM volumes WHERE tenant_id=$1 AND id=$2 AND operation_id=$3 AND filesystem_id=$4`, r.TenantID, r.VolumeID, job.ID, r.FilesystemID).Scan(&host, &identity); readErr == nil {
			if binding, lookupErr := s.volumeRuntime(r.TenantID, host, identity); lookupErr == nil {
				provider = binding.Provider.(runtime.VolumeProvider)
				r.ObserveOnly = true
				err = nil
			}
		}
	}
	var result runtime.VolumeReceipt
	if err == nil {
		result, err = provider.Volume(ctx, r)
		wantEpoch := r.Epoch
		if r.Action == "backup" || r.Action == "restore" {
			wantEpoch = 0
		}
		if err == nil && (result.VolumeID != r.VolumeID || result.FilesystemID != r.FilesystemID || result.SizeMiB != r.SizeMiB || result.OwnerID != "" || result.Epoch != wantEpoch ||
			r.SourceSHA256 != "" && r.Action != "delete" && result.SHA256 != r.SourceSHA256 ||
			(r.Action == "restore" || r.Action == "backup" || r.Action == "verify") && !digestPattern.MatchString(result.SHA256)) {
			err = conflicts("VOLUME_RECEIPT_MISMATCH", "The Host returned an invalid volume receipt.")
			dispatched = true
		}
	}
	problem := runtimeProblem(err)
	return s.transaction(lease, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(lease, tx, job); err != nil {
			return err
		}
		if problem != nil {
			uncertain := dispatched || runtime.IsUncertain(err) || errors.Is(err, context.DeadlineExceeded)
			if r.Action == "delete" && problem.Code == "VOLUME_DELETE_EXPIRED" {
				uncertain = false
			}
			if uncertain {
				problem.Retryable = true
				if job.Attempts < job.MaxAttempts {
					return finishOperation(lease, tx, job, "pending", problem, time.Second)
				}
				if _, err := tx.Exec(lease, `UPDATE volumes SET state='uncertain',version=version+1 WHERE tenant_id=$1 AND operation_id=$2 AND id=$3`, r.TenantID, job.ID, r.VolumeID); err != nil {
					return err
				}
			} else {
				if err := settleVolumeFailure(lease, tx, r.TenantID, job.ID); err != nil {
					return err
				}
				problem.Retryable = false
			}
			return finishOperation(lease, tx, job, "failed", problem, 0)
		}
		// 已派发后的真实回执即使跨越撤权也要结算，不能重发或遗失。
		tag, err := tx.Exec(lease, `UPDATE volumes SET state=CASE WHEN $4='delete' THEN 'deleted' ELSE 'available' END,operation_id=NULL,
			digest=NULLIF($5,''),size_mb=$6,reserved_mb=0,version=version+1,generation=generation+CASE WHEN $4='extend' THEN 1 ELSE 0 END,
			delete_grant_key=NULL,delete_grant_until=NULL,delete_grant_version=NULL
			WHERE tenant_id=$1 AND id=$2 AND operation_id=$3`, r.TenantID, r.VolumeID, job.ID, r.Action, result.SHA256, result.SizeMiB)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errLeaseLost
		}
		if r.SourceID != "" {
			if _, err = tx.Exec(lease, `UPDATE volumes SET operation_id=NULL,version=version+1 WHERE tenant_id=$1 AND id=$2 AND operation_id=$3`, r.TenantID, r.SourceID, job.ID); err != nil {
				return err
			}
		}
		return finishOperation(lease, tx, job, "succeeded", nil, 0)
	})
}
