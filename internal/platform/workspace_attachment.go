package platform

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const (
	sandboxAttach = "sandbox.workspace_attach"
	sandboxDetach = "sandbox.workspace_detach"
)

type attachmentRequest struct {
	WorkspaceID  string `json:"workspace_id"`
	CheckpointID string `json:"checkpoint_id"`
	Generation   int    `json:"generation"`
	WriterEpoch  int64  `json:"writer_epoch"`
}

func supportsWorkspaceAttachment(provider runtime.Provider) bool {
	_, imports := provider.(runtime.WorkspaceImporter)
	_, exports := provider.(runtime.WorkspaceCheckpointExporter)
	return supportsStop(provider) && imports && exports && runtime.GuestWorkspaceAvailable(provider)
}

func (s *Service) HasWorkspaceAttachments(actor Actor) bool {
	return s.objects != nil && slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(binding RuntimeBinding) bool {
		return supportsWorkspaceAttachment(binding.Provider)
	})
}

// 租约到期只撤回写入授权。旧 Guest 未确认退出时，禁止新写者接管。
const unresolvedWorkspaceGuest = `b.workspace_lease_id IS NOT NULL
		AND b.state NOT IN ('STOPPED','KILLED','DELETED')
		AND NOT (b.state='FAILED' AND NOT b.create_dispatched)
		AND NOT (b.state='HIBERNATED' AND b.desired_state='HIBERNATED'
			AND coalesce(b.hard_expiry_evidence->>'state','')='HIBERNATED'
			AND coalesce(b.hard_expiry_evidence->>'reason','')<>'idle_timeout_seconds')`

func checkWorkspaceReleased(ctx context.Context, tx pgx.Tx, tenant, workspace string) error {
	var unsafe, expired bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM runtime_sandboxes b
		WHERE b.tenant_id=$1 AND b.workspace_id=$2 AND `+unresolvedWorkspaceGuest+`),
		EXISTS(SELECT 1 FROM workspaces WHERE tenant_id=$1 AND id=$2 AND writer_expires_at<=clock_timestamp())`,
		tenant, workspace).Scan(&unsafe, &expired)
	if err != nil {
		return err
	}
	if unsafe && expired {
		return conflicts("ATTACHMENT_UNCERTAIN", "A writer lease expired without a verified shutdown. Restore a saved checkpoint into a different workspace.")
	}
	if unsafe {
		return conflicts("WORKSPACE_BUSY", "A previous Guest still owns this workspace or has no verified shutdown receipt.")
	}
	return nil
}

func checkAttachmentTarget(b sandboxRecord) error {
	if b.HostUnverified {
		return nativePlacementUnavailable("NATIVE_HOST_UNKNOWN", "The owning Native Host is not verified.")
	}
	if b.State != "STOPPED" || b.Readiness.DesiredState != "STOPPED" {
		return conflicts("REQUIRES_STOP_RECONFIGURE", "Save the workspace and confirm a controlled stop before changing the attachment.")
	}
	if err := checkColdStartState(b); err != nil {
		return err
	}
	if b.Volume != nil || b.SessionBound || b.PlanID != nil || b.ParentTestOperation != nil || b.NativeSnapshotID != nil {
		return conflicts("BINDING_CONFLICT", "The sandbox is pinned to a session, environment, test or snapshot. Create a separate sandbox.")
	}
	return nil
}

// 对旧实例执行只读复核。仅凭 STOPPED 行或过期的心跳不能授权换绑。
func verifyStoppedInstance(ctx context.Context, provider runtime.Provider, b sandboxRecord) error {
	if !b.TerminationDispatched || b.ref().ID == "" || b.CreationKey == "" {
		return unverifiedPowerStop().Problem
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if b.ProviderKind == runtime.E2BKind {
		result := reconcileE2BTermination(probe, provider, b, "STOPPED")
		if result.State == "STOPPED" && result.TerminationObserved {
			return nil
		}
	} else if b.ProviderKind == runtime.NativeKind {
		observed, err := provider.Get(probe, b.ref())
		if err == nil && observed.ID == b.ref().ID && observed.State == "stopped" && observed.GracefulShutdown {
			return nil
		}
	}
	return unverifiedPowerStop().Problem
}

func attachmentSource(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, id string) (attachmentRequest, error) {
	var selected attachmentRequest
	if b.WorkspaceID != nil {
		return selected, conflicts("BINDING_CONFLICT", "Detach the current workspace before attaching another one.")
	}
	w, err := readWorkspace(ctx, tx, actor, id, true)
	if err != nil {
		return selected, err
	}
	if w.ProjectID != b.ProjectID {
		return selected, NotFound()
	}
	if w.WriterID != nil {
		return selected, conflicts("WORKSPACE_BUSY", "The selected workspace already has a current writer.")
	}
	if err := checkWorkspaceReleased(ctx, tx, actor.TenantID, id); err != nil {
		return selected, err
	}
	if w.PreparedPlanID != nil || w.PrivateOwner != nil {
		return selected, conflicts("BINDING_CONFLICT", "Use the workspace's own session, task or environment to start this workspace.")
	}
	if w.LastCheckpointID == nil || w.CheckpointGeneration == nil || *w.CheckpointGeneration != w.CurrentGeneration {
		return selected, conflicts("NEEDS_SYNC", "Save the current workspace generation before attaching it.")
	}
	return attachmentRequest{WorkspaceID: id, CheckpointID: *w.LastCheckpointID, Generation: w.CurrentGeneration, WriterEpoch: w.WriterEpoch}, nil
}

func (a *attachmentRequest) bind(b *sandboxRecord) {
	b.WorkspaceID, b.WorkspaceCheckpoint, b.WorkspaceGeneration = &a.WorkspaceID, &a.CheckpointID, &a.Generation
}

func (s *Service) ChangeWorkspaceAttachment(ctx context.Context, cmd Command, workspace, sandbox string, attach bool, version *int) (Operation, error) {
	if !ValidID(workspace) || !ValidID(sandbox) {
		return Operation{}, Invalid("A workspace and sandbox ID are required.")
	}
	kind := sandboxDetach
	if attach {
		kind = sandboxAttach
	}
	return mutate(ctx, s, cmd, kind, []any{workspace, sandbox, version}, func(tx pgx.Tx, actor Actor) error {
		if err := authorizeSandboxWrite(ctx, tx, actor, sandbox, nil); err != nil {
			return err
		}
		// 只锁目标沙箱的项目，拒绝跨项目请求和私有工作区重放。
		var visible bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workspaces w JOIN runtime_sandboxes b
			ON b.tenant_id=w.tenant_id AND b.project_id=w.project_id
			WHERE w.tenant_id=$1 AND w.id=$3 AND b.id=$4 AND `+readPrivateWorkspace+`)`,
			actor.TenantID, actor.UserID, workspace, sandbox).Scan(&visible); err != nil {
			return err
		}
		if !visible {
			return NotFound()
		}
		return nil
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		b, err := readOwnSandbox(ctx, tx, actor, sandbox, true)
		if err != nil {
			return Operation{}, err
		}
		if err := rejectConfiguredGuest(ctx, tx, actor.TenantID, sandbox); err != nil {
			return Operation{}, err
		}

		if version != nil && b.Version != *version {
			return Operation{}, StaleVersion()
		}
		if err := runtimeBusy(ctx, tx, actor, b); err != nil {
			return Operation{}, err
		}
		provider, err := s.providerFor(actor, b)
		if err != nil {
			return Operation{}, err
		}
		if s.objects == nil || !supportsWorkspaceAttachment(provider) {
			return Operation{}, Unsupported("Workspace reconfiguration requires verified shutdown, import and checkpoint support.")
		}
		if err := checkAttachmentTarget(b); err != nil {
			return Operation{}, err
		}
		if err := validateRuntimeBudget(b.Budget, provider, attach); err != nil {
			return Operation{}, err
		}
		if !attach {
			return detachWorkspace(ctx, tx, cmd, actor, provider, b, workspace)
		}
		selected, err := attachmentSource(ctx, tx, actor, b, workspace)
		if err != nil {
			return Operation{}, err
		}
		selected.bind(&b)
		if _, _, err = s.checkPowerStart(ctx, tx, actor, b); err != nil {
			return Operation{}, err
		}
		payload := runtimeOperation{SandboxID: b.ID, Attachment: &selected}
		if err = retainPowerBuild(ctx, tx, actor, b, &payload); err != nil {
			return Operation{}, err
		}
		return enqueuePower(ctx, tx, actor, cmd, b, kind, payload)
	})
}

func detachWorkspace(ctx context.Context, tx pgx.Tx, cmd Command, actor Actor, provider runtime.Provider, b sandboxRecord, id string) (Operation, error) {
	if valueOrEmpty(b.WorkspaceID) != id {
		return Operation{}, NotFound()
	}
	w, err := readWorkspace(ctx, tx, actor, id, true)
	if err != nil {
		return Operation{}, err
	}
	if w.ProjectID != b.ProjectID || b.WorkspaceCheckpoint == nil || b.WorkspaceGeneration == nil || b.WorkspaceArchiveDigest == nil {
		return Operation{}, conflicts("NEEDS_SYNC", "The previous attachment has no verified checkpoint and Guest receipt.")
	}
	if w.WriterID != nil {
		return Operation{}, conflicts("WORKSPACE_BUSY", "The workspace has a current writer.")
	}
	if err := checkWorkspaceReleased(ctx, tx, actor.TenantID, id); err != nil {
		return Operation{}, err
	}
	// 检查上次停机保存的原版本。后续另存的检查点和当前编辑均保持原样。
	var saved bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workspace_checkpoints WHERE tenant_id=$1 AND workspace_id=$2 AND id=$3 AND generation=$4)`,
		actor.TenantID, id, b.WorkspaceCheckpoint, b.WorkspaceGeneration).Scan(&saved); err != nil {
		return Operation{}, err
	}
	if !saved {
		return Operation{}, conflicts("NEEDS_SYNC", "The previous checkpoint is no longer available.")
	}
	if err := verifyStoppedInstance(ctx, provider, b); err != nil {
		return Operation{}, err
	}
	if _, err := currentActor(ctx, tx, actor); err != nil {
		return Operation{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET workspace_id=NULL,workspace_checkpoint_id=NULL,workspace_generation=NULL,
	    workspace_lease_id=NULL,workspace_lease_epoch=NULL,workspace_archive_sha256=NULL,version=version+1
			WHERE tenant_id=$1 AND id=$2 AND clock_timestamp()<$3`, actor.TenantID, b.ID, b.accessDeadline())
	if err != nil {
		return Operation{}, err
	}
	if tag.RowsAffected() != 1 {
		return Operation{}, conflicts("EXPIRED", "The sandbox expired while rechecking shutdown.")
	}
	op, err := completedSandboxOperation(ctx, tx, cmd, b, sandboxDetach)
	if err != nil {
		return Operation{}, err
	}
	op.ObservedMountState = "detached"
	return op, publishMountObservation(ctx, tx, actor.TenantID, op.ID, op.ObservedMountState)
}

func publishMountObservation(ctx context.Context, tx pgx.Tx, tenant, operation, state string) error {
	_, err := tx.Exec(ctx, `UPDATE operations SET payload=jsonb_set(payload,'{observed_mount_state}',to_jsonb($3::text)) WHERE tenant_id=$1 AND id=$2`, tenant, operation, state)
	return err
}
