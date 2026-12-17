package platform

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

const checkpointGrace = 15 * time.Second
const checkpointSchedulerActor = "system:workspace-checkpoint"

// Called once during startup, before any workers are started.
func (s *Service) ConfigureCheckpointInterval(raw string) error {
	if raw == "" {
		return nil
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 30 || seconds > 86400 {
		return errors.New("RUNISLE_CHECKPOINT_INTERVAL_SECONDS must be between 30 and 86400")
	}
	s.checkpointInterval = seconds
	return nil
}

func (s *Service) checkpointSeconds() int {
	if s.checkpointInterval > 0 {
		return s.checkpointInterval
	}
	return 300
}

// Keep archive collection out of the deadline worker. A busy Guest or
// temporarily unavailable object store must not delay provider termination.
func (s *Service) runCheckpointScheduler(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		for range 8 {
			poll, cancel := context.WithTimeout(ctx, time.Second)
			scheduled, err := s.scheduleGuestCheckpoint(poll)
			cancel()
			if err != nil && ctx.Err() == nil {
				s.log.Error("workspace checkpoint scheduling failed", "error_type", fmt.Sprintf("%T", err))
			}
			if err != nil || !scheduled {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) scheduleGuestCheckpoint(ctx context.Context) (bool, error) {
	var tenants, instances, owners []string
	for _, r := range s.runtimeBindings() {
		if _, ok := r.Provider.(runtime.WorkspaceCheckpointExporter); !ok || !runtime.GuestWorkspaceAvailable(r.Provider) {
			continue
		}
		tenants = append(tenants, r.TenantID)
		instances = append(instances, r.InstanceID)
		owners = append(owners, r.Provider.Fingerprint())
	}
	if len(tenants) == 0 {
		return false, nil
	}
	scheduled := false
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		var actor Actor
		var id string
		var due *time.Time
		// The creation key belongs to the operation which materialized this
		// incarnation. Do not borrow a different user's most recent command.
		err := tx.QueryRow(ctx, `SELECT b.tenant_id,orig.user_id,orig.key_id,b.id,
    CASE WHEN b.checkpoint_before_delete AND d.deadline<=statement_timestamp()+$4::int*interval '1 second'
      THEN d.deadline END
   FROM runtime_sandboxes b
   JOIN projects p ON (p.tenant_id,p.id)=(b.tenant_id,b.project_id)
   JOIN unnest($1::text[],$2::text[],$3::text[]) r(tenant,instance,owner)
    ON (b.tenant_id,b.runtime_instance_id,b.provider_identity)=(r.tenant,r.instance,r.owner)
   JOIN operations orig ON (orig.tenant_id,orig.id,orig.resource_id)=(b.tenant_id,replace(b.creation_key,'-','_'),b.id)
   JOIN operations a ON (a.tenant_id,a.id)=(b.tenant_id,b.active_operation_id)
   JOIN workspaces w ON (w.tenant_id,w.id,w.writer_id,w.writer_epoch,w.writer_lease_id)
    =(b.tenant_id,b.workspace_id,orig.user_id,b.workspace_lease_epoch,b.workspace_lease_id)
   CROSS JOIN LATERAL (SELECT least(b.hard_expires_at,b.delete_at,b.idle_delete_at,b.runtime_limit_at,b.provider_end_at,CASE WHEN b.idle_action IN ('stop','delete') THEN b.idle_deadline_at END) AS deadline) d
   WHERE b.state='RUNNING' AND b.desired_state='RUNNING' AND b.workspace_id IS NOT NULL
    AND b.parent_test_operation_id IS NULL AND b.guest_agent_ready AND b.workspace_archive_sha256 IS NOT NULL
    AND w.writer_expires_at>statement_timestamp() AND d.deadline>statement_timestamp()+interval '1 second'
    AND a.status IN ('succeeded','cancelled','failed')
    AND ((b.checkpoint_before_delete AND d.deadline<=statement_timestamp()+$4::int*interval '1 second'
          AND b.checkpoint_attempt_deadline IS DISTINCT FROM d.deadline)
       OR (b.provider_kind='e2b_runtime' AND coalesce(b.checkpoint_attempt_at,b.running_since,b.created_at)+$5::int*interval '1 second'<=statement_timestamp()))
   ORDER BY d.deadline,b.id LIMIT 1 FOR NO KEY UPDATE OF p,b SKIP LOCKED`, tenants, instances, owners, int(checkpointGrace/time.Second), s.checkpointSeconds()).Scan(&actor.TenantID, &actor.UserID, &actor.KeyID, &id, &due)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// Record the exact deadline before enqueueing to coalesce concurrent
		// schedulers and ensure a denial cannot spin or borrow another key.
		_, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET checkpoint_attempt_at=clock_timestamp(),checkpoint_attempt_deadline=$3 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id, due)
		if err != nil {
			return err
		}
		cmd := Command{Actor: actor, RequestID: NewID("req"), auditActor: checkpointSchedulerActor}
		scheduled = true
		live, err := currentActor(ctx, tx, actor)
		if err == nil {
			err = authorizeProjectForCheckpoint(ctx, tx, live, id)
		}
		var b sandboxRecord
		if err == nil {
			b, err = readSandbox(ctx, tx, live, id, false)
		}
		if err == nil && b.SessionBound && b.SessionID == nil {
			err = Forbidden()
		}
		if err == nil {
			_, err = s.enqueueGuestCheckpoint(ctx, tx, cmd, live, b, guestCheckpointRequest{IncludeNew: true, Automatic: true})
		}
		if err != nil {
			var problem *Error
			if !errors.As(err, &problem) {
				return err
			}
			return record(ctx, tx, cmd, nil, nil, "workspace.auto_checkpoint", id, problem.Code)
		}
		return nil
	})
	return scheduled, err
}

func authorizeProjectForCheckpoint(ctx context.Context, tx pgx.Tx, actor Actor, id string) error {
	var project string
	if err := tx.QueryRow(ctx, `SELECT project_id FROM runtime_sandboxes WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id).Scan(&project); err != nil {
		return err
	}
	return authorizeProjectWrite(ctx, tx, actor, project)
}

// A failed operation may report only against the attachment it still owns.
// Never advance generation or replace the last confirmed checkpoint here.
func recordCheckpointFailure(ctx context.Context, tx pgx.Tx, job *claim, code string) error {
	_, err := tx.Exec(ctx, `UPDATE workspaces w SET checkpoint_error=$3,checkpoint_failed_at=clock_timestamp()
  FROM runtime_sandboxes b WHERE b.tenant_id=$1 AND b.active_operation_id=$2
   AND (w.tenant_id,w.id,w.writer_epoch,w.writer_lease_id,w.generation)=
   (b.tenant_id,b.workspace_id,b.workspace_lease_epoch,b.workspace_lease_id,b.workspace_generation)`,
		job.Command.Actor.TenantID, job.ID, code)
	return err
}

func recordRecoveryWindow(ctx context.Context, tx pgx.Tx, job *claim, b sandboxRecord, e *sandboxExpiryEvidence) error {
	if !e.UncheckpointedChanges || b.WorkspaceLeaseID == nil {
		return nil
	}
	var confirmed *time.Time
	var lastError *string
	var failureAt *time.Time
	var enabled bool
	err := tx.QueryRow(ctx, `SELECT b.checkpoint_confirmed_at,w.checkpoint_error,w.checkpoint_failed_at,b.checkpoint_before_delete
  FROM runtime_sandboxes b JOIN workspaces w ON (w.tenant_id,w.id,w.writer_epoch,w.writer_lease_id)=
   (b.tenant_id,b.workspace_id,b.workspace_lease_epoch,b.workspace_lease_id)
  WHERE b.tenant_id=$1 AND b.id=$2 AND b.active_operation_id=$3`, job.Command.Actor.TenantID, b.ID, job.ID).Scan(&confirmed, &lastError, &failureAt, &enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	e.WindowStart = e.LastCheckpointAt
	if confirmed != nil {
		e.WindowStart = confirmed
	}
	if e.State == "KILLED" || e.State == "DELETED" || e.State == "STOPPED" {
		// PostgreSQL 以微秒保存时间。保证沙箱 JSON 回执与工作区字段精度一致。
		at := time.Now().Truncate(time.Microsecond)
		e.WindowEnd = &at
	}
	e.SaveState = "idle"
	if confirmed != nil && !confirmed.Before(e.Deadline.Add(-checkpointGrace)) && lastError == nil {
		return nil
	}
	if !enabled && lastError == nil {
		return nil
	}
	e.SaveState = "failed"
	e.CheckpointError = valueOrEmpty(lastError)
	if e.CheckpointError == "" {
		e.CheckpointError = "CHECKPOINT_NOT_CONFIRMED"
	}
	e.ReasonCode = "RECOVERY_REQUIRED"
	if e.NativeRecovery != nil {
		e.ReasonCode = "SAVE_FAILED_RETAINED"
	}
	// The final guest generation cannot be inferred from its last imported
	// generation. Attach only known, previously published metadata changes.
	if b.WorkspaceGeneration != nil && e.LastCheckpointGeneration != nil && *b.WorkspaceGeneration > *e.LastCheckpointGeneration {
		e.UnconfirmedGeneration = b.WorkspaceGeneration
	}
	tag, err := tx.Exec(ctx, `UPDATE workspaces SET checkpoint_error=$3,checkpoint_failed_at=coalesce($4,clock_timestamp()),
   recovery_reason=$5,unconfirmed_generation=$6,unconfirmed_since=$9,unconfirmed_until=$10
   WHERE tenant_id=$1 AND id=$2 AND writer_lease_id=$7 AND writer_epoch=$8`,
		job.Command.Actor.TenantID, b.WorkspaceID, e.CheckpointError, failureAt, e.ReasonCode, e.UnconfirmedGeneration, b.WorkspaceLeaseID, b.WorkspaceLeaseEpoch, e.WindowStart, e.WindowEnd)
	if err != nil || tag.RowsAffected() != 1 {
		return err
	}
	if previous := b.Readiness.HardExpiry; previous != nil && previous.OperationID == e.OperationID && previous.ReasonCode == e.ReasonCode {
		return nil
	}
	return record(ctx, tx, job.Command, job.ProjectID, &job.ID, "workspace.recovery", *b.WorkspaceID, e.ReasonCode)
}

// Use the beginning of collection, not a later commit timestamp, as the
// conservative boundary for the next possible data-loss window.
func confirmGuestCapture(ctx context.Context, tx pgx.Tx, job *claim, b sandboxRecord, capture *checkpointCapture, complete bool) error {
	if capture == nil || capture.startedAt.IsZero() {
		return StaleVersion()
	}
	tag, err := tx.Exec(ctx, `UPDATE runtime_sandboxes b SET checkpoint_confirmed_at=CASE WHEN $7 THEN $5 ELSE b.checkpoint_confirmed_at END,
 checkpoint_attempt_at=CASE WHEN $7 THEN clock_timestamp() ELSE b.checkpoint_attempt_at END
 FROM workspaces w WHERE b.tenant_id=$1 AND b.id=$2 AND b.active_operation_id=$3 AND b.incarnation_id=$4
 AND b.state='RUNNING' AND least(b.hard_expires_at,b.runtime_limit_at,b.delete_at,b.idle_delete_at,b.provider_end_at,
 CASE WHEN b.idle_action IN ('stop','delete') THEN b.idle_deadline_at END)>clock_timestamp()
 AND EXISTS(SELECT 1 FROM api_keys k WHERE k.tenant_id=$1 AND k.id=$6 AND k.user_id=w.writer_id AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp())
 AND (w.tenant_id,w.id,w.writer_epoch,w.writer_lease_id,w.generation)=(b.tenant_id,b.workspace_id,b.workspace_lease_epoch,b.workspace_lease_id,b.workspace_generation)
 AND w.writer_expires_at>clock_timestamp()`, job.Command.Actor.TenantID, b.ID, job.ID, b.Readiness.IncarnationID, capture.startedAt, job.Command.Actor.KeyID, complete)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return conflicts("WORKSPACE_BUSY", "The writer or deadline changed before checkpoint publication.")
	}
	return nil
}
