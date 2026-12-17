package platform

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const (
	sandboxStart  = "sandbox.start"
	sandboxStop   = "sandbox.stop"
	sandboxReboot = "sandbox.reboot"
)

func powerOperation(kind string) bool {
	return kind == sandboxVolumeAttach || kind == sandboxAttach || kind == sandboxStart || kind == sandboxStop || kind == sandboxReboot
}

func supportsStop(provider runtime.Provider) bool {
	if provider.Kind() == runtime.NativeKind {
		graceful, ok := provider.(runtime.GracefulStopper)
		return ok && graceful.AllowsGracefulStop()
	}
	_, export := provider.(runtime.WorkspaceCheckpointExporter)
	_, install := provider.(runtime.WorkspaceImporter)
	return provider.Kind() == runtime.E2BKind && export && install && runtime.GuestWorkspaceAvailable(provider)
}

func (s *Service) HasSandboxStop(actor Actor) bool {
	return slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(binding RuntimeBinding) bool {
		return supportsStop(binding.Provider)
	})
}

func (s *Service) SandboxPower(ctx context.Context, cmd Command, id, action string, save bool, version *int) (Operation, error) {
	kind := "sandbox." + action
	if !powerOperation(kind) || kind == sandboxVolumeAttach || kind == sandboxAttach || !ValidID(id) {
		return Operation{}, Invalid("Specify an existing sandbox and a supported power action.")
	}
	return mutate(ctx, s, cmd, kind, []any{id, save, version},
		func(tx pgx.Tx, actor Actor) error { return authorizeSandboxWrite(ctx, tx, actor, id, nil) },
		func(tx pgx.Tx, actor Actor) (Operation, error) {
			b, err := readSandbox(ctx, tx, actor, id, true)
			if err != nil {
				return Operation{}, err
			}
			if version != nil && b.Version != *version {
				return Operation{}, StaleVersion()
			}
			if err := runtimeBusy(ctx, tx, actor, b); err != nil {
				return Operation{}, err
			}
			if b.HostUnverified {
				return Operation{}, nativePlacementUnavailable("NATIVE_HOST_UNKNOWN", "The owning Native Host is not verified.")
			}
			if kind == sandboxStart {
				b.renewColdDeadline(time.Now())
			}
			if b.idleDeletionDue(time.Now()) || !time.Now().Before(b.accessDeadline()) {
				return Operation{}, conflicts("EXPIRED", "The sandbox deadline or running budget elapsed.")
			}
			if save && (b.WorkspaceID == nil || kind == sandboxStart) {
				return Operation{}, Invalid("Saving requires a running Guest with an attached workspace.")
			}
			provider, err := s.providerFor(actor, b)
			if err != nil {
				return Operation{}, err
			}
			payload := runtimeOperation{SandboxID: b.ID}
			if kind == sandboxStart {
				if err := checkColdStartState(b); err != nil {
					return Operation{}, err
				}
			} else {
				if !supportsStop(provider) || (provider.Kind() == runtime.E2BKind && b.WorkspaceID == nil) {
					return Operation{}, Unsupported("Controlled stop needs a shutdown-capable Native Guest or a checkpoint-enabled E2B workspace.")
				}
				if b.WorkspaceID != nil {
					payload.Checkpoint = &guestCheckpointRequest{IncludeNew: true}
				}
				if err := s.checkPowerStop(ctx, tx, actor, b, payload); err != nil {
					return Operation{}, err
				}
			}
			if kind != sandboxStop {
				if _, _, err := s.checkPowerStart(ctx, tx, actor, b); err != nil {
					return Operation{}, err
				}
				if err := retainPowerBuild(ctx, tx, actor, b, &payload); err != nil {
					return Operation{}, err
				}
			}
			return enqueuePower(ctx, tx, actor, cmd, b, kind, payload)
		})
}

func retainPowerBuild(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, payload *runtimeOperation) error {
	if b.ProviderKind != runtime.E2BKind {
		return nil
	}
	payload.PowerRetention = b.Readiness.ProviderRetention
	// Reuse the pinned build's defaults, not the observed machine's CPU and RAM as overrides.
	err := tx.QueryRow(ctx, `SELECT coalesce((payload->>'e2b_build_defaults')::boolean,false)
		FROM operations WHERE tenant_id=$1 AND resource_id=$2 AND kind='sandbox.create'`, actor.TenantID, b.ID).Scan(&payload.E2BBuildDefaults)
	if err != nil {
		return visibleError(err)
	}
	return nil
}

func enqueuePower(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, b sandboxRecord, kind string, payload runtimeOperation) (Operation, error) {
	op, err := enqueueRuntime(ctx, tx, actor, cmd, NewID("op"), b.ProjectID, b.ID, kind, payload)
	if err != nil {
		return Operation{}, err
	}
	_, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET active_operation_id=$3,version=version+1 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, b.ID, op.ID)
	return op, err
}

// The public session projection deliberately hides foreign owners. Query the
// underlying binding instead of treating a redacted session ID as unbound.
func verifyPowerSession(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord) error {
	var authorized bool
	err := tx.QueryRow(ctx, `SELECT b.session_id IS NULL OR EXISTS(
		SELECT 1 FROM business_sessions s JOIN session_project_bindings sb
		ON (sb.tenant_id,sb.session_id)=(s.tenant_id,s.id)
		WHERE s.tenant_id=b.tenant_id AND s.principal_id=$2 AND s.id=b.session_id AND s.state='active'
			AND s.sandbox_id=b.id AND sb.project_id=b.project_id AND sb.ended_at IS NULL
	) FROM runtime_sandboxes b WHERE b.tenant_id=$1 AND b.id=$3`, actor.TenantID, actor.UserID, b.ID).Scan(&authorized)
	if err != nil {
		return visibleError(err)
	}
	if !authorized {
		return conflicts("BINDING_CONFLICT", "The session no longer owns the sandbox and project.")
	}
	return nil
}

func (s *Service) checkPowerStop(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, payload runtimeOperation) error {
	if b.State != "RUNNING" || b.Readiness.DesiredState != "RUNNING" || b.TerminationDispatched || b.ref().ID == "" {
		return conflicts("INVALID_STATE", "Only an active running sandbox can be stopped.")
	}
	if err := b.canExecute(); err != nil {
		return err
	}
	if err := verifyPowerSession(ctx, tx, actor, b); err != nil {
		return err
	}
	var busy bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM runtime_ptys WHERE tenant_id=$1 AND sandbox_id=$2 AND incarnation_id=$3
		AND closed_at IS NULL AND deadline_at>clock_timestamp()) OR EXISTS(SELECT 1 FROM runtime_debug_sessions WHERE tenant_id=$1 AND sandbox_id=$2
		AND incarnation_id=$3 AND state NOT IN ('failed','stopped') AND deadline_at>clock_timestamp())`,
		actor.TenantID, b.ID, b.Readiness.IncarnationID).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return conflicts("SANDBOX_BUSY", "Close active terminals and debug sessions before stopping.")
	}
	if b.WorkspaceID == nil {
		return nil
	}
	if payload.Checkpoint == nil {
		return conflicts("WORKSPACE_NOT_READY", "The stop operation lacks a checkpoint selection.")
	}
	return s.checkGuestCheckpoint(ctx, tx, actor, b, *payload.Checkpoint)
}

func checkColdStartState(b sandboxRecord) error {
	if (b.State != "STOPPED" && b.State != "KILLED") || b.Readiness.DesiredState != b.State {
		return conflicts("INVALID_STATE", "Cold start requires a confirmed stopped or killed sandbox.")
	}
	if b.ProviderKind == runtime.E2BKind && b.CreateDispatched && b.Readiness.TerminationAcceptedAt == nil {
		return conflicts("PROVIDER_TERMINATION_UNVERIFIED", "E2B has no confirmed termination receipt.")
	}
	if b.State == "STOPPED" && b.WorkspaceID != nil && b.Readiness.HardExpiry != nil && b.Readiness.HardExpiry.UncheckpointedChanges {
		return conflicts("NEEDS_SYNC", "Review the preserved recovery disk and reconcile the workspace before starting.")
	}
	return nil
}

func (s *Service) checkPowerStart(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord) (*RuntimeBinding, *environmentPlanRecord, error) {
	if b.idleDeletionDue(time.Now()) || time.Until(minDeadline(b.resumeDeadline(), b.absoluteDeadline())) < time.Second {
		return nil, nil, conflicts("EXPIRED", "The remaining running time is insufficient to start.")
	}
	config := s.configuredRuntime(actor.TenantID, b.RuntimeInstanceID, b.TemplateRevisionID)
	if config == nil || config.Provider.Fingerprint() != b.ProviderIdentity || config.BuildRef != b.BuildRef || config.BuildMarkerSHA256 != b.MarkerSHA256 {
		return nil, nil, conflicts("PLAN_STALE", "The original runtime or immutable build changed.")
	}
	if b.WorkspaceID != nil {
		if _, ok := config.Provider.(runtime.WorkspaceImporter); !ok || !runtime.GuestWorkspaceAvailable(config.Provider) {
			return nil, nil, Unsupported("The owning runtime cannot restore this workspace.")
		}
		if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, *b.WorkspaceID); err != nil {
			return nil, nil, err
		}
	}
	if err := verifyPowerSession(ctx, tx, actor, b); err != nil {
		return nil, nil, err
	}
	if b.PlanID == nil {
		if config.hostTemplate != "" {
			_, err := s.checkVMSandbox(ctx, tx, actor, b)
			return config, nil, err
		}
		image, err := readEnvironmentImage(ctx, tx, actor, "", b.TemplateRevisionID)
		if err != nil && !sessionNotFound(err) {
			return nil, nil, err
		}
		if err == nil && (image.Status != "enabled" || !runtimeImageMatches(config, image)) {
			return nil, nil, conflicts("IMAGE_DISABLED", "The original runtime image is no longer available.")
		}
		return config, nil, nil
	}
	plan, err := readEnvironmentPlan(ctx, tx, actor, *b.PlanID)
	if err != nil {
		return nil, nil, err
	}
	if plan.ProjectID != b.ProjectID || plan.RuntimeInstanceID != b.RuntimeInstanceID || plan.TemplateRevisionID != b.TemplateRevisionID ||
		plan.BuildRef != b.BuildRef || plan.Marker != b.MarkerSHA256 || !sameOptional(plan.WorkspaceID, b.WorkspaceID) || !sameOptional(plan.Generation, b.WorkspaceGeneration) {
		return nil, nil, conflicts("PLAN_STALE", "The pinned environment no longer matches the sandbox.")
	}
	if err = s.validateSandboxPlan(ctx, tx, actor, b, plan, false, true); err != nil {
		return nil, nil, err
	}
	return config, &plan, nil
}

// Every irreversible phase checks the live actor, worker lease and exact Guest
// incarnation. An expired worker cannot publish a checkpoint or allocate a VM.
func (s *Service) powerPhase(ctx context.Context, job *claim, work *runtimeWork, mutate func(pgx.Tx, Actor, sandboxRecord) error) error {
	var next sandboxRecord
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		if state != "running" {
			return errLeaseLost
		}
		actor, err := currentActor(ctx, tx, job.Command.Actor)
		if err != nil {
			return err
		}
		if err := authorizeSandboxWrite(ctx, tx, actor, work.Sandbox.ID, nil); err != nil {
			return err
		}
		b, err := readSandbox(ctx, tx, actor, work.Sandbox.ID, true)
		if err != nil {
			return err
		}
		if b.ActiveOperation != job.ID || b.Ownership != work.Sandbox.Ownership || b.Readiness.IncarnationID != work.Sandbox.Readiness.IncarnationID || b.ref() != work.Sandbox.ref() || b.State != work.Sandbox.State {
			return errLeaseLost
		}
		if err := mutate(tx, actor, b); err != nil {
			return err
		}
		next, err = readSandbox(ctx, tx, actor, b.ID, false)
		return err
	})
	if err == nil {
		work.Sandbox = next
	}
	return err
}

func (s *Service) dispatchPowerStop(ctx context.Context, job *claim, work *runtimeWork, provider runtime.Provider) error {
	var capture *checkpointCapture
	if work.Sandbox.WorkspaceID != nil {
		if work.Payload.Checkpoint == nil {
			return conflicts("WORKSPACE_NOT_READY", "The stop operation lacks a checkpoint selection.")
		}
		var err error
		capture, err = s.captureGuestCheckpoint(ctx, job, *work, provider)
		if err != nil {
			return err
		}
	}
	return s.powerPhase(ctx, job, work, func(tx pgx.Tx, actor Actor, b sandboxRecord) error {
		if err := s.checkPowerStop(ctx, tx, actor, b, work.Payload); err != nil {
			return err
		}
		if b.WorkspaceID != nil {
			if err := s.publishGuestCheckpoint(ctx, tx, job, *work, capture); err != nil {
				return err
			}
			current, err := readSandbox(ctx, tx, actor, b.ID, true)
			if err != nil {
				return err
			}
			b = current
		}
		if job.Kind == sandboxReboot {
			if _, _, err := s.checkPowerStart(ctx, tx, actor, b); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET state='STOPPING',desired_state='STOPPED',termination_dispatched=true,
			guest_agent_ready=false,guest_pty_ready=false,guest_debug_adapters='{}',build_verified=false,environment_tools_ready=false,
			version=version+1 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, b.ID)
		return err
	})
}

func unverifiedPowerStop() runtimeResult {
	return runtimeResult{State: "UNKNOWN", Desired: "STOPPED", Problem: &Error{Code: "PROVIDER_TERMINATION_UNVERIFIED",
		Message: "The original provider has not confirmed a controlled stop. No replacement has been created.", Status: 503, Retryable: true}}
}

// A provider receipt is a fact about a dispatched side effect, not a fresh
// permission to act. Record it even if the caller was revoked in flight.
func (s *Service) savePowerTerminationReceipt(ctx context.Context, job *claim, work *runtimeWork) error {
	b := work.Sandbox
	var accepted time.Time
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(ctx, tx, job); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `UPDATE runtime_sandboxes SET termination_accepted_at=coalesce(termination_accepted_at,clock_timestamp()),version=version+1
			WHERE tenant_id=$1 AND id=$2 AND active_operation_id=$3 AND incarnation_id=$4 AND ownership_generation=$5
			AND provider_identity=$6 AND provider_sandbox_id=$7 AND creation_key=$8 AND state='STOPPING'
			AND desired_state='STOPPED' AND termination_dispatched RETURNING termination_accepted_at`,
			job.Command.Actor.TenantID, b.ID, job.ID, b.Readiness.IncarnationID, b.Ownership, b.ProviderIdentity, b.ProviderID, b.CreationKey).Scan(&accepted)
		if err == pgx.ErrNoRows {
			return errLeaseLost
		}
		return err
	})
	if err == nil {
		work.Sandbox.Readiness.TerminationAcceptedAt = &accepted
	}
	return err
}

func (s *Service) observePowerStop(ctx context.Context, job *claim, work *runtimeWork, provider runtime.Provider, first bool) runtimeResult {
	b := work.Sandbox
	if !b.TerminationDispatched || b.Readiness.DesiredState != "STOPPED" || b.ref().ID == "" {
		return unverifiedPowerStop()
	}
	if b.ProviderKind == runtime.NativeKind {
		graceful, ok := provider.(runtime.GracefulStopper)
		if !ok || !graceful.AllowsGracefulStop() {
			return unverifiedPowerStop()
		}
		// The Host keeps an idempotent shutdown receipt tied to the creation key.
		stopErr := graceful.GracefulStop(ctx, b.ref())
		observed, err := provider.Get(ctx, b.ref())
		if err == nil && observed.ID == b.ref().ID && observed.State == "stopped" {
			return observeNativePowerReceipt(*work, observed)
		}
		if stopErr != nil && !runtime.IsUncertain(stopErr) && err == nil && observed.ID == b.ref().ID && observed.State == "running" {
			result := unverifiedPowerStop()
			result.Problem = runtimeProblem(stopErr)
			return result
		}
		return unverifiedPowerStop()
	}
	if b.Readiness.TerminationAcceptedAt == nil {
		if !first || provider.Kill(ctx, b.ref()) != nil {
			return unverifiedPowerStop()
		}
		// Keep the acceptance proof even when the following GET loses its reply.
		err := s.savePowerTerminationReceipt(ctx, job, work)
		if err != nil {
			return runtimeResult{Problem: runtimeProblem(err)}
		}
	}
	result := reconcileE2BTermination(ctx, provider, work.Sandbox, "STOPPED")
	if result.State == "KILLING" {
		result.State = "STOPPING"
	}
	return result
}

// The Host's final claim is immutable. A stopped VMM alone is not evidence
// of Guest sync or shutdown. Keep the writer fenced and preserve the checkpoint
// and recovery disk. Neither retry nor reconcile may promote a missing receipt.
func observeNativePowerReceipt(work runtimeWork, observed runtime.Instance) runtimeResult {
	ref := work.Sandbox.ref()
	if ref.ID == "" || ref.ID != ref.CreationKey || observed.ID != ref.ID || observed.State != "stopped" {
		return unverifiedPowerStop()
	}
	if observed.GracefulShutdown {
		return verifiedNativeStop(work, "STOPPED", observed)
	}
	result := unverifiedPowerStop()
	result.Observed = runtime.Instance{ID: ref.ID, State: "stopped"}
	result.Problem.Message = "The Native Host confirmed that the VMM exited without a graceful shutdown receipt. The original attachment remains fenced. Restore only a confirmed checkpoint to a new workspace."
	result.Problem.Retryable = false
	return result
}

func (s *Service) settleRebootStop(ctx context.Context, job *claim, work *runtimeWork, result runtimeResult) error {
	return s.powerPhase(ctx, job, work, func(tx pgx.Tx, actor Actor, b sandboxRecord) error {
		if _, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET state='STOPPED',desired_state='STOPPED',provider_state=NULLIF($3,''),
			provider_end_at=NULL,last_observed_at=clock_timestamp(),version=version+1 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, b.ID, result.Observed.State); err != nil {
			return err
		}
		if err := releaseSandboxWorkspace(ctx, tx, actor.TenantID, b); err != nil {
			return err
		}
		return record(ctx, tx, job.Command, job.ProjectID, &job.ID, "sandbox.observed", b.ID, "STOPPED")
	})
}

func (s *Service) dispatchPowerStart(ctx context.Context, job *claim, work *runtimeWork, key string) error {
	config := s.configuredRuntime(work.Actor.TenantID, work.Sandbox.RuntimeInstanceID, work.Sandbox.TemplateRevisionID)
	if config != nil {
		if _, ok := config.Provider.(runtime.NativeHostObserver); ok {
			// A single-slot Host can still have the old VM in its last heartbeat.
			if _, err := saveNativeHostObservation(ctx, s.pool, *config); err != nil {
				return err
			}
		}
	}
	return s.powerPhase(ctx, job, work, func(tx pgx.Tx, actor Actor, b sandboxRecord) error {
		if err := checkColdStartState(b); err != nil {
			return err
		}
		if job.Kind == sandboxAttach {
			request := work.Payload.Attachment
			if request == nil || config == nil || !supportsWorkspaceAttachment(config.Provider) {
				return Unsupported("The requested attachment is not available on the original runtime.")
			}
			if err := checkAttachmentTarget(b); err != nil {
				return err
			}
			selected, err := attachmentSource(ctx, tx, actor, b, request.WorkspaceID)
			if err != nil {
				return err
			}
			if selected != *request {
				return conflicts("PLAN_STALE", "The selected workspace checkpoint or writer changed before launch.")
			}
			if err := verifyStoppedInstance(ctx, config.Provider, b); err != nil {
				return err
			}
			if _, err := currentActor(ctx, tx, actor); err != nil {
				return err
			}
			selected.bind(&b)
		}
		b.renewColdDeadline(time.Now())
		config, plan, err := s.checkPowerStart(ctx, tx, actor, b)
		if err != nil {
			return err
		}
		if err := admitNativePlacementWithDisk(ctx, tx, *config, b.CPUCount, b.MemoryMB, b.DiskSizeMB, true); err != nil {
			return err
		}
		if b.Volume != nil || job.Kind == sandboxVolumeAttach {
			if job.Kind == sandboxVolumeAttach && work.Payload.Volume == nil {
				return volumeUncertain()
			}
			if err := reserveLocalVolume(ctx, tx, actor, b, config.Provider, job, key, work.Payload.Volume); err != nil {
				return err
			}
		}
		work.Environment = plan
		var w workspaceReservation
		if b.WorkspaceID != nil {
			w, err = s.reserveSandboxWorkspace(ctx, tx, actor, b.ProjectID, *b.WorkspaceID, b.WorkspaceGeneration, b.HardExpiresAt)
			if err != nil {
				return err
			}
			if b.WorkspaceCheckpoint == nil || w.CheckpointID != *b.WorkspaceCheckpoint {
				return conflicts("PLAN_STALE", "The pinned workspace checkpoint has changed.")
			}
		}
		_, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET state='STARTING',desired_state='RUNNING',creation_key=$3,
			incarnation_id=$4,ownership_generation=ownership_generation+1,create_dispatched=true,provider_sandbox_id=NULL,provider_state=NULL,
			guest_agent_ready=false,guest_pty_ready=false,guest_debug_adapters='{}',build_verified=false,environment_tools_ready=false,
			checkpoint_attempt_at=NULL,checkpoint_attempt_deadline=NULL,checkpoint_confirmed_at=NULL,termination_dispatched=false,termination_accepted_at=NULL,workspace_archive_sha256=NULL,workspace_lease_id=NULLIF($5,''),workspace_lease_epoch=$6,
			workspace_id=$7,workspace_checkpoint_id=$8,workspace_generation=$9,hard_expires_at=$10,
			native_snapshot_id=NULL,guest_agent_version=NULL,envd_version=NULL,last_observed_at=NULL,provider_end_at=NULL,
			provider_pause_mode=NULL,provider_paused_retention_seconds=NULL,provider_paused_expires_at=NULL,version=version+1
			WHERE tenant_id=$1 AND id=$2`, actor.TenantID, b.ID, key, NewID("inc"), w.LeaseID, w.Epoch, b.WorkspaceID, b.WorkspaceCheckpoint, b.WorkspaceGeneration, b.HardExpiresAt)
		return err
	})
}

func (s *Service) runPower(ctx context.Context, job *claim, work *runtimeWork, provider runtime.Provider) runtimeResult {
	if work.Cancelled {
		return runtimeResult{Cancelled: true}
	}
	key := strings.ReplaceAll(job.ID, "_", "-")
	if work.Sandbox.CreationKey != key && job.Kind != sandboxStart && job.Kind != sandboxAttach && job.Kind != sandboxVolumeAttach && work.Sandbox.State != "STOPPED" {
		first := work.Sandbox.State == "RUNNING"
		if first {
			if err := s.dispatchPowerStop(ctx, job, work, provider); err != nil {
				return runtimeResult{Problem: runtimeProblem(err)}
			}
		}
		result := s.observePowerStop(ctx, job, work, provider, first)
		if job.Kind == sandboxStop || result.Problem != nil || result.State != "STOPPED" {
			return result
		}
		if err := s.settleRebootStop(ctx, job, work, result); err != nil {
			return runtimeResult{Problem: runtimeProblem(err)}
		}
	}
	if job.Kind == sandboxStop {
		return runtimeResult{Problem: conflicts("INVALID_STATE", "This stop no longer owns the running sandbox.")}
	}
	if work.Sandbox.CreationKey != key {
		if err := s.dispatchPowerStart(ctx, job, work, key); err != nil {
			return runtimeResult{Problem: runtimeProblem(err)}
		}
		work.Dispatch = true
	} else if !work.Sandbox.CreateDispatched {
		return runtimeResult{Problem: conflicts("INVALID_STATE", "The provider explicitly declined this launch.")}
	}
	if err := s.checkPowerAuthorization(ctx, job, work); err != nil {
		if work.Dispatch {
			problem := runtimeProblem(err)
			problem.Retryable = false
			return runtimeResult{State: "FAILED", ResetCreation: true, Problem: problem}
		}
		return runtimeResult{Problem: runtimeProblem(err)}
	}
	result := createOnRuntime(ctx, provider, *work)
	if result.ResetCreation && result.Problem != nil {
		result.Problem.Retryable = false
	}
	if result.State == "RUNNING" && result.Problem == nil {
		if err := s.checkPowerAuthorization(ctx, job, work); err != nil {
			result.Problem = runtimeProblem(err)
			return result
		}
	}
	if work.Payload.PowerRetention != nil && result.State == "RUNNING" && result.Problem == nil {
		lifecycle, ok := provider.(runtime.E2BLifecycle)
		if !ok {
			result.Problem = Unsupported("The selected E2B runtime cannot preserve retention.")
			return result
		}
		ref := work.Sandbox.ref()
		ref.ID = result.Observed.ID
		observed, err := lifecycle.SetPausedRetention(ctx, ref, work.Payload.PowerRetention)
		if err != nil {
			result.Problem = runtimeProblem(err)
			return result
		}
		result.Observed = observed
		if err := s.checkPowerAuthorization(ctx, job, work); err != nil {
			result.Problem = runtimeProblem(err)
			return result
		}
	}
	s.materializeSandboxWorkspace(ctx, work.Actor, work.Sandbox, provider, &result)
	return result
}

// 新实例尚无 Guest 观察值。始终核对登记的 Host 及创建请求，
// 容量已在 dispatchPowerStart 中预留，不再向新 Guest 重复收取磁盘。
func (s *Service) checkPowerReservation(ctx context.Context, tx pgx.Tx, tenant, operation string, b sandboxRecord) error {
	config := s.configuredRuntime(tenant, b.RuntimeInstanceID, b.TemplateRevisionID)
	if config == nil || config.Provider.Kind() != b.ProviderKind || config.Provider.Fingerprint() != b.ProviderIdentity ||
		config.BuildRef != b.BuildRef || config.BuildMarkerSHA256 != b.MarkerSHA256 || b.CreationKey != strings.ReplaceAll(operation, "_", "-") {
		return conflicts("RUNTIME_OWNER_MISMATCH", "The checked runtime owner, build or start request changed.")
	}
	if _, managed := config.Provider.(runtime.NativeHostObserver); !managed || b.ProviderKind != runtime.NativeKind {
		return nil
	}
	host, err := readNativeHost(ctx, tx, tenant, b.RuntimeInstanceID, true)
	if sessionNotFound(err) {
		return nativePlacementUnavailable("NATIVE_HOST_UNKNOWN", "The owning Native Host has no current registration.")
	}
	if err != nil {
		return err
	}
	return host.checkAvailability(*config, false)
}

func (s *Service) checkPowerAuthorization(ctx context.Context, job *claim, work *runtimeWork) error {
	return s.powerPhase(ctx, job, work, func(tx pgx.Tx, actor Actor, b sandboxRecord) error {
		if err := s.checkPowerReservation(ctx, tx, actor.TenantID, job.ID, b); err != nil {
			return err
		}
		if err := verifyPowerSession(ctx, tx, actor, b); err != nil {
			return err
		}
		if b.WorkspaceID != nil {
			return b.verifyWorkspaceFence(ctx, tx, actor, false)
		}
		return nil
	})
}
