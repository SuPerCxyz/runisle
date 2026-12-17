package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const (
	sandboxExpireOperation = "sandbox.expire"
	sandboxExpiryActor     = "system:sandbox-hard-expiry"
)

type sandboxExpiry struct {
	Deadline    int64  `json:"deadline_unix_micros"`
	Reason      string `json:"reason,omitempty"`
	Incarnation string `json:"incarnation_id"`
	Ownership   int64  `json:"ownership_generation"`
	RestoreKey  string `json:"native_restore_key,omitempty"`
	IdleAction  string `json:"idle_action,omitempty"`
}

func (e sandboxExpiry) reason() string {
	if e.Reason == "" {
		return hardExpiryReason
	}
	return e.Reason
}

func (e sandboxExpiry) matches(b sandboxRecord) bool {
	if e.Incarnation != b.Readiness.IncarnationID || e.Ownership != b.Ownership {
		return false
	}
	switch e.reason() {
	case hardExpiryReason:
		return b.HardExpiresAt.UnixMicro() == e.Deadline
	case inactivityDeleteReason:
		return b.Budget.IdleDeleteAt != nil && b.Budget.IdleDeleteAt.UnixMicro() == e.Deadline
	case scheduledDelete:
		return b.Readiness.DeleteAt != nil && b.Readiness.DeleteAt.UnixMicro() == e.Deadline
	case maxRuntimeReason:
		return b.Budget.RuntimeLimitAt != nil && b.Budget.RuntimeLimitAt.UnixMicro() == e.Deadline
	case idleTimeoutReason:
		return b.Budget.IdleDeadlineAt != nil && b.Budget.IdleDeadlineAt.UnixMicro() == e.Deadline && valueOrEmpty(b.Budget.IdleAction) == e.IdleAction
	default:
		return false
	}
}

func (e sandboxExpiry) idleTransition() bool {
	return e.reason() == idleTimeoutReason && e.IdleAction != "delete"
}

func (e sandboxExpiry) intendedState(providerKind string) string {
	if e.reason() == inactivityDeleteReason || e.reason() == scheduledDelete || e.IdleAction == "delete" {
		return "DELETED"
	}
	switch e.IdleAction {
	case "pause":
		if providerKind == runtime.NativeKind {
			return "PAUSED"
		}
		return "HIBERNATED"
	case "hibernate":
		return "HIBERNATED"
	case "stop":
		return "STOPPED"
	default:
		return "KILLED"
	}
}

type expiredSandbox struct {
	ID           string
	Project      string
	Actor        Actor
	Expiry       sandboxExpiry
	Active       string
	Kind         string
	State        string
	Dispatched   bool
	ProviderKind string
	Parent       *string
}

type sandboxExpiryEvidence struct {
	OperationID              string                           `json:"operation_id"`
	Reason                   string                           `json:"reason,omitempty"`
	IdleAction               string                           `json:"idle_action,omitempty"`
	Deadline                 time.Time                        `json:"deadline"`
	State                    string                           `json:"state"`
	WorkspaceID              *string                          `json:"workspace_id,omitempty"`
	LastCheckpointID         *string                          `json:"last_checkpoint_id,omitempty"`
	LastCheckpointGeneration *int                             `json:"last_checkpoint_generation,omitempty"`
	LastCheckpointAt         *time.Time                       `json:"last_checkpoint_at,omitempty"`
	UncheckpointedChanges    bool                             `json:"uncheckpointed_changes_possible"`
	SaveState                string                           `json:"save_state,omitempty"`
	ReasonCode               string                           `json:"reason_code,omitempty"`
	CheckpointError          string                           `json:"checkpoint_error,omitempty"`
	UnconfirmedGeneration    *int                             `json:"unconfirmed_generation,omitempty"`
	WindowStart              *time.Time                       `json:"unconfirmed_since,omitempty"`
	WindowEnd                *time.Time                       `json:"unconfirmed_until,omitempty"`
	NativeRecovery           *runtime.NativeWorkspaceRecovery `json:"native_recovery,omitempty"`
}

func (s *Service) runSandboxExpiryWorker(ctx context.Context, lane string) {
	worker := NewID("expiry-worker")
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		poll, stop := context.WithTimeout(ctx, 5*time.Second)
		var err error
		if lane == "deadline" {
			err = s.scheduleSandboxExpiry(poll)
		}
		var job *claim
		if err == nil {
			job, err = s.claimFilteredOperation(poll, worker, operationLease, sandboxExpireOperation, lane)
		}
		stop()
		if err == nil && job != nil {
			err = s.processRuntimeOperation(ctx, job)
			if err == nil || errors.Is(err, errLeaseLost) {
				continue
			}
		}
		if err != nil && ctx.Err() == nil {
			s.log.Error("sandbox deadline worker interrupted", "error_type", fmt.Sprintf("%T", err))
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

func (s *Service) scheduleSandboxExpiry(ctx context.Context) error {
	bindings := s.runtimeBindings()
	if len(bindings) == 0 {
		return nil
	}
	tenants, instances, owners := make([]string, 0, len(bindings)), make([]string, 0, len(bindings)), make([]string, 0, len(bindings))
	for _, binding := range bindings {
		tenants, instances, owners = append(tenants, binding.TenantID), append(instances, binding.InstanceID), append(owners, binding.Provider.Fingerprint())
	}
	return s.transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT b.id,b.project_id,b.tenant_id,a.user_id,a.key_id,due.deadline,due.reason,b.incarnation_id,b.ownership_generation,
			a.id,a.kind,a.status,a.provider_dispatched,COALESCE(a.payload#>>'{expiry,native_restore_key}',''),
			b.provider_kind,CASE WHEN due.reason='idle_timeout_seconds' THEN coalesce(b.idle_action,'') ELSE '' END,
			b.parent_test_operation_id
			FROM runtime_sandboxes b
			JOIN unnest($1::text[],$2::text[],$3::text[]) AS r(tenant,instance,owner)
				ON (b.tenant_id,b.runtime_instance_id,b.provider_identity)=(r.tenant,r.instance,r.owner)
			JOIN operations a ON (a.tenant_id,a.id)=(b.tenant_id,b.active_operation_id)
			`+sandboxDue+`
			WHERE b.state<>'DELETED' AND (b.delete_at<=statement_timestamp() OR b.idle_delete_at<=statement_timestamp()
				OR (b.state NOT IN ('STOPPED','KILLED') AND (b.hard_expires_at<=statement_timestamp() OR b.runtime_limit_at<=statement_timestamp()))
				OR (b.state='RUNNING' AND b.desired_state='RUNNING' AND b.idle_deadline_at<=statement_timestamp()))
			AND due.deadline IS NOT NULL
			AND (a.lease_until IS NULL OR a.lease_until<=statement_timestamp() OR (a.kind='sandbox.workspace_checkpoint' AND (due.priority<=3 OR b.idle_action IN ('stop','delete'))))
			AND (a.kind<>'sandbox.expire' OR (due.priority<4 AND a.payload#>>'{expiry,reason}'='idle_timeout_seconds')
				OR due.reason IN ('delete_at','idle_timeout_seconds','idle_delete_seconds') OR (due.priority<3 AND a.payload#>>'{expiry,reason}'='max_runtime_seconds'))
			AND (due.priority<=2 OR a.kind NOT IN ('sandbox.kill','sandbox.destroy') OR a.status NOT IN ('pending','running','cancel_requested'))
			AND (due.priority<4 OR NOT EXISTS(SELECT 1 FROM operations t WHERE (t.tenant_id,t.id)=(b.tenant_id,b.parent_test_operation_id)
				AND `+sandboxTestActivity+`))
			AND NOT EXISTS(SELECT 1 FROM operations e WHERE e.kind='sandbox.expire' AND (e.tenant_id,e.resource_id)=(b.tenant_id,b.id)
				AND e.payload#>>'{expiry,incarnation_id}'=b.incarnation_id
				AND e.payload#>>'{expiry,deadline_unix_micros}'=(extract(epoch FROM due.deadline)*1000000)::bigint::text
				AND COALESCE(e.payload#>>'{expiry,reason}','hard_expires_at')=due.reason)
			ORDER BY due.priority,due.deadline,b.id LIMIT 24 FOR NO KEY UPDATE OF a,b SKIP LOCKED`, tenants, instances, owners)
		if err != nil {
			return err
		}
		due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (expiredSandbox, error) {
			var box expiredSandbox
			var deadline time.Time
			err := row.Scan(&box.ID, &box.Project, &box.Actor.TenantID, &box.Actor.UserID, &box.Actor.KeyID,
				&deadline, &box.Expiry.Reason, &box.Expiry.Incarnation, &box.Expiry.Ownership, &box.Active, &box.Kind, &box.State, &box.Dispatched, &box.Expiry.RestoreKey, &box.ProviderKind,
				&box.Expiry.IdleAction, &box.Parent)
			box.Expiry.Deadline = deadline.UnixMicro()
			return box, err
		})
		if err != nil {
			return err
		}
		for _, box := range due {
			matches, err := expiryStillDue(ctx, tx, box)
			if err != nil {
				return err
			}
			if !matches {
				continue
			}
			if box.Dispatched && (box.Kind == nativeRestoreOperation || box.Kind == nativeExplicitRestoreOperation) {
				box.Expiry.RestoreKey = nativeOperationKey("restore", box.Active)
			}
			cmd := Command{Actor: box.Actor, RequestID: NewID("req"), auditActor: sandboxExpiryActor}
			if box.State == "pending" || box.State == "running" || box.State == "cancel_requested" {
				if err := supersedeExpiredRuntimeOperation(ctx, tx, cmd, box); err != nil {
					return err
				}
			}
			op, err := enqueueRuntime(ctx, tx, box.Actor, cmd, NewID("op"), box.Project, box.ID, sandboxExpireOperation,
				runtimeOperation{SandboxID: box.ID, Expiry: &box.Expiry})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE operations SET max_attempts=8 WHERE tenant_id=$1 AND id=$2`, box.Actor.TenantID, op.ID); err != nil {
				return err
			}
			target := box.Expiry.intendedState(box.ProviderKind)
			if box.Kind == "sandbox.destroy" && box.State != "cancel_requested" {
				target = "DELETED"
			}
			if _, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET active_operation_id=$3,guest_agent_ready=false,build_verified=false,
				environment_tools_ready=false,desired_state=CASE WHEN desired_state='DELETED' THEN 'DELETED' ELSE $4 END,
				version=version+1 WHERE tenant_id=$1 AND id=$2`, box.Actor.TenantID, box.ID, op.ID, target); err != nil {
				return err
			}
			event := "sandbox.hard_expired"
			switch box.Expiry.reason() {
			case inactivityDeleteReason:
				event = "sandbox.idle_delete_due"
			case scheduledDelete:
				event = "sandbox.scheduled_delete_due"
			case maxRuntimeReason:
				event = "sandbox.runtime_budget_exhausted"
			case idleTimeoutReason:
				event = "sandbox.idle_action_due"
			}
			if err := record(ctx, tx, cmd, &box.Project, &op.ID, event, box.ID, "pending"); err != nil {
				return err
			}
		}
		return s.scheduleExpirationWarnings(ctx, tx, tenants, instances, owners)
	})
}

func supersedeExpiredRuntimeOperation(ctx context.Context, tx pgx.Tx, cmd Command, box expiredSandbox) error {
	if _, err := tx.Exec(ctx, `UPDATE operations SET status='failed',error_code='EXPIRED',
		error_message='The sandbox deadline elapsed.',retryable=false,version=version+1,
		completed_at=clock_timestamp(),lease_holder=NULL,lease_until=NULL WHERE tenant_id=$1 AND id=$2`,
		box.Actor.TenantID, box.Active); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE operation_attempts SET finished_at=clock_timestamp(),outcome='lease_expired'
		WHERE tenant_id=$1 AND operation_id=$2 AND outcome IS NULL`, box.Actor.TenantID, box.Active); err != nil {
		return err
	}
	if box.Kind == guestCheckpointOperation {
		if err := recordCheckpointFailure(ctx, tx, &claim{ID: box.Active, Command: cmd}, "EXPIRED"); err != nil {
			return err
		}
	}
	if box.Kind == "sandbox.exec" {
		if _, err := tx.Exec(ctx, `UPDATE runtime_executions SET state='failed'
			WHERE tenant_id=$1 AND operation_id=$2 AND state IN ('pending','running')`, box.Actor.TenantID, box.Active); err != nil {
			return err
		}
	}
	return record(ctx, tx, cmd, &box.Project, &box.Active, "operation.finished", box.Active, "failed")
}

func (s *Service) prepareSandboxExpiry(ctx context.Context, tx pgx.Tx, job *claim, work *runtimeWork) error {
	actor := job.Command.Actor
	expiry := work.Payload.Expiry
	if expiry == nil || job.ProjectID == nil {
		return conflicts("STALE_OPERATION", "The stored hard expiration cannot be applied.")
	}
	b, err := scanSandbox(tx.QueryRow(ctx, `SELECT `+sandboxFields+` FROM runtime_sandboxes b
		WHERE b.tenant_id=$1 AND b.id=$3 AND $4<=clock_timestamp()
		FOR NO KEY UPDATE OF b`, actor.TenantID, actor.UserID, work.Payload.SandboxID, time.UnixMicro(expiry.Deadline).UTC()))
	if errors.Is(err, pgx.ErrNoRows) || sessionNotFound(err) {
		return conflicts("STALE_OPERATION", "The sandbox deadline changed or its sandbox is no longer available.")
	}
	if err != nil {
		return err
	}
	if b.ActiveOperation != job.ID || b.ProjectID != valueOrEmpty(job.ProjectID) || !expiry.matches(b) {
		return conflicts("STALE_OPERATION", "The original deadline or sandbox ownership changed.")
	}
	work.Sandbox, work.Actor = b, actor
	if !expiry.idleTransition() {
		return nil
	}
	if !time.Now().Before(b.accessDeadline()) {
		return conflicts("EXPIRED", "A computation deadline superseded the scheduled idle transition.")
	}
	if b.ProviderKind == runtime.E2BKind {
		tag, err := tx.Exec(ctx, `UPDATE operations SET provider_dispatched=true WHERE tenant_id=$1 AND id=$2 AND NOT provider_dispatched`,
			actor.TenantID, job.ID)
		work.Dispatch = err == nil && tag.RowsAffected() == 1
		return err
	}
	return nil
}

type expiredE2BObserver interface {
	ConfirmSandboxAbsent(context.Context, runtime.Ref) (bool, error)
}

func (s *Service) expireSandbox(ctx context.Context, job *claim, provider runtime.Provider, work runtimeWork) runtimeResult {
	b := work.Sandbox
	expiry := work.Payload.Expiry
	if expiry.idleTransition() {
		until, cancel := context.WithDeadline(ctx, b.accessDeadline())
		defer cancel()
		return s.applyIdleTransition(until, job, provider, work)
	}
	destroy := b.Readiness.DesiredState == "DELETED" || expiry.intendedState(b.ProviderKind) == "DELETED"
	target := "KILLED"
	if destroy {
		target = "DELETED"
	}
	if b.State == "KILLED" && destroy {
		// A finished hard expiry or explicit kill already fenced the instance.
		return runtimeResult{State: target, Desired: target, Observed: runtime.Instance{ID: valueOrEmpty(b.ProviderID)}}
	}
	if !b.CreateDispatched {
		return killOnRuntime(ctx, provider, work, destroy, false)
	}
	if provider.Kind() == runtime.NativeKind {
		return expireNativeSandbox(ctx, provider, work, target)
	}
	ref := b.ref()
	if ref.ID == "" {
		found, err := provider.FindCreation(ctx, b.CreationKey)
		if err != nil {
			return unknownExpiry(target, "Creation was dispatched and the owning sandbox is not yet observable.")
		}
		ref.ID = found.ID
	}
	observed, err := provider.Get(ctx, ref)
	if runtime.IsMissing(err) {
		proof, ok := provider.(expiredE2BObserver)
		// The API hides sandboxes in KILLING from both detail and inventory.
		// Even a known upstream timeout and an empty inventory are insufficient.
		if ok && b.Readiness.TerminationAcceptedAt != nil {
			absent, err := proof.ConfirmSandboxAbsent(ctx, ref)
			if err == nil && absent {
				return runtimeResult{State: target, Desired: target, TerminationObserved: true, Observed: runtime.Instance{ID: ref.ID}}
			}
		}
		return unknownExpiry(target, "The owning E2B sandbox has no confirmed termination or retained state.")
	}
	if err != nil {
		return unknownExpiry(target, "The owning E2B sandbox could not be observed.")
	}
	if observed.State == "paused" && observed.PauseMode != "" && !b.TerminationDispatched && !destroy {
		// A confirmed E2B pause has already released compute. The provider
		// continues to own its separately configured snapshot retention.
		return runtimeResult{State: "HIBERNATED", Desired: "HIBERNATED", Observed: observed}
	}
	if b.TerminationDispatched {
		if b.Readiness.TerminationAcceptedAt != nil {
			return pendingExpiry(target, observed)
		}
		return unknownExpiry(target, "A previous E2B termination has no verified receipt.")
	}
	if err := s.claimExpiryTermination(ctx, job, b, *work.Payload.Expiry, ref.ID); err != nil {
		return unknownExpiry(target, "The durable E2B termination dispatch could not be confirmed.")
	}
	if err := provider.Kill(ctx, ref); err != nil {
		return unknownExpiry(target, "E2B has no verified termination receipt. The original dispatch will be reconciled.")
	}
	result := pendingExpiry(target, runtime.Instance{ID: ref.ID})
	result.TerminationAccepted = true
	return result
}

func (s *Service) claimExpiryTermination(ctx context.Context, job *claim, b sandboxRecord, expiry sandboxExpiry, ref string) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(ctx, tx, job); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET termination_dispatched=true,provider_sandbox_id=$7,version=version+1
			WHERE tenant_id=$1 AND id=$2 AND active_operation_id=$3 AND incarnation_id=$4 AND ownership_generation=$5
			AND CASE $8 WHEN 'delete_at' THEN delete_at WHEN 'max_runtime_seconds' THEN runtime_limit_at
				WHEN 'idle_timeout_seconds' THEN idle_deadline_at WHEN 'idle_delete_seconds' THEN idle_delete_at ELSE hard_expires_at END=$6
			AND NOT termination_dispatched AND (provider_sandbox_id IS NULL OR provider_sandbox_id=$7)`,
			job.Command.Actor.TenantID, b.ID, job.ID, b.Readiness.IncarnationID, b.Ownership, time.UnixMicro(expiry.Deadline).UTC(), ref, expiry.reason())
		if err == nil && tag.RowsAffected() != 1 {
			return errLeaseLost
		}
		return err
	})
}

func expireNativeSandbox(ctx context.Context, provider runtime.Provider, work runtimeWork, target string) runtimeResult {
	b := work.Sandbox
	refs := []runtime.Ref{b.ref()}
	if key := work.Payload.Expiry.RestoreKey; key != "" && key != b.CreationKey {
		refs = append(refs, runtime.Ref{ID: key, CreationKey: key})
	}
	if refs[0].ID == "" {
		refs[0].ID = refs[0].CreationKey
	}
	var original runtime.Instance
	for _, ref := range refs {
		stop := provider.Kill
		if native, ok := provider.(runtime.NativeDeadlineStopper); ok {
			stop = native.StopAtDeadline
		}
		if err := stop(ctx, ref); err != nil {
			return unknownExpiry(target, "The owning Native Host could not confirm a stop at the hard deadline.")
		}
		observed, err := provider.Get(ctx, ref)
		if err != nil || observed.State != "stopped" || observed.ID != ref.ID {
			return unknownExpiry(target, "The Native Host has no matching cleanup receipt.")
		}
		if ref.CreationKey == b.CreationKey {
			original = observed
		}
	}
	return verifiedNativeStop(work, target, original)
}

func verifiedNativeStop(work runtimeWork, target string, observed runtime.Instance) runtimeResult {
	b := work.Sandbox
	recovery := observed.WorkspaceRecovery
	if recovery != nil && (b.WorkspaceID == nil || b.WorkspaceLeaseEpoch == nil || b.WorkspaceGeneration == nil ||
		recovery.ID != b.CreationKey || recovery.TenantID != work.Actor.TenantID || recovery.ProjectID != b.ProjectID ||
		recovery.SandboxID != b.ID || recovery.WorkspaceID != *b.WorkspaceID || recovery.IncarnationID != b.Readiness.IncarnationID ||
		recovery.LeaseEpoch != *b.WorkspaceLeaseEpoch || recovery.Generation > int64(*b.WorkspaceGeneration) ||
		!recovery.Binding.Valid() || recovery.PreservedAt.IsZero() || recovery.Size <= 0) {
		return unknownExpiry(target, "The Native recovery disk did not match the original workspace attachment.")
	}
	return runtimeResult{State: target, Desired: target, Observed: observed}
}

func saveSandboxExpiryEvidence(ctx context.Context, tx pgx.Tx, job *claim, b sandboxRecord, expiry *sandboxExpiry, result runtimeResult) error {
	tenant := job.Command.Actor.TenantID
	if expiry == nil {
		return conflicts("STALE_OPERATION", "The stored expiry receipt is incomplete.")
	}
	evidence := sandboxExpiryEvidence{OperationID: job.ID, Reason: expiry.reason(), IdleAction: expiry.IdleAction, Deadline: time.UnixMicro(expiry.Deadline).UTC(), State: result.State,
		WorkspaceID: b.WorkspaceID, LastCheckpointID: b.WorkspaceCheckpoint,
		UncheckpointedChanges: b.WorkspaceID != nil && b.CreateDispatched && (!expiry.idleTransition() ||
			expiry.IdleAction == "stop"), NativeRecovery: result.Observed.WorkspaceRecovery}
	if b.Readiness.HardExpiry != nil && b.Readiness.HardExpiry.NativeRecovery != nil && b.Readiness.HardExpiry.NativeRecovery.IncarnationID == b.Readiness.IncarnationID && evidence.NativeRecovery == nil {
		evidence.NativeRecovery = b.Readiness.HardExpiry.NativeRecovery
	}
	if b.WorkspaceCheckpoint != nil {
		if err := tx.QueryRow(ctx, `SELECT generation,created_at FROM workspace_checkpoints
			WHERE tenant_id=$1 AND project_id=$2 AND workspace_id=$3 AND id=$4`, tenant, b.ProjectID, b.WorkspaceID,
			b.WorkspaceCheckpoint).Scan(&evidence.LastCheckpointGeneration, &evidence.LastCheckpointAt); err != nil {
			return err
		}
	}
	if err := recordRecoveryWindow(ctx, tx, job, b, &evidence); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET hard_expiry_evidence=$5
		WHERE tenant_id=$1 AND id=$2 AND active_operation_id=$3 AND incarnation_id=$4`, tenant, b.ID, job.ID, b.Readiness.IncarnationID, evidence)
	if err == nil && tag.RowsAffected() != 1 {
		return errLeaseLost
	}
	return err
}

func unknownExpiry(target, reason string) runtimeResult {
	return runtimeResult{State: "UNKNOWN", Desired: target, Problem: &Error{Code: "PROVIDER_TERMINATION_UNVERIFIED", Message: reason,
		Status: http.StatusServiceUnavailable, Retryable: true}}
}

func pendingExpiry(target string, observed runtime.Instance) runtimeResult {
	state := "KILLING"
	if target == "DELETED" {
		state = "DELETING"
	}
	return runtimeResult{State: state, Desired: target, Observed: observed,
		Problem: &Error{Code: "PROVIDER_TERMINATION_PENDING", Message: "E2B termination is awaiting an authenticated observation.",
			Status: http.StatusServiceUnavailable, Retryable: true}}
}

// The row lock commits the winning deadline and operation together. Rechecking
// after acquisition also covers an activity write that committed during the scan.
// Keep an accepted exec protected until its terminal result or a stronger
// limit. Do not let either inactivity timer outrank a hard cap on an active job.
const idlePermitted = `(b.inactivity_policy_enabled IS NOT TRUE OR NOT EXISTS (
 SELECT 1 FROM operations ex WHERE (ex.tenant_id,ex.id)=(b.tenant_id,b.active_operation_id)
 AND ex.kind='sandbox.exec' AND ex.status IN ('pending','running','cancel_requested')))`

const sandboxDue = `CROSS JOIN LATERAL (
	SELECT deadline,reason,priority FROM (VALUES
		(0,b.delete_at,'delete_at'),
 (1,CASE WHEN ` + idlePermitted + ` THEN b.idle_delete_at END,'idle_delete_seconds'),
		(2,CASE WHEN b.state NOT IN ('STOPPED','KILLED') THEN b.hard_expires_at END,'hard_expires_at'),
		(3,CASE WHEN b.state NOT IN ('STOPPED','KILLED') THEN b.runtime_limit_at END,'max_runtime_seconds'),
		(4,CASE WHEN b.state='RUNNING' AND b.desired_state='RUNNING' AND ` + idlePermitted + ` THEN b.idle_deadline_at END,'idle_timeout_seconds')
	) dates(priority,deadline,reason) WHERE deadline<=statement_timestamp() ORDER BY priority LIMIT 1
) due`

// All components of the current attempt share its worker's bounded operation
// lease. Leases for completed attempts or runs cannot keep an orphan Guest active.
const sandboxTestActivity = `t.kind='test.run' AND t.status='running' AND t.lease_until>statement_timestamp()
	AND EXISTS(SELECT 1 FROM test_runs r JOIN test_jobs j ON (j.tenant_id,j.project_id,j.run_id)=(r.tenant_id,r.project_id,r.id)
		WHERE (r.tenant_id,r.project_id,r.operation_id)=(t.tenant_id,b.project_id,t.id) AND r.state='running'
		AND j.result->>'job_id'=a.test_job_id AND j.result->'attempts'->-1->>'attempt_id'=a.test_attempt_id
		AND j.result->>'state' IN ('provisioning','running','collecting_artifacts'))`

func expiryStillDue(ctx context.Context, tx pgx.Tx, box expiredSandbox) (bool, error) {
	var expiry sandboxExpiry
	var deadline time.Time
	err := tx.QueryRow(ctx, `SELECT due.deadline,due.reason,b.incarnation_id,b.ownership_generation,coalesce(b.idle_action,'')
		FROM runtime_sandboxes b `+sandboxDue+` WHERE b.tenant_id=$1 AND b.id=$2 AND b.active_operation_id=$3`,
		box.Actor.TenantID, box.ID, box.Active).Scan(&deadline, &expiry.Reason, &expiry.Incarnation, &expiry.Ownership, &expiry.IdleAction)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	expiry.Deadline = deadline.UnixMicro()
	if expiry.Reason != idleTimeoutReason {
		expiry.IdleAction = ""
	}
	expected := box.Expiry
	expected.RestoreKey = ""
	if expiry != expected || expiry.Reason != idleTimeoutReason || box.Parent == nil {
		return expiry == expected, nil
	}
	// Test execution acquires the parent's operation first. A non-blocking
	// lock here defers this candidate if the parent is renewing or settling.
	var active bool
	err = tx.QueryRow(ctx, `SELECT `+sandboxTestActivity+` FROM runtime_sandboxes b
		JOIN operations a ON (a.tenant_id,a.id)=(b.tenant_id,b.active_operation_id)
		JOIN operations t ON (t.tenant_id,t.id)=(b.tenant_id,b.parent_test_operation_id)
		WHERE b.tenant_id=$1 AND b.id=$2 FOR NO KEY UPDATE OF t SKIP LOCKED`, box.Actor.TenantID, box.ID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return !active, err
}

func (s *Service) applyIdleTransition(ctx context.Context, job *claim, provider runtime.Provider, work runtimeWork) runtimeResult {
	b, expiry := work.Sandbox, work.Payload.Expiry
	target := expiry.intendedState(b.ProviderKind)
	if !slices.Contains(idleActions(provider, b.WorkspaceID != nil), expiry.IdleAction) {
		return unknownExpiry(target, "The configured idle action is unavailable on the owning runtime.")
	}

	switch target {
	case "HIBERNATED":
		// Reuse the snapshot operation identity to recover a lost receipt.
		transition := *job
		if b.ProviderKind == runtime.E2BKind {
			transition.Kind = e2bHibernateOperation
			return e2bLifecycleResult(ctx, provider, &transition, work)
		}
		transition.Kind = nativeHibernateOperation
		work.Payload.SnapshotID = nativeOperationKey("snapshot", job.ID)
		return nativeSnapshotResult(ctx, provider, &transition, work)
	case "PAUSED":
		lifecycle := provider.(runtime.ResidentLifecycle)
		err := lifecycle.SetResidentPause(ctx, b.ref(), true)
		observed, probeErr := provider.Get(ctx, b.ref())
		if probeErr == nil && observed.State == "paused" && observed.ID == b.ref().ID {
			return runtimeResult{State: target, Desired: target, Observed: observed}
		}
		if err != nil && !runtime.IsUncertain(err) && probeErr == nil && observed.State == "running" {
			return unknownExpiry(target, "The Native Host has not completed the resident pause.")
		}
	case "STOPPED":
		lifecycle := provider.(runtime.GracefulStopper)
		if err := lifecycle.GracefulStop(ctx, b.ref()); err == nil {
			observed, err := provider.Get(ctx, b.ref())
			if err == nil && observed.State == "stopped" && observed.ID == b.ref().ID {
				if b.Budget.InactivityEnabled && !observed.GracefulShutdown {
					return unknownExpiry(target, "The Host did not confirm graceful shutdown.")
				}
				return verifiedNativeStop(work, target, observed)
			}
		}
	}
	return unknownExpiry(target, "The idle transition has no matching runtime observation.")
}
