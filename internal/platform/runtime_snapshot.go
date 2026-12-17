package platform

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const (
	nativeHibernateOperation       = "sandbox.hibernate_native"
	nativeRestoreOperation         = "sandbox.restore_native"
	nativeExplicitRestoreOperation = "sandbox.restore_native_explicit"
	nativeCaptureOperation         = "sandbox.capture_native"
)

func nativeSnapshotOperation(kind string) bool {
	return kind == nativeHibernateOperation || kind == nativeRestoreOperation || kind == nativeExplicitRestoreOperation || kind == nativeCaptureOperation
}

func nativeOperationKey(prefix, opID string) string {
	return prefix + "-" + strings.TrimPrefix(opID, "op_")
}

type SandboxSnapshot struct {
	ReclaimState         string `json:"reclaim_state"`
	CanReclaim           bool   `json:"can_reclaim"`
	ReclaimBlockedReason string `json:"reclaim_blocked_reason,omitempty"`
	ReclaimError         string `json:"reclaim_error,omitempty"`
	ID                   string `json:"snapshot_id"`
	Kind                 string `json:"kind"`
	State                string `json:"state"`
	ArtifactManifestID   string `json:"artifact_manifest_id"`
	Size                 int64  `json:"size_bytes"`
}

type SandboxSnapshotPage struct {
	Items      []SandboxSnapshot `json:"items"`
	NextCursor *string           `json:"next_cursor"`
}

func (s *SandboxSnapshot) populate(manifest runtime.NativeSnapshot, consumed bool) {
	s.Kind, s.State, s.ArtifactManifestID = "vm_full", "ready", s.ID
	if consumed {
		s.State = "consumed"
	}
	s.CanReclaim = s.ReclaimBlockedReason == ""
	s.Size = manifest.Memory.Size + manifest.State.Size + manifest.WorkDisk.Size
}

type SnapshotRecord struct {
	SandboxSnapshot
	Name        string    `json:"name"`
	CreatedAt   time.Time `json:"created_at"`
	SandboxID   string    `json:"sandbox_id"`
	SandboxName string    `json:"sandbox_name"`
	ProjectID   string    `json:"project_id"`
	ProjectName string    `json:"project_name"`
}

type SnapshotPage struct {
	Items      []SnapshotRecord `json:"items"`
	NextCursor *string          `json:"next_cursor"`
}

// ListSnapshots applies the same ownership rule as readOwnSandbox before paging.
// Administrative resource access alone does not grant access to snapshot history.
func (s *Service) ListSnapshots(ctx context.Context, actor Actor, cursor string, limit int) (SnapshotPage, error) {
	if (cursor != "" && !ValidID(cursor)) || limit < 1 || limit > 200 {
		return SnapshotPage{}, Invalid("Invalid snapshot pagination.")
	}
	rows, err := s.pool.Query(ctx, `SELECT n.id,n.name,n.created_at,b.id,b.name,p.id,p.name,
		n.manifest,n.restored_incarnation_id IS NOT NULL OR n.resumed_in_source,`+reclaimColumns+snapshotJoin+` AND n.id>$4 ORDER BY n.id LIMIT $5`,
		actor.TenantID, actor.UserID, actor.Role, cursor, limit+1)
	if err != nil {
		return SnapshotPage{}, err
	}
	defer rows.Close()
	page := SnapshotPage{Items: make([]SnapshotRecord, 0, limit)}
	for rows.Next() {
		if len(page.Items) == limit {
			page.NextCursor = &page.Items[len(page.Items)-1].ID
			break
		}
		var item SnapshotRecord
		var manifest runtime.NativeSnapshot
		var consumed bool
		if err := rows.Scan(&item.ID, &item.Name, &item.CreatedAt, &item.SandboxID, &item.SandboxName,
			&item.ProjectID, &item.ProjectName, &manifest, &consumed, &item.ReclaimState, &item.ReclaimBlockedReason, &item.ReclaimError); err != nil {
			return SnapshotPage{}, err
		}
		item.populate(manifest, consumed)
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

func (s *Service) HasNativeSnapshots(actor Actor) bool {
	return slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(config RuntimeBinding) bool {
		snapshotter, ok := config.Provider.(runtime.NativeSnapshotLifecycle)
		return ok && snapshotter.AllowsFullSnapshot()
	})
}

func (s *Service) ListSandboxSnapshots(ctx context.Context, actor Actor, sandbox, cursor string, limit int) (SandboxSnapshotPage, error) {
	if (cursor != "" && !ValidID(cursor)) || limit < 1 || limit > 200 {
		return SandboxSnapshotPage{}, Invalid("Invalid snapshot pagination.")
	}
	if _, err := readOwnSandbox(ctx, s.pool, actor, sandbox, false); err != nil {
		return SandboxSnapshotPage{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT n.id,n.manifest,n.restored_incarnation_id,n.resumed_in_source,`+reclaimColumns+snapshotJoin+`
 AND b.id=$4 AND n.id>$5 ORDER BY n.id LIMIT $6`,
		actor.TenantID, actor.UserID, actor.Role, sandbox, cursor, limit+1)
	if err != nil {
		return SandboxSnapshotPage{}, err
	}
	defer rows.Close()
	page := SandboxSnapshotPage{Items: make([]SandboxSnapshot, 0, limit)}
	for rows.Next() {
		if len(page.Items) == limit {
			page.NextCursor = &page.Items[len(page.Items)-1].ID
			break
		}
		var item SandboxSnapshot
		var manifest runtime.NativeSnapshot
		var restored *string
		var resumed bool
		if err := rows.Scan(&item.ID, &manifest, &restored, &resumed, &item.ReclaimState, &item.ReclaimBlockedReason, &item.ReclaimError); err != nil {
			return SandboxSnapshotPage{}, err
		}
		item.populate(manifest, restored != nil || resumed)
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

func retryInterruptedLifecycle(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, b sandboxRecord) (Operation, error) {
	op, err := scanOperation(tx.QueryRow(ctx, `UPDATE operations o SET status='pending',available_at=now(),
		attempt_count=0,version=version+1,completed_at=NULL,error_code=NULL,error_message=NULL,retryable=false
		WHERE tenant_id=$1 AND id=$2 AND status='failed' AND retryable
		AND kind=ANY($3::text[]) AND (kind<>$6 OR $5::text='admin')
		AND (o.user_id=$4 OR $5::text='admin') RETURNING `+operationFields,
		actor.TenantID, b.ActiveOperation, []string{nativeHibernateOperation, nativeRestoreOperation, nativeExplicitRestoreOperation, nativeCaptureOperation,
			e2bHibernateOperation, e2bResumeOperation},
		actor.UserID, actor.Role, nativeExplicitRestoreOperation))
	if err != nil {
		var problem *Error
		if errors.As(err, &problem) && problem.Status == http.StatusNotFound {
			return Operation{}, conflicts("LIFECYCLE_OUTCOME_UNKNOWN", "The interrupted lifecycle operation is not available for retry.")
		}
		return Operation{}, err
	}
	return op, record(ctx, tx, cmd, &b.ProjectID, &op.ID, "sandbox.reconcile", b.ID, "pending")
}

func prepareNativeSnapshotOperation(ctx context.Context, tx pgx.Tx, actor Actor, job *claim, work *runtimeWork) error {
	b := work.Sandbox
	if !ValidID(work.Payload.SnapshotID) || b.WorkspaceID != nil {
		return Invalid("The persisted Native snapshot operation is invalid.")
	}
	restore := job.Kind == nativeRestoreOperation || job.Kind == nativeExplicitRestoreOperation
	if restore {
		var networked bool
		err := tx.QueryRow(ctx, `SELECT COALESCE((manifest->>'Networked')::boolean,(manifest->>'networked')::boolean,false)
			FROM runtime_native_snapshots WHERE tenant_id=$1 AND sandbox_id=$2 AND id=$3`,
			actor.TenantID, b.ID, work.Payload.SnapshotID).Scan(&networked)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		work.SnapshotNetworked = networked
	}
	if err := tx.QueryRow(ctx, `SELECT provider_dispatched FROM operations WHERE tenant_id=$1 AND id=$2`, actor.TenantID, job.ID).
		Scan(&work.LifecycleDispatched); err != nil {
		return err
	}
	if restore && work.SnapshotNetworked && !work.Cancelled {
		guest, err := restoreGuestDelivery(ctx, tx, actor.TenantID, b)
		if err != nil {
			return err
		}
		work.Guest = guest
	}
	if work.LifecycleDispatched || work.Cancelled {
		return nil
	}
	if !time.Now().Before(b.accessDeadline()) {
		return conflicts("EXPIRED", "The sandbox hard deadline has elapsed.")
	}
	transition, desired := "RESUMING", "RUNNING"
	if job.Kind == nativeHibernateOperation || job.Kind == nativeCaptureOperation {
		if err := b.canExecute(); err != nil {
			return err
		}
		transition, desired = "HIBERNATING", "HIBERNATED"
		if job.Kind == nativeCaptureOperation {
			desired = "PAUSED"
		}
	} else if (b.State != "HIBERNATED" && b.State != "PAUSED") || valueOrEmpty(b.NativeSnapshotID) != work.Payload.SnapshotID {
		return conflicts("STALE_OPERATION", "The selected Native snapshot no longer owns this sandbox.")
	}
	if _, err := tx.Exec(ctx, `UPDATE operations SET provider_dispatched=true WHERE tenant_id=$1 AND id=$2`, actor.TenantID, job.ID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET state=$3,desired_state=$4,guest_agent_ready=false,build_verified=false,
		environment_tools_ready=false,version=version+1 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, b.ID, transition, desired)
	work.LifecycleDispatched = err == nil
	return err
}

func nativeSnapshotResult(ctx context.Context, provider runtime.Provider, job *claim, work runtimeWork) runtimeResult {
	b := work.Sandbox
	lifecycle, ok := provider.(runtime.NativeSnapshotLifecycle)
	if !ok || !lifecycle.AllowsFullSnapshot() {
		return runtimeResult{Problem: Unsupported("The Native Host does not provide full snapshots.")}
	}
	if work.Cancelled && !work.LifecycleDispatched {
		return runtimeResult{Cancelled: true}
	}
	if job.Kind == nativeHibernateOperation || job.Kind == nativeCaptureOperation {
		id := work.Payload.SnapshotID
		var snapshot runtime.NativeSnapshot
		var err error
		capture := job.Kind == nativeCaptureOperation
		if capture {
			capturer, ok := provider.(runtime.NativeCaptureLifecycle)
			if !ok {
				return runtimeResult{Problem: Unsupported("Resident snapshot capture is unavailable on this host.")}
			}
			if work.Cancelled {
				snapshot, err = capturer.GetCapturedSnapshot(ctx, b.ref(), id)
			} else {
				snapshot, err = capturer.CaptureSnapshot(ctx, b.ref(), id)
			}
		} else if work.Cancelled {
			snapshot, err = lifecycle.GetSnapshot(ctx, b.ref(), id)
		} else {
			snapshot, err = lifecycle.Hibernate(ctx, b.ref(), id)
		}
		if err == nil && snapshot.ID == id && snapshot.Source == b.ref() && snapshot.BuildRef == b.BuildRef && snapshot.SourceRetained == capture &&
			snapshot.Host == b.ProviderIdentity && snapshot.Format != "" && snapshot.Release == runtime.NativeFirecrackerVersion &&
			snapshot.Memory.Size > 0 && snapshot.State.Size > 0 && snapshot.WorkDisk.Size > 0 &&
			digestPattern.MatchString(snapshot.Memory.SHA256) && digestPattern.MatchString(snapshot.State.SHA256) && digestPattern.MatchString(snapshot.WorkDisk.SHA256) {
			state, observed := "HIBERNATED", runtime.Instance{ID: b.ref().ID, State: "stopped"}
			if capture {
				observed, err = provider.Get(ctx, b.ref())
				if err != nil || observed.State != "paused" && observed.State != "stopped" {
					return interruptedLifecycle("HIBERNATING", "PAUSED")
				}
				if observed.State == "paused" {
					state = "PAUSED"
				}
			}
			return runtimeResult{State: state, Desired: state, Observed: observed,
				NativeSnapshot: &snapshot}
		}
		if err != nil && !runtime.IsUncertain(err) && !work.Cancelled {
			result := observeRuntime(ctx, provider, b, b.ref())
			if result.State == "RUNNING" && result.Readiness.GuestAgentReady {
				result.Desired, result.Problem = "RUNNING", runtimeProblem(err)
				return result
			}
		}
		desired := "HIBERNATED"
		if capture {
			desired = "PAUSED"
		}
		return interruptedLifecycle("HIBERNATING", desired)
	}

	key := nativeOperationKey("restore", job.ID)
	ref := runtime.Ref{ID: key, CreationKey: key}
	var instance runtime.Instance
	var err error
	if work.Cancelled {
		instance, err = provider.FindCreation(ctx, key)
	} else {
		request := runtime.CreateRequest{
			CreationKey: key, BuildRef: b.BuildRef, Timeout: time.Until(b.HardExpiresAt), CPUCount: b.CPUCount, MemoryMB: b.MemoryMB, DiskSizeMB: b.DiskSizeMB,
			Config: nativeRestoreNetworkConfig(work),
		}
		instance, err = lifecycle.RestoreSnapshot(ctx, work.Payload.SnapshotID, request)
	}
	if err != nil {
		if !work.Cancelled && !runtime.IsUncertain(err) {
			old, probeErr := provider.Get(ctx, b.ref())
			if probeErr == nil && (old.State == "paused" || old.State == "stopped") {
				state := "HIBERNATED"
				if old.State == "paused" {
					state = "PAUSED"
				}
				return runtimeResult{State: state, Desired: state, Observed: old, Problem: runtimeProblem(err)}
			}
		}
		return interruptedLifecycle("RESUMING", "RUNNING")
	}
	if instance.ID != ref.ID || instance.State != "running" || instance.EndAt.IsZero() || instance.EndAt.After(b.HardExpiresAt) {
		return interruptedLifecycle("RESUMING", "RUNNING")
	}
	observed := observeRuntime(ctx, provider, b, ref)
	if observed.Observed.ID != key || observed.State != "RUNNING" || observed.Problem != nil || !observed.Readiness.GuestAgentReady || !observed.Readiness.BuildVerified {
		return interruptedLifecycle("RESUMING", "RUNNING")
	}
	observed.Desired, observed.RestoreKey = "RUNNING", key
	return observed
}

func interruptedLifecycle(state, desired string) runtimeResult {
	return runtimeResult{State: state, Desired: desired, Problem: &Error{Code: "LIFECYCLE_OUTCOME_UNKNOWN",
		Message: "The sandbox transition was dispatched, but its final provider state has not been confirmed.", Status: 503, Retryable: true}}
}

// Only the identity, generation and network switch are fixed for the new
// Native instance. Current project/user policies and a fresh lease arrive
// through deliverGuest after the Guest is ready.
func nativeRestoreNetworkConfig(work runtimeWork) *runtime.GuestConfig {
	if !work.SnapshotNetworked || work.Guest == nil {
		return nil
	}
	g := work.Guest.GuestConfig
	return &runtime.GuestConfig{TenantID: g.TenantID, ProjectID: g.ProjectID, SandboxID: g.SandboxID, Generation: g.Generation, NetworkEnabled: true}
}

func publishNativeCapture(ctx context.Context, tx pgx.Tx, actor Actor, job *claim, work runtimeWork, manifest runtime.NativeSnapshot) error {
	b := work.Sandbox
	if _, err := tx.Exec(ctx, `INSERT INTO runtime_native_snapshots(tenant_id,id,sandbox_id,source_incarnation_id,manifest,name)
		VALUES($1,$2,$3,$4,$5,$6)`, actor.TenantID, manifest.ID, b.ID, b.Readiness.IncarnationID, manifest, work.Payload.SnapshotName); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET native_snapshot_id=$3 WHERE tenant_id=$1 AND id=$2
		AND active_operation_id=$4 AND incarnation_id=$5 AND ownership_generation=$6`,
		actor.TenantID, b.ID, manifest.ID, job.ID, b.Readiness.IncarnationID, b.Ownership)
	if err == nil && tag.RowsAffected() != 1 {
		return errLeaseLost
	}
	return err
}

func publishNativeResidentResume(ctx context.Context, tx pgx.Tx, actor Actor, job *claim, b sandboxRecord) error {
	tag, err := tx.Exec(ctx, `UPDATE runtime_native_snapshots SET resumed_in_source=true
		WHERE tenant_id=$1 AND sandbox_id=$2 AND id=$3 AND restored_incarnation_id IS NULL`, actor.TenantID, b.ID, b.NativeSnapshotID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errLeaseLost
	}
	tag, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET native_snapshot_id=NULL WHERE tenant_id=$1 AND id=$2
		AND active_operation_id=$3 AND incarnation_id=$4 AND ownership_generation=$5`, actor.TenantID, b.ID, job.ID, b.Readiness.IncarnationID, b.Ownership)
	if err == nil && tag.RowsAffected() != 1 {
		return errLeaseLost
	}
	return err
}

func publishNativeRestore(ctx context.Context, tx pgx.Tx, actor Actor, job *claim, work runtimeWork, key string) error {
	b := work.Sandbox
	incarnation := "inc_" + strings.TrimPrefix(job.ID, "op_")
	tag, err := tx.Exec(ctx, `UPDATE runtime_native_snapshots SET restored_incarnation_id=$4
		WHERE tenant_id=$1 AND sandbox_id=$2 AND id=$3 AND restored_incarnation_id IS NULL`,
		actor.TenantID, b.ID, work.Payload.SnapshotID, incarnation)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errLeaseLost
	}
	tag, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET incarnation_id=$3,creation_key=$4,ownership_generation=ownership_generation+1,native_snapshot_id=NULL
		WHERE tenant_id=$1 AND id=$2 AND active_operation_id=$5 AND incarnation_id=$6 AND ownership_generation=$7 AND provider_sandbox_id=$4`,
		actor.TenantID, b.ID, incarnation, key, job.ID, b.Readiness.IncarnationID, b.Ownership)
	if err == nil && tag.RowsAffected() != 1 {
		return errLeaseLost
	}
	return err
}
