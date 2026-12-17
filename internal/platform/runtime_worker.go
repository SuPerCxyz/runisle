package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestarchive"
	"runisle/internal/runtime"
)

type runtimeWork struct {
	Capture             bool
	Output              [2]streamProgress
	Guest               *guestDelivery
	Actor               Actor
	Sandbox             sandboxRecord
	Payload             runtimeOperation
	Dispatch            bool
	Cancelled           bool
	ExecDispatched      bool
	EnvdSupervised      bool
	Environment         *environmentPlanRecord
	LifecycleDispatched bool
	SnapshotNetworked   bool
}

// A factory launch stages and verifies up to 8 GiB before the Guest starts.
// Keep the Host's two-minute copy window inside the existing lease, caller
// cancellation and sandbox access deadline.
func factoryLaunch(kind string, b sandboxRecord) bool {
	return b.ProviderKind == runtime.NativeKind && strings.HasPrefix(b.TemplateRevisionID, "vmimg_") && (kind == "sandbox.create" || kind == sandboxStart || kind == sandboxReboot)
}

type runtimeResult struct {
	State               string
	Desired             string
	Observed            runtime.Instance
	Readiness           runtime.Readiness
	Problem             *Error
	Cancelled           bool
	Execution           *runtime.Exit
	ExecState           string
	ResetCreation       bool
	TerminationAccepted bool
	TerminationObserved bool
	ImageProbe          *imageProbe
	ToolsReady          bool
	MeasuredTools       []measuredEnvironmentTool
	WorkspaceArchive    *guestarchive.Receipt
	CapturedCheckpoint  *checkpointCapture
	NativeSnapshot      *runtime.NativeSnapshot
	RestoreKey          string
	E2BResumed          bool
}

func environmentProbeRef(b sandboxRecord, job *claim, result runtimeResult) (runtime.Ref, bool) {
	ref := b.ref()
	if result.Observed.ID != "" {
		ref.ID = result.Observed.ID
	}
	// Native 恢复已产生新实例，但旧记录要等本轮探测完成后才更新。
	restore := job.Kind == nativeRestoreOperation || job.Kind == nativeExplicitRestoreOperation
	if restore || result.RestoreKey != "" {
		if !restore || b.ProviderKind != runtime.NativeKind || result.RestoreKey != nativeOperationKey("restore", job.ID) ||
			result.Observed.ID != result.RestoreKey || !result.Readiness.BuildVerified || !result.Readiness.GuestAgentReady {
			return runtime.Ref{}, false
		}
		ref.CreationKey = result.RestoreKey
	}
	return ref, true
}

func isRuntimeOperation(kind string) bool { return strings.HasPrefix(kind, "sandbox.") }

func runtimeTermination(kind string) bool { return kind == "sandbox.kill" || kind == "sandbox.destroy" }

func (s *Service) prepareRuntime(ctx context.Context, job *claim) (runtimeWork, error) {
	var work runtimeWork
	if err := json.Unmarshal(job.Payload, &work.Payload); err != nil || !ValidID(work.Payload.SandboxID) {
		return work, Invalid("The persisted runtime operation is invalid.")
	}
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		parentState := "running"
		if job.ParentTest != nil && job.Kind == "sandbox.create" {
			// TestRun cancellation and cleanup lock the parent before its children.
			if err := tx.QueryRow(ctx, `SELECT status FROM operations WHERE tenant_id=$1 AND id=$2 AND kind='test.run' FOR SHARE`,
				job.Command.Actor.TenantID, *job.ParentTest).Scan(&parentState); err != nil {
				return visibleError(err)
			}
		}
		state, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		if job.Kind == sandboxExpireOperation {
			return s.prepareSandboxExpiry(ctx, tx, job, &work)
		}
		actor := job.Command.Actor
		var authErr error
		testCleanup := job.ParentTest != nil && job.Kind == "sandbox.destroy"
		if testCleanup {
			// A TestRun can release its own Native resources after its caller loses access.
			actor.Role = "admin"
		} else {
			actor, authErr = currentActor(ctx, tx, job.Command.Actor)
			if authErr != nil {
				var denied *Error
				if job.ParentTest == nil && work.Payload.Fork == nil || job.Kind != "sandbox.create" || !errors.As(authErr, &denied) {
					return authErr
				}
				// A revoked caller's pending create still owns a lease that must be settled.
				actor = job.Command.Actor
				actor.Role = "admin"
			}
		}
		b, err := readSandbox(ctx, tx, actor, work.Payload.SandboxID, false)
		if err != nil {
			return err
		}
		if valueOrEmpty(b.ParentTestOperation) != valueOrEmpty(job.ParentTest) || testCleanup && b.ProviderKind != runtime.NativeKind {
			return conflicts("STALE_OPERATION", "The operation does not own this sandbox.")
		}
		if !testCleanup && authErr == nil {
			if err := authorizeProjectWrite(ctx, tx, actor, b.ProjectID); err != nil {
				if work.Payload.Fork == nil || job.Kind != "sandbox.create" {
					return err
				}
				authErr = err
			}
		}
		if authErr == nil && (runtimeTermination(job.Kind) || job.Kind == "sandbox.image_probe" || job.Kind == nativeExplicitRestoreOperation || job.ParentTest != nil) {
			if err := requireAdmin(tx, actor); err != nil {
				if job.ParentTest == nil || job.Kind != "sandbox.create" {
					return err
				}
				authErr = err
			}
		}
		b, err = readSandbox(ctx, tx, actor, b.ID, true)
		if err != nil {
			return err
		}
		if !b.IsOwner && (job.Kind == "sandbox.exec" || job.Kind == "sandbox.create" || job.Kind == sandboxAttach || job.Kind == sandboxVolumeAttach || nativeSnapshotOperation(job.Kind)) {
			return Forbidden()
		}
		if b.ActiveOperation != job.ID {
			return conflicts("STALE_OPERATION", "A newer operation owns this sandbox.")
		}
		work.Sandbox, work.Cancelled = b, state == "cancel_requested" || parentState != "running"
		work.Actor = actor
		if authErr != nil {
			return authErr
		}
		// Retired multi-Guest children had an explicit component key. Settle
		// dispatched calls without sending a create or exec again. Destruction
		// must remain possible even when the older provider still owns a VM.
		if job.ParentTest != nil && (job.Kind == "sandbox.create" || job.Kind == "sandbox.exec") {
			var component bool
			if err := tx.QueryRow(ctx, "SELECT COALESCE(test_component_key,'')<>'' FROM operations WHERE tenant_id=$1 AND id=$2 AND parent_test_operation_id=$3",
				actor.TenantID, job.ID, *job.ParentTest).Scan(&component); err != nil {
				return err
			}
			work.Cancelled = work.Cancelled || component
		}
		if job.ParentTest != nil && job.Kind == "sandbox.create" && !b.CreateDispatched && !work.Cancelled {
			if err := validateTestSandboxDispatch(ctx, tx, actor, job, b); err != nil {
				return err
			}
		}
		if err := s.ensureVMBinding(ctx, tx, actor.TenantID, b.TemplateRevisionID); err != nil {
			return err
		}
		provider, err := s.providerFor(actor, b)
		if err != nil {
			return err
		}
		if b.PlanID == nil && !work.Cancelled && strings.HasPrefix(b.TemplateRevisionID, "vmimg_") &&
			(job.Kind == "sandbox.resume" || job.Kind == nativeRestoreOperation || job.Kind == nativeExplicitRestoreOperation || job.Kind == "sandbox.connect") {
			if _, err := s.checkVMSandbox(ctx, tx, actor, b); err != nil {
				return err
			}
		}
		if b.PlanID != nil && !work.Cancelled && !runtimeTermination(job.Kind) {
			plan, err := readEnvironmentPlan(ctx, tx, actor, *b.PlanID)
			if err != nil {
				return err
			}
			work.Environment = &plan
			if job.Kind == "sandbox.exec" || job.Kind == "sandbox.create" && !b.CreateDispatched ||
				job.Kind == "sandbox.connect" || job.Kind == "sandbox.resume" || job.Kind == nativeRestoreOperation ||
				job.Kind == nativeExplicitRestoreOperation || job.Kind == e2bResumeOperation {
				if err := s.validateSandboxPlan(ctx, tx, actor, b, plan, job.Kind == "sandbox.create", job.Kind == "sandbox.create"); err != nil {
					return err
				}
			}
		}
		switch job.Kind {
		case sandboxStart, sandboxStop, sandboxReboot, sandboxAttach, sandboxVolumeAttach:
			if work.Cancelled || job.Kind == sandboxStart || job.Kind == sandboxAttach || job.Kind == sandboxVolumeAttach || b.CreationKey == strings.ReplaceAll(job.ID, "_", "-") || b.State != "RUNNING" {
				return nil
			}
			if !supportsStop(provider) || (b.ProviderKind == runtime.E2BKind && b.WorkspaceID == nil) {
				return Unsupported("The owning runtime no longer supports controlled stop.")
			}
			return s.checkPowerStop(ctx, tx, actor, b, work.Payload)
		case guestCheckpointOperation:
			if work.Cancelled {
				return nil
			}
			if work.Payload.Checkpoint == nil {
				return Invalid("The persisted Guest checkpoint operation lacks a selection.")
			}
			return s.checkGuestCheckpoint(ctx, tx, actor, b, *work.Payload.Checkpoint)
		case e2bHibernateOperation, e2bResumeOperation:
			return prepareE2BLifecycle(ctx, tx, actor, job, &work)
		case nativeHibernateOperation, nativeRestoreOperation, nativeExplicitRestoreOperation, nativeCaptureOperation:
			capability, ok := provider.(runtime.NativeSnapshotLifecycle)
			if !ok || !capability.AllowsFullSnapshot() {
				return Unsupported("Full snapshots are unavailable on the owning Native Host.")
			}
			if !work.Cancelled && (job.Kind == nativeRestoreOperation || job.Kind == nativeExplicitRestoreOperation) && b.State == "HIBERNATED" {
				if config := s.configuredRuntime(actor.TenantID, b.RuntimeInstanceID, b.TemplateRevisionID); config != nil {
					if err := admitNativePlacementWithDisk(ctx, tx, *config, b.CPUCount, b.MemoryMB, b.DiskSizeMB, true); err != nil {
						return err
					}
				}
			}
			return prepareNativeSnapshotOperation(ctx, tx, actor, job, &work)
		case "sandbox.create":
			if b.CreateDispatched || work.Cancelled {
				return nil
			}
			if work.Payload.Fork != nil {
				if err := s.checkForkDispatch(ctx, tx, actor, b, *work.Payload.Fork); err != nil {
					return err
				}
			}
			if config := s.configuredRuntime(actor.TenantID, b.RuntimeInstanceID, b.TemplateRevisionID); config != nil {
				if err := admitNativePlacementWithDisk(ctx, tx, *config, b.CPUCount, b.MemoryMB, b.DiskSizeMB, false); err != nil {
					return err
				}
			}
			if time.Until(b.accessDeadline()) < time.Second {
				return conflicts("EXPIRED", "The sandbox expired before creation.")
			}
			if b.WorkspaceID != nil {
				if err := b.verifyWorkspaceFence(ctx, tx, actor, false); err != nil {
					return err
				}
			}
			if b.PlanID == nil {
				image, err := readEnvironmentImage(ctx, tx, actor, "", b.TemplateRevisionID)
				if err != nil && !sessionNotFound(err) {
					return err
				}
				if strings.HasPrefix(b.TemplateRevisionID, "vmimg_") && (err != nil || image.RevisionData.VerificationState != "verified" || !runtimeImageMatches(s.configuredRuntime(actor.TenantID, b.RuntimeInstanceID, b.TemplateRevisionID), image)) {
					return conflicts("IMAGE_UNVERIFIED", "The selected image cannot be placed.")
				}
				if err == nil && image.Status != "enabled" {
					return conflicts("IMAGE_DISABLED", "The runtime image is disabled for new sandboxes.")
				}
			}
			work.Dispatch = true
			_, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET create_dispatched=true,state='CREATING',version=version+1
				WHERE tenant_id=$1 AND id=$2`, actor.TenantID, b.ID)
		case "sandbox.connect":
			if work.Cancelled {
				return nil
			}
			tag, err := tx.Exec(ctx, `UPDATE operations SET provider_dispatched=true WHERE tenant_id=$1 AND id=$2 AND NOT provider_dispatched`,
				actor.TenantID, job.ID)
			work.Dispatch = err == nil && tag.RowsAffected() == 1
			return err
		case "sandbox.kill", "sandbox.destroy":
			if work.Cancelled && !b.TerminationDispatched {
				return nil
			}
			target := "KILLED"
			if job.Kind == "sandbox.destroy" {
				target = "DELETED"
			}
			_, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET termination_dispatched=true,desired_state=$3,guest_agent_ready=false,
				version=version+1 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, b.ID, target)
		case "sandbox.exec":
			if work.Payload.Command == nil || !ValidID(work.Payload.ExecutionID) {
				return Invalid("The persisted Guest command is invalid.")
			}
			if err := tx.QueryRow(ctx, `SELECT dispatched,envd_supervised FROM runtime_executions WHERE tenant_id=$1 AND id=$2 AND sandbox_id=$3
				AND incarnation_id=$4 AND operation_id=$5 FOR UPDATE`, actor.TenantID, work.Payload.ExecutionID, b.ID, b.Readiness.IncarnationID, job.ID).
				Scan(&work.ExecDispatched, &work.EnvdSupervised); err != nil {
				return visibleError(err)
			}
			work.Output[0].stream, work.Output[1].stream = "stdout", "stderr"
			out, stderr := &work.Output[0], &work.Output[1]
			err = tx.QueryRow(ctx, `SELECT out_size,err_size,out_cut,err_cut,out_end,err_end FROM runtime_execution_outputs WHERE tenant_id=$1 AND execution_id=$2 AND NOT purged`, actor.TenantID, work.Payload.ExecutionID).Scan(&out.offset, &stderr.offset, &out.cut, &stderr.cut, &out.end, &stderr.end)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			work.Capture = err == nil
			if work.ExecDispatched || work.Cancelled {
				return nil
			}
			if command := work.Payload.Command; job.ParentTest != nil && command.Executable == "/usr/bin/node" && len(command.Args) > 0 && command.Args[0] == "/opt/runisle-browser/run.cjs" {
				image, err := readEnvironmentImage(ctx, tx, actor, "", b.TemplateRevisionID)
				if err != nil {
					return err
				}
				if image.Details["native_browser_origin"] != nativeOriginGuard {
					return conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", missingOriginGuard)
				}
			}
			if b.WorkspaceID != nil {
				if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, *b.WorkspaceID); err != nil {
					return err
				}
			}
			if err := b.canExecute(); err != nil {
				return err
			}
			if b.WorkspaceID != nil {
				if err := b.verifyWorkspaceFence(ctx, tx, actor, false); err != nil {
					return err
				}
			}
			if work.Payload.Command != nil {
				if err := applyPersonalEnvironment(ctx, tx, actor, b, work.Payload.Command); err != nil {
					return err
				}
			}
			work.Dispatch = true
			_, envd := provider.(*runtime.E2B)
			work.EnvdSupervised = envd && b.Readiness.PTYSupported
			_, err = tx.Exec(ctx, `UPDATE runtime_executions SET dispatched=true,state='running',envd_supervised=$3 WHERE tenant_id=$1 AND id=$2`,
				actor.TenantID, work.Payload.ExecutionID, work.EnvdSupervised)
		}
		return err
	})
	return work, err
}

func (s *Service) processRuntimeOperation(ctx context.Context, job *claim) error {
	work, err := s.prepareRuntime(ctx, job)
	if err != nil {
		var problem *Error
		if !errors.As(err, &problem) {
			return err
		}
		return s.completeRuntime(ctx, job, work, runtimeResult{Problem: problem})
	}
	if work.Cancelled && job.Kind == "sandbox.create" && !work.Sandbox.CreateDispatched {
		return s.completeRuntime(ctx, job, work, runtimeResult{State: "FAILED", Desired: "KILLED", Cancelled: true})
	}
	provider, err := s.providerFor(job.Command.Actor, work.Sandbox)
	if err != nil {
		result := runtimeResult{Problem: runtimeProblem(err)}
		if job.Kind == sandboxExpireOperation {
			result.State = "UNKNOWN"
		}
		return s.completeRuntime(ctx, job, work, result)
	}
	if job.Kind == sandboxStart {
		work.Sandbox.renewColdDeadline(time.Now())
	}
	var cancellation atomic.Bool
	runContext, leaseContext, stop := s.watchRuntimeLease(ctx, job, &cancellation)
	defer stop()
	if job.Kind != sandboxExpireOperation && job.Kind != "sandbox.reconcile" && !runtimeTermination(job.Kind) {
		var stopAtDeadline context.CancelFunc
		runContext, stopAtDeadline = context.WithDeadline(runContext, work.Sandbox.accessDeadline())
		defer stopAtDeadline()
	}
	var probeConfig *RuntimeBinding
	if job.Kind == "sandbox.image_probe" {
		probeConfig = s.configuredRuntime(job.Command.Actor.TenantID, work.Sandbox.RuntimeInstanceID, work.Sandbox.TemplateRevisionID)
		if probeConfig == nil || probeConfig.BuildRef != work.Sandbox.BuildRef || probeConfig.BuildMarkerSHA256 != work.Sandbox.MarkerSHA256 ||
			probeConfig.Provider.Fingerprint() != work.Sandbox.ProviderIdentity {
			return s.completeRuntime(ctx, job, work, runtimeResult{Problem: Unsupported("The fixed runtime image is unavailable for probing.")})
		}
	}
	if job.Kind != "sandbox.exec" {
		var cancel context.CancelFunc
		timeout := 25 * time.Second
		if job.Kind == "sandbox.create" && work.Sandbox.WorkspaceID != nil {
			timeout = time.Minute
		}
		if job.Kind == guestCheckpointOperation || powerOperation(job.Kind) {
			timeout = 2 * time.Minute
		}
		if probeConfig != nil && probeConfig.NativePlaywrightPolicy != "" {
			timeout = 2 * time.Minute
		}
		if factoryLaunch(job.Kind, work.Sandbox) || work.Payload.Fork != nil || nativeSnapshotOperation(job.Kind) || e2bLifecycleOperation(job.Kind) ||
			(job.Kind == sandboxExpireOperation && work.Payload.Expiry.idleTransition()) {
			timeout = 2*time.Minute + 5*time.Second
		}
		runContext, cancel = context.WithTimeout(runContext, timeout)
		defer cancel()
	}
	b := work.Sandbox
	if b.ProviderKind == runtime.NativeKind && (job.Kind == "sandbox.create" || job.Kind == sandboxStart || job.Kind == sandboxReboot || job.Kind == "sandbox.reconcile" && b.State == "UNKNOWN" && b.Readiness.DesiredState == "RUNNING") {
		work.Guest, err = s.deliveryConfig(runContext, job.Command.Actor.TenantID, b, true)
		if err != nil {
			return s.completeRuntime(ctx, job, work, runtimeResult{Problem: runtimeProblem(err)})
		}
	}
	var result runtimeResult
	switch job.Kind {
	case sandboxStart, sandboxStop, sandboxReboot, sandboxAttach, sandboxVolumeAttach:
		result = s.runPower(runContext, job, &work, provider)
		b = work.Sandbox
	case sandboxExpireOperation:
		result = s.expireSandbox(runContext, job, provider, work)
	case guestCheckpointOperation:
		if !work.Cancelled {
			checkpoint, err := s.captureGuestCheckpoint(runContext, job, work, provider)
			result.CapturedCheckpoint, result.Problem = checkpoint, runtimeProblem(err)
		}
	case e2bHibernateOperation, e2bResumeOperation:
		result = e2bLifecycleResult(runContext, provider, job, work)
	case e2bPolicyOperation:
		result = e2bPolicyResult(runContext, provider, work)
	case nativeHibernateOperation, nativeRestoreOperation, nativeExplicitRestoreOperation, nativeCaptureOperation:
		result = nativeSnapshotResult(runContext, provider, job, work)
	case "sandbox.create":
		result = createOnRuntime(runContext, provider, work)
		s.materializeSandboxWorkspace(runContext, job.Command.Actor, b, provider, &result)
	case "sandbox.image_probe":
		result = runtimeResult{Cancelled: work.Cancelled}
		if !work.Cancelled {
			result = observeRuntime(runContext, provider, b, b.ref())
			probe := imageProbe{ID: NewID("probe"), Outcome: "failed", ObservedAt: time.Now().UTC(),
				Tools: []measuredEnvironmentTool{}, Details: map[string]string{}}
			if result.Problem == nil && result.Readiness.GuestAgentReady && result.Readiness.BuildVerified {
				if provider.Kind() == runtime.NativeKind && "sha256:"+result.Readiness.GuestAgentSHA256 != probeConfig.CatalogArtifact.GuestAgentDigest {
					result.Problem = conflicts("GUEST_BUILD_MISMATCH", "The running Native Guest Agent digest differs from the configured artifact.")
				} else {
					probe = probeRuntimeImage(runContext, provider, b.ref(), b.MarkerSHA256)
					observeNativeImageBrowsers(runContext, *probeConfig, b, &probe)
					if result.Readiness.GuestAgentSHA256 != "" {
						probe.Details["guest_agent_sha256"] = result.Readiness.GuestAgentSHA256
					}
				}
			}
			if probe.Outcome != "verified" && result.Problem == nil {
				result.Problem = conflicts("IMAGE_UNVERIFIED", "The Guest platform and fixed build could not be fully observed.")
			}
			result.ImageProbe = &probe
		}
	case "sandbox.reconcile":
		switch {
		case work.Cancelled:
			result.Cancelled = true
		case provider.Kind() == runtime.NativeKind && b.TerminationDispatched && b.Readiness.DesiredState == "STOPPED":
			observed, err := provider.Get(runContext, b.ref())
			if err == nil {
				result = observeNativePowerReceipt(work, observed)
			} else {
				result = unverifiedPowerStop()
			}
		case provider.Kind() == runtime.NativeKind && b.TerminationDispatched:
			result = observeRuntime(runContext, provider, b, b.ref())
			if result.State != "KILLED" && result.State != "DELETED" && result.Problem == nil {
				result.State = "CLEANUP_FAILED"
				result.Problem = &Error{Code: "PROVIDER_TERMINATION_UNVERIFIED", Message: "Native cleanup has not settled.", Status: 503}
			}
		case b.Readiness.TerminationAcceptedAt != nil:
			result = reconcileE2BTermination(runContext, provider, b, b.Readiness.DesiredState)
		case b.TerminationDispatched || b.Readiness.DesiredState == "KILLED" || b.Readiness.DesiredState == "DELETED":
			result = runtimeResult{State: "CLEANUP_FAILED", Problem: &Error{Code: "PROVIDER_TERMINATION_UNVERIFIED",
				Message: "The provider termination has no settled receipt.", Status: 503}}
		default:
			result = observeRuntime(runContext, provider, b, b.ref())
		}
	case "sandbox.connect":
		result = runtimeResult{Cancelled: work.Cancelled}
		if !work.Cancelled {
			if work.Dispatch {
				_, err = provider.Connect(runContext, b.ref(), time.Until(b.providerDeadline()))
			}
			if err != nil && !runtime.IsUncertain(err) {
				result.Problem = runtimeProblem(err)
			} else {
				result = observeRuntime(runContext, provider, b, b.ref())
				if (!work.Dispatch || err != nil) && (result.Problem == nil || !result.Problem.Retryable) {
					result.Problem = &Error{Code: "PROVIDER_CONNECT_UNVERIFIED", Message: "Sandbox state was observed without a connection receipt.", Status: 503}
				}
			}
		}
	case "sandbox.kill", "sandbox.destroy":
		result = killOnRuntime(runContext, provider, work, job.Kind == "sandbox.destroy", false)
	case "sandbox.pause", "sandbox.resume":
		lifecycle, ok := provider.(runtime.ResidentLifecycle)
		switch {
		case work.Cancelled:
			result.Cancelled = true
		case !ok || !lifecycle.AllowsResidentPause():
			result.Problem = Unsupported("Resident pause and resume are unavailable for this runtime instance.")
		default:
			pause := job.Kind == "sandbox.pause"
			err := lifecycle.SetResidentPause(runContext, b.ref(), pause)
			result = observeRuntime(runContext, provider, b, b.ref())
			target := "RUNNING"
			if pause {
				target = "PAUSED"
			}
			if result.State != target || result.Problem != nil {
				if err != nil {
					result.Problem = runtimeProblem(err)
				} else if result.Problem == nil {
					result.Problem = &Error{Code: "NATIVE_TRANSITION_UNVERIFIED", Message: "The Native state transition was not confirmed.", Status: 503}
				}
			} else {
				result.Desired = target
			}
		}
	case "sandbox.exec":
		if work.Capture {
			result = s.runCaptured(leaseContext, runContext, job, provider, work, &cancellation)
		} else {
			result = executeOnRuntime(leaseContext, runContext, provider, work, &cancellation)
		}
	default:
		result.Problem = Unsupported("The runtime operation is unavailable.")
	}
	if work.Guest != nil && result.State == "RUNNING" && result.Problem == nil {
		ref := b.ref()
		boot := true
		if result.RestoreKey != "" {
			ref = runtime.Ref{ID: result.RestoreKey, CreationKey: result.RestoreKey}
			work.Sandbox.CreationKey = result.RestoreKey
			boot = false
		} else {
			ref.ID = result.Observed.ID
		}
		if err := s.deliverGuest(runContext, provider, ref, *work.Guest, boot); err != nil {
			cleanup, done := context.WithTimeout(leaseContext, 10*time.Second)
			work.Sandbox.ProviderID = &ref.ID
			result = killOnRuntime(cleanup, provider, work, false, false)
			done()
			if result.Problem == nil {
				result.Problem = runtimeProblem(err)
				result.Problem.Retryable = false
			}
		}
	}
	if work.Environment != nil && result.Readiness.BuildVerified && result.Problem == nil && result.State == "RUNNING" {
		resources := work.Environment.Constraints.Resources
		observed := environmentCompute{CPUCount: result.Observed.CPUCount, MemoryMB: result.Observed.MemoryMB}
		if provider.Kind() == runtime.NativeKind && "sha256:"+result.Readiness.GuestAgentSHA256 != work.Environment.Artifact.GuestAgentDigest {
			result.Problem = conflicts("GUEST_BUILD_MISMATCH", "The running Native Guest Agent digest differs from the fixed plan.")
		} else if !observed.satisfies(resources["vcpu"], resources["memory_mb"]) {
			result.Problem = conflicts("GUEST_RESOURCE_MISMATCH", "The Guest resource observation differs from the fixed plan.")
		} else {
			ref, valid := environmentProbeRef(b, job, result)
			if !valid {
				result = interruptedLifecycle("RESUMING", "RUNNING")
			} else if work.Environment.Constraints.TargetSession != "" {
				network, ok := provider.(runtime.GuestNetwork)
				if !ok || network.VerifyIsolation(runContext, ref) != nil {
					result.Problem = conflicts("NETWORK_UNVERIFIED", "The private workspace network isolation check failed.")
				}
			}
			if result.Problem == nil {
				result.MeasuredTools, result.Problem = observePlannedTools(runContext, provider, ref, *work.Environment)
			}
		}
		result.ToolsReady = result.Problem == nil
	}
	if errors.Is(context.Cause(leaseContext), errLeaseLost) {
		return errLeaseLost
	}
	return s.completeRuntime(ctx, job, work, result)
}

func (s *Service) watchRuntimeLease(ctx context.Context, job *claim, cancellation *atomic.Bool) (context.Context, context.Context, func()) {
	leaseContext, stopLease := context.WithCancelCause(ctx)
	runContext, cancel := context.WithCancel(leaseContext)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		expires := job.LeaseUntil
		deadline := time.NewTimer(time.Until(expires))
		defer deadline.Stop()
		logger := s.log.With("operation_id", job.ID, "kind", job.Kind, "epoch", job.Epoch)
		loseLease := func(reason string, err error) {
			logger.Warn("operation lease lost", "reason", reason, "error_type", fmt.Sprintf("%T", err))
			stopLease(errLeaseLost)
		}
		for {
			select {
			case <-leaseContext.Done():
				return
			case <-deadline.C:
				loseLease("renewal_deadline_elapsed", nil)
				return
			case <-ticker.C:
			}
			start := time.Now()
			if !expires.After(start) {
				loseLease("renewal_deadline_elapsed", nil)
				return
			}
			queryDeadline := start.Add(3 * time.Second)
			if expires.Before(queryDeadline) {
				queryDeadline = expires
			}
			updateCtx, stop := context.WithDeadline(leaseContext, queryDeadline)
			var state string
			err := s.pool.QueryRow(updateCtx, `WITH lease AS MATERIALIZED (
				SELECT tenant_id,id,lease_until FROM operations WHERE tenant_id=$1 AND id=$2 AND lease_holder=$3 AND epoch=$4
				AND status IN ('running','cancel_requested') FOR UPDATE)
				UPDATE operations o SET lease_until=clock_timestamp()+($5::bigint*interval '1 millisecond')
				FROM lease WHERE (o.tenant_id,o.id)=(lease.tenant_id,lease.id) AND lease.lease_until>clock_timestamp() RETURNING o.status`,
				job.Command.Actor.TenantID, job.ID, job.Worker, job.Epoch, operationLease.Milliseconds()).Scan(&state)
			stop()
			if leaseContext.Err() != nil {
				return
			}
			if errors.Is(err, pgx.ErrNoRows) {
				loseLease("operation_no_longer_held", err)
				return
			}
			if !expires.After(time.Now()) {
				loseLease("renewal_deadline_elapsed", err)
				return
			}
			if err != nil {
				logger.Warn("operation lease renewal deferred", "error_type", fmt.Sprintf("%T", err))
				continue
			}
			expires = start.Add(operationLease)
			deadline.Reset(time.Until(expires))
			if state == "cancel_requested" && (job.Kind == "sandbox.exec" || job.Kind == "test.run" || job.Kind == guestCheckpointOperation || job.Kind == workspaceCommitOperation || job.Kind == imageBuildOperation) {
				cancellation.Store(true)
				cancel()
			}
		}
	}()
	return runContext, leaseContext, func() { stopLease(nil); cancel(); <-done }
}

func runtimeProblem(err error) *Error {
	if err == nil {
		return nil
	}
	var platformErr *Error
	if errors.As(err, &platformErr) {
		return platformErr
	}
	var failure *runtime.Error
	if errors.As(err, &failure) {
		return &Error{Code: failure.Code, Message: failure.Message, Status: failure.Status, Retryable: failure.Uncertain || failure.NotDispatched}
	}
	return &Error{Code: "PROVIDER_UNAVAILABLE", Message: "The runtime result could not be confirmed.", Status: http.StatusBadGateway, Retryable: true}
}

func createOnRuntime(ctx context.Context, provider runtime.Provider, work runtimeWork) runtimeResult {
	b := work.Sandbox
	ref := b.ref()
	if work.Dispatch {
		cpus, memory := b.CPUCount, b.MemoryMB
		if b.ProviderKind == runtime.E2BKind && work.Payload.E2BBuildDefaults {
			cpus, memory = 0, 0
		}
		request := runtime.CreateRequest{Volume: b.Volume, BuildRef: b.BuildRef, CreationKey: b.CreationKey,
			Timeout: time.Until(b.HardExpiresAt), HardDeadline: b.HardExpiresAt, CPUCount: cpus, MemoryMB: memory}
		if b.ProviderKind == runtime.NativeKind {
			request.DiskSizeMB = b.DiskSizeMB
		}
		if c := work.Guest; c != nil {
			request.Config = &runtime.GuestConfig{TenantID: c.TenantID, ProjectID: c.ProjectID, SandboxID: c.SandboxID, Generation: c.Generation, NetworkEnabled: c.NetworkEnabled}
		}
		if b.ProviderKind == runtime.E2BKind {
			request.Timeout = min(request.Timeout, time.Until(minDeadline(b.resumeDeadline(), b.absoluteDeadline())))
		}
		if b.ProviderKind == runtime.NativeKind && b.WorkspaceID != nil && b.WorkspaceGeneration != nil && b.WorkspaceLeaseEpoch != nil {
			request.NativeWorkspace = &runtime.NativeWorkspaceOwner{TenantID: work.Actor.TenantID, ProjectID: b.ProjectID, SandboxID: b.ID,
				Binding: guestarchive.Binding{WorkspaceID: *b.WorkspaceID, IncarnationID: b.Readiness.IncarnationID,
					Generation: int64(*b.WorkspaceGeneration), LeaseEpoch: *b.WorkspaceLeaseEpoch}}
		}
		created, err := dispatchCreate(ctx, provider, work, request)
		if err == nil {
			ref.ID = created.ID
		} else if runtime.WasNotDispatched(err) {
			return runtimeResult{State: "FAILED", ResetCreation: true, Problem: runtimeProblem(err)}
		} else if !runtime.IsUncertain(err) {
			return runtimeResult{State: "FAILED", Problem: runtimeProblem(err)}
		}
	}
	if ref.ID == "" {
		found, err := provider.FindCreation(ctx, b.CreationKey)
		if err != nil {
			return runtimeResult{State: "UNKNOWN", Problem: &Error{Code: "PROVIDER_OUTCOME_UNKNOWN",
				Message: "Creation was dispatched and no owned resource can yet be confirmed.", Status: 503, Retryable: true}}
		}
		ref.ID = found.ID
	}
	if work.Payload.Fork != nil && (ref.ID != b.CreationKey || ref.ID == work.Payload.Fork.Source.Ref.ID) {
		return runtimeResult{State: "UNKNOWN", Desired: "KILLED", Problem: conflicts("RUNTIME_OWNER_MISMATCH", "The clone identity is unverified.")}
	}
	if work.Cancelled {
		b.ProviderID = &ref.ID
		work.Sandbox = b
		result := killOnRuntime(ctx, provider, work, false, true)
		result.Cancelled = result.Problem == nil
		return result
	}
	observed := observeRuntime(ctx, provider, b, ref)
	if provider.Kind() == runtime.NativeKind && observed.State != "RUNNING" && observed.Problem == nil {
		observed.Problem = &Error{Code: "NATIVE_GUEST_EXITED", Message: "The Native instance stopped before Guest readiness.", Status: 503}
	}
	return observed
}

func observeRuntime(ctx context.Context, provider runtime.Provider, b sandboxRecord, ref runtime.Ref) runtimeResult {
	if ref.ID == "" {
		found, err := provider.FindCreation(ctx, b.CreationKey)
		if err != nil {
			return runtimeResult{State: "UNKNOWN", Problem: &Error{Code: "PROVIDER_OUTCOME_UNKNOWN",
				Message: "The owning provider resource could not be confirmed.", Status: 503, Retryable: true}}
		}
		ref.ID = found.ID
	}
	result := runtimeResult{State: "UNKNOWN", Observed: runtime.Instance{ID: ref.ID}}
	observed, err := provider.Get(ctx, ref)
	if err != nil {
		result.Problem = runtimeProblem(err)
		return result
	}
	result.Observed = observed
	switch observed.State {
	case "paused":
		result.State = "HIBERNATED"
		if provider.Kind() == runtime.NativeKind {
			result.State = "PAUSED"
		} else if observed.PauseMode == "" {
			result.State = "HIBERNATING"
			result.Problem = &Error{Code: "PROVIDER_TRANSITION_UNVERIFIED", Message: "E2B has not confirmed a saved paused sandbox.", Status: 503, Retryable: true}
		}
	case "stopped":
		if provider.Kind() != runtime.NativeKind {
			result.Problem = &Error{Code: "PROVIDER_STATE_UNKNOWN", Message: "The runtime state is unverified.", Status: 503}
			break
		}
		result.State = "STOPPED"
		if b.Readiness.DesiredState == "KILLED" || b.Readiness.DesiredState == "DELETED" {
			result.State = b.Readiness.DesiredState
		}
	case "running":
		result.State = "RUNNING"
		if !time.Now().Before(b.accessDeadline()) {
			result.Problem = conflicts("EXPIRED", "The sandbox deadline has elapsed.")
			return result
		}
		if lifecycle, ok := provider.(runtime.E2BLifecycle); ok {
			if observed.EndAt.IsZero() {
				result.Problem = &Error{Code: "PROVIDER_TRANSITION_UNVERIFIED", Message: "E2B did not report a running deadline.", Status: 503, Retryable: true}
				return result
			}
			if deadline := b.providerDeadline(); observed.EndAt.After(deadline) {
				bounded, err := lifecycle.ShortenDeadline(ctx, ref, deadline)
				if err != nil {
					result.Problem = runtimeProblem(err)
					return result
				}
				result.Observed = bounded
			}
		}
		probeCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		result.Readiness, err = provider.Probe(probeCtx, ref, b.MarkerSHA256)
		if err == nil && b.Volume != nil && (result.Readiness.Volume == nil || *result.Readiness.Volume != *b.Volume || !result.Readiness.BuildVerified || !result.Readiness.GuestAgentReady) {
			result.State = "UNKNOWN"
			result.Readiness = runtime.Readiness{}
			err = volumeUncertain()
		}
		result.Problem = runtimeProblem(err)
	default:
		result.Problem = &Error{Code: "PROVIDER_STATE_UNKNOWN", Message: "The runtime state is unverified.", Status: 503, Retryable: true}
	}
	return result
}

func killOnRuntime(ctx context.Context, provider runtime.Provider, work runtimeWork, destroy, cleanupCancelledCreate bool) runtimeResult {
	b := work.Sandbox
	if work.Cancelled && !cleanupCancelledCreate && !b.TerminationDispatched {
		return runtimeResult{Cancelled: true}
	}
	target := "KILLED"
	if destroy {
		target = "DELETED"
	}
	if b.Readiness.TerminationAcceptedAt != nil {
		return reconcileE2BTermination(ctx, provider, b, target)
	}
	ref := b.ref()
	if ref.ID == "" {
		if !b.CreateDispatched {
			return runtimeResult{State: target, Desired: target}
		}
		found, err := provider.FindCreation(ctx, b.CreationKey)
		if err != nil {
			return runtimeResult{State: "UNKNOWN", Desired: target, Problem: &Error{Code: "PROVIDER_OUTCOME_UNKNOWN",
				Message: "There is no confirmed resource ID to terminate.", Status: 503, Retryable: true}}
		}
		ref.ID = found.ID
	}
	failed := runtimeResult{State: "CLEANUP_FAILED", Desired: target, Observed: runtime.Instance{ID: ref.ID}}
	err := provider.Kill(ctx, ref)
	if err == nil {
		if provider.Kind() == runtime.NativeKind {
			confirmed, err := provider.Get(ctx, ref)
			if err != nil || confirmed.State != "stopped" {
				failed.Problem = &Error{Code: "PROVIDER_TERMINATION_UNVERIFIED", Message: "The Native Host did not confirm process and resource cleanup.",
					Status: 503, Retryable: true}
				return failed
			}
			return runtimeResult{State: target, Desired: target, Observed: confirmed}
		}
		// Persist the accepted response before any follow-up read. Reconciliation
		// can then settle an interrupted or delayed observation without another DELETE.
		return runtimeResult{State: "KILLING", Desired: target, Observed: runtime.Instance{ID: ref.ID}, TerminationAccepted: true}
	}
	if runtime.IsMissing(err) || runtime.IsUncertain(err) {
		failed.Problem = &Error{Code: "PROVIDER_TERMINATION_UNKNOWN", Message: "The provider has no confirmed termination receipt.", Status: 503, Retryable: true}
	} else {
		failed.Problem = runtimeProblem(err)
		if failed.Problem.Code == "PROVIDER_CONFLICT" {
			failed.Problem.Retryable = true
		}
	}
	return failed
}

func reconcileE2BTermination(ctx context.Context, provider runtime.Provider, b sandboxRecord, target string) runtimeResult {
	failure := &Error{Code: "PROVIDER_TERMINATION_UNVERIFIED", Message: "E2B could not confirm removal of the owned sandbox.",
		Status: http.StatusServiceUnavailable, Retryable: true}
	result := runtimeResult{State: "UNKNOWN", Desired: target, Problem: failure}
	ref := b.ref()
	if provider.Kind() != runtime.E2BKind || ref.ID == "" || ref.CreationKey == "" ||
		b.Readiness.TerminationAcceptedAt == nil || target != "KILLED" && target != "DELETED" && target != "STOPPED" {
		result.State, failure.Retryable = "CLEANUP_FAILED", false
		return result
	}
	observed, err := provider.Get(ctx, ref)
	if err == nil {
		result.State, result.Observed = "KILLING", observed
		failure.Message = "E2B still reports the sandbox after accepting termination."
		return result
	}
	if !runtime.IsMissing(err) {
		result.Problem = runtimeProblem(err)
		return result
	}
	// The sandbox API can return 404 across teams. Confirm the persisted owner's
	// current credentials still see the pinned team before treating it as absent.
	if err := provider.VerifyScope(ctx); err != nil {
		result.Problem = runtimeProblem(err)
		return result
	}
	return runtimeResult{State: target, Desired: target, TerminationObserved: true}
}

func executeOnRuntime(ctx, runContext context.Context, provider runtime.Provider, work runtimeWork, cancellation *atomic.Bool) runtimeResult {
	b, payload := work.Sandbox, work.Payload
	if work.Cancelled && !work.ExecDispatched {
		return runtimeResult{Cancelled: true, ExecState: "cancelled"}
	}
	ref, tag := b.ref(), payload.ExecutionID
	supervisor, _ := provider.(*runtime.E2B)
	if work.EnvdSupervised && supervisor == nil {
		return runtimeResult{Problem: Unsupported("The original supervised Guest is unavailable."), ExecState: "failed"}
	}
	cancelExecution := func() runtimeResult {
		if !work.EnvdSupervised {
			return cancelGuestExecution(ctx, provider, ref, tag)
		}
		check, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		exit, err := supervisor.ReconnectSupervised(check, ref, tag, true)
		if err != nil {
			return runtimeResult{ExecState: "failed", Problem: &Error{Code: "EXECUTION_CANCELLATION_UNVERIFIED", Message: "The Guest did not confirm cancellation and cleanup.", Status: 503}}
		}
		return supervisedResult(exit, true)
	}
	if work.Cancelled {
		return cancelExecution()
	}
	var result runtime.Exit
	var err error
	if work.Dispatch {
		input := payload.Command
		budget := time.Until(b.accessDeadline())
		if b.Readiness.ProviderEndAt != nil {
			budget = min(budget, time.Until(*b.Readiness.ProviderEndAt))
		}
		deadline := min(time.Duration(input.TimeoutSeconds)*time.Second, budget)
		if deadline <= 0 {
			return runtimeResult{Problem: conflicts("EXPIRED", "The sandbox deadline has elapsed."), ExecState: "failed"}
		}
		callDeadline := deadline + time.Second
		execute := provider.Exec
		if work.EnvdSupervised {
			execute = supervisor.SupervisedExec
			callDeadline = min(deadline+4*time.Second, budget)
		}
		callCtx, cancel := context.WithTimeout(runContext, callDeadline)
		result, err = execute(callCtx, ref, runtime.Command{Executable: input.Executable, Args: input.Args,
			Directory: input.WorkingDir, Env: input.Environment, Timeout: deadline, Tag: tag, Capture: work.Capture})
		cancel()
	} else {
		reconnectCtx, cancel := context.WithTimeout(runContext, 6*time.Second)
		if work.EnvdSupervised {
			result, err = supervisor.ReconnectSupervised(reconnectCtx, ref, tag, false)
		} else {
			result, err = provider.ReconnectExec(reconnectCtx, ref, tag)
		}
		cancel()
		// The provider can retain an exit after the original output stream is gone.
		result.Truncated = true
	}
	if err == nil {
		if work.EnvdSupervised {
			return supervisedResult(result, work.Cancelled || cancellation.Load())
		}
		if result.TimedOut {
			return runtimeResult{Execution: &result, ExecState: "timed_out",
				Problem: &Error{Code: "EXECUTION_TIMED_OUT", Message: "The Guest command deadline expired and its cgroup was reaped.", Status: 409}}
		}
		if result.Cancelled {
			return runtimeResult{Execution: &result, ExecState: "cancelled", Cancelled: true}
		}
		if result.Code < 0 {
			return runtimeResult{Execution: &result, ExecState: "failed", Problem: &Error{Code: "EXECUTION_OUTCOME_UNKNOWN",
				Message: "The Guest process ended without a verified exit code.", Status: http.StatusServiceUnavailable}}
		}
		return runtimeResult{Execution: &result, ExecState: "exited"}
	}
	if cancellation.Load() {
		return cancelExecution()
	}
	if runtime.IsMissing(err) {
		return runtimeResult{Execution: &result, ExecState: "failed", Problem: &Error{Code: "EXECUTION_OUTCOME_UNKNOWN",
			Message: "The original Guest process is no longer observable.", Status: 503}}
	}
	problem := runtimeProblem(err)
	if problem.Retryable {
		result.Truncated = true
	}
	return runtimeResult{Execution: &result, ExecState: "failed", Problem: problem}
}

func supervisedResult(result runtime.Exit, cancelRequested bool) runtimeResult {
	if result.Cancelled && !cancelRequested {
		return runtimeResult{ExecState: "failed", Problem: &Error{Code: "EXECUTION_CANCELLATION_UNVERIFIED", Message: "No matching platform cancellation request was observed.", Status: 503}}
	}
	if result.TimedOut {
		return runtimeResult{Execution: &result, ExecState: "timed_out", Problem: &Error{Code: "EXECUTION_TIMED_OUT", Message: "The execution deadline passed and the Guest confirmed process cleanup.", Status: 409}}
	}
	if result.Cancelled {
		return runtimeResult{Execution: &result, ExecState: "cancelled", Cancelled: true}
	}
	return runtimeResult{Execution: &result, ExecState: "exited"}
}

func cancelGuestExecution(ctx context.Context, provider runtime.Provider, ref runtime.Ref, tag string) runtimeResult {
	terminateCtx, stopTerminate := context.WithTimeout(ctx, 6*time.Second)
	cancelErr := provider.TerminateExec(terminateCtx, ref, tag)
	stopTerminate()
	observeCtx, stopObserve := context.WithTimeout(ctx, 6*time.Second)
	exit, observeErr := provider.ReconnectExec(observeCtx, ref, tag)
	stopObserve()
	if provider.Kind() == runtime.NativeKind && observeErr == nil {
		// TerminateExec may return EXECUTION_PENDING or time out after dispatch,
		// while ReconnectExec already proves the original execution's final state.
		_ = cancelErr
		if exit.Cancelled {
			return runtimeResult{Execution: &exit, ExecState: "cancelled", Cancelled: true}
		}
		if exit.TimedOut {
			return runtimeResult{Execution: &exit, ExecState: "timed_out",
				Problem: &Error{Code: "EXECUTION_TIMED_OUT", Message: "The Guest command deadline expired and its cgroup was reaped.", Status: 409}}
		}
		if exit.Code < 0 {
			return runtimeResult{Execution: &exit, ExecState: "failed", Problem: &Error{Code: "EXECUTION_OUTCOME_UNKNOWN",
				Message: "The Guest process ended without a verified exit code.", Status: http.StatusServiceUnavailable}}
		}
		return runtimeResult{Execution: &exit, ExecState: "exited"}
	}
	exit.Truncated = true
	return runtimeResult{Execution: &exit, ExecState: "failed", Problem: &Error{Code: "EXECUTION_CANCELLATION_UNVERIFIED",
		Message: "The Guest cancellation could not confirm cleanup of the execution tree.", Status: 503}}
}

func (s *Service) completeRuntime(ctx context.Context, job *claim, work runtimeWork, result runtimeResult) error {
	if job.Kind == guestCheckpointOperation {
		return s.completeGuestCheckpoint(ctx, job, work, result)
	}
	return s.transaction(ctx, func(tx pgx.Tx) error {
		opState, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		actor := job.Command.Actor
		lateCancel := job.Kind == "sandbox.create" && opState == "cancel_requested" && !work.Cancelled
		if lateCancel {
			result.Readiness = runtime.Readiness{}
			result.Desired = "KILLED"
			if work.Dispatch || work.Sandbox.CreateDispatched {
				result.State = "UNKNOWN"
				if result.Observed.ID != "" {
					result.State = "STARTING"
				}
			} else if work.Sandbox.ID != "" {
				result.State = "FAILED"
			}
		}
		if job.Kind == "sandbox.create" && result.Problem != nil && result.State == "" && work.Sandbox.ID != "" && !work.Sandbox.CreateDispatched {
			result.State = "FAILED"
		}
		powerRunning := (powerOperation(job.Kind) || work.Payload.Fork != nil) && result.State == "RUNNING"
		if job.Kind == sandboxAttach && result.Problem == nil && !result.Cancelled && (!powerRunning || result.WorkspaceArchive == nil) {
			result.Problem = conflicts("WORKSPACE_RECEIPT_MISMATCH", "The Guest has not confirmed materialization of the selected workspace.")
		}
		if powerRunning && result.Problem == nil {
			current, err := currentActor(ctx, tx, actor)
			if err == nil {
				err = authorizeSandboxWrite(ctx, tx, current, work.Sandbox.ID, nil)
			}
			if err == nil {
				err = verifyPowerSession(ctx, tx, current, work.Sandbox)
			}
			if err == nil && work.Payload.Fork != nil {
				if result.Observed.ID != work.Sandbox.CreationKey || result.Observed.CPUCount != work.Sandbox.CPUCount || result.Observed.MemoryMB != work.Sandbox.MemoryMB || !time.Now().Before(work.Sandbox.accessDeadline()) {
					err = conflicts("RUNTIME_OWNER_MISMATCH", "The clone does not match its reserved execution identity, compute or deadline.")
				}
			}
			if err != nil {
				result.Problem = runtimeProblem(err)
			}
		}
		if result.WorkspaceArchive != nil && !lateCancel && result.Problem == nil {
			if err := publishSandboxWorkspace(ctx, tx, actor, work.Sandbox, *result.WorkspaceArchive); err != nil {
				if !errors.As(err, &result.Problem) {
					return err
				}
			}
		}
		if powerRunning && result.Problem != nil {
			result.State, result.Readiness, result.ToolsReady = "UNKNOWN", runtime.Readiness{}, false
			if !result.Problem.Retryable {
				result.Desired = "KILLED"
			}
		}
		if result.NativeSnapshot != nil {
			if err := publishNativeCapture(ctx, tx, actor, job, work, *result.NativeSnapshot); err != nil {
				return err
			}
		}
		if result.E2BResumed && result.Problem == nil && work.Sandbox.WorkspaceID != nil {
			current, err := currentActor(ctx, tx, actor)
			if err == nil {
				err = work.Sandbox.verifyWorkspaceFence(ctx, tx, current, true)
			}
			if err != nil {
				result.State, result.Desired = "RESUMING", "RUNNING"
				result.Readiness, result.Problem = runtime.Readiness{}, runtimeProblem(err)
			}
		}
		if result.State != "" {
			if job.Kind == sandboxExpireOperation {
				if err := saveSandboxExpiryEvidence(ctx, tx, job, work.Sandbox, work.Payload.Expiry, result); err != nil {
					return err
				}
			}
			observed := result.Observed
			tag, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET state=$3,desired_state=COALESCE(NULLIF($4,''),desired_state),
				provider_sandbox_id=COALESCE(NULLIF($5,''),provider_sandbox_id),
				provider_state=CASE WHEN $24 THEN NULL ELSE COALESCE(NULLIF($6,''),provider_state) END,cpu_count=COALESCE(NULLIF($7,0),cpu_count),
				memory_mb=COALESCE(NULLIF($8,0),memory_mb),guest_agent_ready=$9,build_verified=$10,guest_pty_ready=$25,
				guest_debug_adapters=coalesce($26::text[],'{}'),
				envd_version=COALESCE(NULLIF($11,''),envd_version),last_observed_at=CASE WHEN $6<>'' OR $24 THEN clock_timestamp() ELSE last_observed_at END,
				provider_end_at=CASE WHEN $24 OR (provider_kind='e2b_runtime' AND $6='paused') THEN NULL ELSE COALESCE($12,provider_end_at) END,
				provider_paused_expires_at=CASE WHEN $24 THEN NULL WHEN $6='' THEN provider_paused_expires_at ELSE $13 END,version=version+1,
				create_dispatched=CASE WHEN $17 THEN false ELSE create_dispatched END,
				termination_dispatched=termination_dispatched OR $18,
				termination_accepted_at=CASE WHEN $18 THEN COALESCE(termination_accepted_at,now()) ELSE termination_accepted_at END,
				guest_agent_version=COALESCE(NULLIF($19,''),guest_agent_version),environment_tools_ready=$20,
				provider_pause_mode=CASE WHEN $24 THEN NULL WHEN $6='' THEN provider_pause_mode ELSE NULLIF($21,'') END,
				provider_paused_retention_seconds=CASE WHEN $24 AND $3<>'STOPPED' THEN NULL WHEN $6='' THEN provider_paused_retention_seconds ELSE $22 END,
				checkpoint_attempt_at=CASE WHEN $23='' THEN checkpoint_attempt_at END,
    checkpoint_attempt_deadline=CASE WHEN $23='' THEN checkpoint_attempt_deadline END,
    checkpoint_confirmed_at=CASE WHEN $23='' THEN checkpoint_confirmed_at END,
    incarnation_id=COALESCE(NULLIF($23,''),incarnation_id),ownership_generation=ownership_generation+CASE WHEN $23='' THEN 0 ELSE 1 END
				WHERE tenant_id=$1 AND id=$2 AND active_operation_id=$14 AND incarnation_id=$15 AND ownership_generation=$16`,
				actor.TenantID, work.Sandbox.ID, result.State, result.Desired, observed.ID, observed.State, observed.CPUCount,
				observed.MemoryMB, result.Readiness.GuestAgentReady, result.Readiness.BuildVerified, observed.EnvdVersion,
				timeOrNull(observed.EndAt), observed.PausedUntil, job.ID, work.Sandbox.Readiness.IncarnationID, work.Sandbox.Ownership,
				result.ResetCreation, result.TerminationAccepted, result.Readiness.GuestAgentVersion, result.ToolsReady && !lateCancel,
				observed.PauseMode, observed.Retention, e2bResumedIncarnation(job, result), result.TerminationObserved, result.Readiness.PTYSupported, result.Readiness.DebugAdapters)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return errLeaseLost
			}
			if result.RestoreKey != "" {
				if err := publishNativeRestore(ctx, tx, actor, job, work, result.RestoreKey); err != nil {
					return err
				}
			}
			if job.Kind == "sandbox.resume" && result.State == "RUNNING" && result.Readiness.GuestAgentReady && work.Sandbox.NativeSnapshotID != nil {
				if err := publishNativeResidentResume(ctx, tx, actor, job, work.Sandbox); err != nil {
					return err
				}
			}
			if err := record(ctx, tx, job.Command, job.ProjectID, &job.ID, "sandbox.observed", work.Sandbox.ID, result.State); err != nil {
				return err
			}
		}
		if opState == "cancel_requested" && job.Kind == "sandbox.image_probe" {
			result.Cancelled, result.Problem = true, nil
		}
		if result.ImageProbe != nil && opState != "cancel_requested" {
			if err := s.saveRuntimeImageProbe(ctx, tx, job, work.Sandbox, *result.ImageProbe, result.Observed); err != nil {
				return err
			}
		}
		opResult, delay := "succeeded", time.Duration(0)
		switch {
		case lateCancel && job.Attempts < job.MaxAttempts:
			opResult = "cancel_requested"
		case lateCancel:
			opResult = "failed"
			result.Problem = &Error{Code: "PROVIDER_CANCELLATION_UNKNOWN", Message: "The creation could not be settled after cancellation.", Status: 503, Retryable: true}
		case result.Problem != nil:
			opResult = "failed"
			if result.Problem.Retryable && job.Attempts < job.MaxAttempts {
				opResult, delay = "pending", time.Second<<min(job.Attempts-1, 6)
				if opState == "cancel_requested" {
					opResult = "failed"
					if job.Kind == "sandbox.create" || runtimeTermination(job.Kind) || nativeSnapshotOperation(job.Kind) || e2bLifecycleOperation(job.Kind) {
						opResult = "cancel_requested"
					}
				}
			}
		case result.Cancelled:
			opResult = "cancelled"
		}
		if work.Sandbox.Volume != nil && (result.State != "" || job.Kind == sandboxVolumeAttach) {
			if err := publishVolumeObservation(ctx, tx, job, work.Sandbox, result); err != nil {
				return err
			}
		}
		if job.Kind == sandboxAttach && opResult == "succeeded" {
			if err := publishMountObservation(ctx, tx, actor.TenantID, job.ID, "materialized"); err != nil {
				return err
			}
		}
		if result.State == "STOPPED" || result.State == "KILLED" || result.State == "DELETED" ||
			job.Kind == sandboxExpireOperation && !work.Payload.Expiry.idleTransition() && result.State == "HIBERNATED" && result.Problem == nil ||
			result.State == "FAILED" && opResult != "pending" && opResult != "cancel_requested" &&
				(!work.Sandbox.CreateDispatched && !work.Dispatch || result.ResetCreation) {
			if err := releaseSandboxWorkspace(ctx, tx, actor.TenantID, work.Sandbox); err != nil {
				return err
			}
		}
		if job.Kind == "sandbox.create" && work.Environment != nil && (opResult == "succeeded" || opResult == "failed" || opResult == "cancelled") {
			outcome := opResult
			var observed *sandboxRecord
			if result.Readiness.BuildVerified {
				observed = &work.Sandbox
			}
			if opResult == "succeeded" && result.Readiness.BuildVerified && result.ToolsReady {
				outcome = "ready"
			} else if opResult == "succeeded" {
				outcome = "unsupported"
			}
			if err := writeEnvironmentHistory(ctx, tx, job.Command, job.ID, *work.Environment, outcome, observed, result.MeasuredTools); err != nil {
				return err
			}
		}
		if result.ExecState != "" {
			exit := result.Execution
			if exit == nil {
				exit = &runtime.Exit{}
			}
			if job.ParentTest != nil {
				exit.Stdout, exit.Stderr = "", ""
			}
			var code *int
			if result.ExecState == "exited" {
				code = &exit.Code
			}
			executionState := result.ExecState
			if opResult == "pending" || opResult == "cancel_requested" {
				executionState = "running"
			}
			_, err := tx.Exec(ctx, `UPDATE runtime_executions SET state=$3,exit_code=$4,
				stdout=CASE WHEN $5='' THEN stdout ELSE $5 END,stderr=CASE WHEN $6='' THEN stderr ELSE $6 END,
				output_truncated=output_truncated OR $7 WHERE tenant_id=$1 AND id=$2 AND operation_id=$8 AND incarnation_id=$9`,
				actor.TenantID, work.Payload.ExecutionID, executionState, code, strings.ReplaceAll(exit.Stdout, "\x00", "\uFFFD"),
				strings.ReplaceAll(exit.Stderr, "\x00", "\uFFFD"), exit.Truncated, job.ID, work.Sandbox.Readiness.IncarnationID)
			if err != nil {
				return err
			}
		}
		// Do not treat time spent executing a long-running command as idle.
		if job.Kind == "sandbox.exec" && opResult != "pending" && opResult != "cancel_requested" && work.Sandbox.Budget.InactivityEnabled && result.ExecState != "" {
			if _, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET last_activity_at=clock_timestamp()
 WHERE tenant_id=$1 AND id=$2 AND incarnation_id=$3 AND active_operation_id=$4 AND state='RUNNING' AND desired_state='RUNNING'`, actor.TenantID, work.Sandbox.ID, work.Sandbox.Readiness.IncarnationID, job.ID); err != nil {
				return err
			}
		}
		return finishOperation(ctx, tx, job, opResult, result.Problem, delay)
	})
}

func timeOrNull(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	return &value
}
