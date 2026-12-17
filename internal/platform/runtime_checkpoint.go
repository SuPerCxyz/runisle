package platform

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const guestCheckpointOperation = "sandbox.workspace_checkpoint"

type guestCheckpointRequest struct {
	Automatic      bool   `json:"automatic,omitempty"`
	IncludeNew     bool   `json:"include_untracked"`
	CancellationID string `json:"cancellation_operation_id,omitempty"`
}

type CheckpointEvidence struct {
	ID             string              `json:"checkpoint_id"`
	WorkspaceID    string              `json:"workspace_id"`
	BaseRevisionID string              `json:"project_revision_manifest_id"`
	Sources        []map[string]string `json:"per_source_revisions"`
	Generation     int                 `json:"checkpoint_generation"`
	Durability     string              `json:"durability"`
	Scope          string              `json:"durability_scope"`
	CreatedAt      time.Time           `json:"created_at"`
}

func checkpointEvidence(ctx context.Context, tx pgx.Tx, actor Actor, checkpoint Checkpoint) (CheckpointEvidence, error) {
	revision, err := readRevision(ctx, tx, actor.TenantID, checkpoint.ProjectID, checkpoint.BaseRevisionID)
	if err != nil {
		return CheckpointEvidence{}, err
	}
	sources := make([]map[string]string, 0, len(revision.Items))
	for _, item := range revision.Items {
		source := map[string]string{"source_id": item.InputID(), "source_type": item.SourceType,
			"revision_id": item.RevisionID, "mount_path": item.MountPath}
		if item.SourceType == "git" {
			source["repository_id"] = item.RepositoryID
			for _, git := range checkpoint.Git {
				if git.matches(item) && git.Archive.HeadOID != "" {
					source["revision_id"] = git.Archive.HeadOID
					break
				}
			}
		}
		sources = append(sources, source)
	}
	return CheckpointEvidence{ID: checkpoint.ID, WorkspaceID: checkpoint.WorkspaceID, BaseRevisionID: checkpoint.BaseRevisionID,
		Sources: sources, Generation: checkpoint.Generation, CreatedAt: checkpoint.CreatedAt, Durability: checkpoint.Durability, Scope: checkpoint.DurabilityScope}, nil
}

func completedWorkspaceCheckpoint(ctx context.Context, tx pgx.Tx, cmd Command, actor Actor, checkpoint Checkpoint) (Operation, error) {
	evidence, err := checkpointEvidence(ctx, tx, actor, checkpoint)
	if err != nil {
		return Operation{}, err
	}
	return scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o(tenant_id,id,user_id,key_id,project_id,resource_id,kind,request_id,payload,status,
		completed_at,result_checkpoint) VALUES($1,$2,$3,$4,$5,$6,'workspace.checkpoint',$7,'{}','succeeded',now(),$8) RETURNING `+operationFields,
		actor.TenantID, NewID("op"), actor.UserID, actor.KeyID, checkpoint.ProjectID, checkpoint.WorkspaceID, cmd.RequestID, evidence))
}

func workspaceSandbox(ctx context.Context, tx pgx.Tx, actor Actor, workspace workspaceRecord) (*sandboxRecord, error) {
	if workspace.WriterLease == nil {
		return nil, nil
	}
	var id string
	err := tx.QueryRow(ctx, `SELECT id FROM runtime_sandboxes WHERE tenant_id=$1 AND workspace_id=$2 AND workspace_lease_id=$3
		AND workspace_lease_epoch=$4 AND state NOT IN ('STOPPED','KILLED','DELETED')`,
		actor.TenantID, workspace.ID, workspace.WriterLease, workspace.WriterEpoch).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b, err := readSandbox(ctx, tx, actor, id, true)
	if err != nil {
		return nil, err
	}
	if b.State == "STOPPED" || b.State == "KILLED" || b.State == "DELETED" {
		return nil, nil
	}
	return &b, nil
}

func (s *Service) enqueueGuestCheckpoint(ctx context.Context, tx pgx.Tx, cmd Command, actor Actor, box sandboxRecord, input guestCheckpointRequest) (Operation, error) {
	if box.ParentTestOperation != nil {
		return Operation{}, conflicts("TEST_RUN_MANAGED", "Use the owning TestRun to manage this sandbox.")
	}
	if err := runtimeBusy(ctx, tx, actor, box); err != nil {
		return Operation{}, err
	}
	if err := s.checkGuestCheckpoint(ctx, tx, actor, box, input); err != nil {
		return Operation{}, err
	}
	operation, err := enqueueRuntime(ctx, tx, actor, cmd, NewID("op"), box.ProjectID, box.ID, guestCheckpointOperation,
		runtimeOperation{SandboxID: box.ID, Checkpoint: &input})
	if err != nil {
		return Operation{}, err
	}
	_, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET active_operation_id=$3,version=version+1 WHERE tenant_id=$1 AND id=$2`,
		actor.TenantID, box.ID, operation.ID)
	return operation, err
}

func (s *Service) checkGuestCheckpoint(ctx context.Context, tx pgx.Tx, actor Actor, box sandboxRecord, input guestCheckpointRequest) error {
	if err := box.canExecute(); err != nil {
		return err
	}
	provider, err := s.providerFor(actor, box)
	if err != nil {
		return err
	}
	if _, ok := provider.(runtime.WorkspaceCheckpointExporter); !ok || !runtime.GuestWorkspaceAvailable(provider) {
		return Unsupported("The owning runtime cannot collect a current Workspace checkpoint.")
	}
	if err := box.verifyWorkspaceFence(ctx, tx, actor, false); err != nil {
		return err
	}
	if input.CancellationID == "" {
		return taskWorkspaceWritable(ctx, tx, actor.TenantID, *box.WorkspaceID)
	}
	var allowed bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_runs r JOIN agent_tasks t ON (t.tenant_id,t.id)=(r.tenant_id,r.task_id)
		WHERE r.tenant_id=$1 AND r.workspace_id=$2 AND t.cancellation_operation_id=$3 AND r.state='cancel_requested'
		AND t.state='cancel_requested')`, actor.TenantID, box.WorkspaceID, input.CancellationID).Scan(&allowed)
	if err == nil && !allowed {
		return conflicts("STALE_OPERATION", "This cancellation no longer owns the workspace capture.")
	}
	return err
}

func (s *Service) completeGuestCheckpoint(ctx context.Context, job *claim, work runtimeWork, result runtimeResult) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		if state == "cancel_requested" {
			return finishOperation(ctx, tx, job, "cancelled", nil, 0)
		}
		problem := result.Problem
		if problem == nil {
			publication, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			err = s.publishGuestCheckpoint(ctx, publication, job, work, result.CapturedCheckpoint)
			if err == nil {
				if err := publication.Commit(ctx); err != nil {
					return err
				}
				return finishOperation(ctx, tx, job, "succeeded", nil, 0)
			}
			if rollbackErr := publication.Rollback(ctx); rollbackErr != nil {
				return errors.Join(err, rollbackErr)
			}
			if !errors.As(err, &problem) {
				return err
			}
		}
		if problem.Retryable && job.Attempts < job.MaxAttempts && work.Payload.Checkpoint != nil && !work.Payload.Checkpoint.Automatic {
			return finishOperation(ctx, tx, job, "pending", problem, time.Second<<min(job.Attempts-1, 6))
		}
		if err := recordCheckpointFailure(ctx, tx, job, problem.Code); err != nil {
			return err
		}
		return finishOperation(ctx, tx, job, "failed", problem, 0)
	})
}

func (s *Service) publishGuestCheckpoint(ctx context.Context, tx pgx.Tx, job *claim, work runtimeWork, capture *checkpointCapture) error {
	if capture == nil {
		return conflicts("INVALID_GUEST_ARCHIVE", "The Guest did not provide a complete checkpoint.")
	}
	files := capture.files
	actor, err := currentActor(ctx, tx, job.Command.Actor)
	if err != nil {
		return err
	}
	if err := authorizeProjectWrite(ctx, tx, actor, work.Sandbox.ProjectID); err != nil {
		return err
	}
	box, err := readSandbox(ctx, tx, actor, work.Sandbox.ID, true)
	if err != nil {
		return err
	}
	if box.ActiveOperation != job.ID || box.Ownership != work.Sandbox.Ownership || box.Readiness.IncarnationID != work.Sandbox.Readiness.IncarnationID ||
		box.ref() != work.Sandbox.ref() || box.WorkspaceID == nil || valueOrEmpty(box.WorkspaceID) != valueOrEmpty(work.Sandbox.WorkspaceID) ||
		box.WorkspaceGeneration == nil || work.Sandbox.WorkspaceGeneration == nil || box.WorkspaceLeaseEpoch == nil || work.Sandbox.WorkspaceLeaseEpoch == nil ||
		valueOrEmpty(box.WorkspaceLeaseID) != valueOrEmpty(work.Sandbox.WorkspaceLeaseID) ||
		*box.WorkspaceGeneration != *work.Sandbox.WorkspaceGeneration || *box.WorkspaceLeaseEpoch != *work.Sandbox.WorkspaceLeaseEpoch {
		return conflicts("STALE_OPERATION", "The Guest or Workspace fence changed after collection.")
	}
	w, err := readWorkspace(ctx, tx, actor, *box.WorkspaceID, true)
	if err != nil {
		return err
	}
	if err := s.checkGuestCheckpoint(ctx, tx, actor, box, *work.Payload.Checkpoint); err != nil {
		return err
	}
	if err := s.verifyManifest(ctx, tx, actor.TenantID, w.ProjectID, files); err != nil {
		return gitArchiveError(err)
	}
	for _, state := range capture.git {
		if err := verifyManifestReferences(ctx, tx, actor.TenantID, w.ProjectID, []File{state.Pack}); err != nil {
			return gitArchiveError(err)
		}
	}
	digest, err := contentDigest(files)
	if err != nil {
		return err
	}
	if digest == w.FileDigest && sameWorkspaceGit(capture.git, w.Git) && work.Payload.Checkpoint.Automatic {
		// No changes. Confirm the already published snapshot, without creating
		// another row, incrementing the generation, or using fresh quota.
		if w.LastCheckpointID == nil || valueOrEmpty(w.LastCheckpointID) != valueOrEmpty(box.WorkspaceCheckpoint) {
			return StaleVersion()
		}
		prior, err := readCheckpoint(ctx, tx, actor, w, *w.LastCheckpointID)
		if err != nil {
			return err
		}
		if prior.Generation != w.CurrentGeneration || prior.ManifestDigest != digest || !sameWorkspaceGit(prior.Git, w.Git) {
			return StaleVersion()
		}
		evidence, err := checkpointEvidence(ctx, tx, actor, prior)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE operations SET result_checkpoint=$3 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, job.ID, evidence); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE workspaces SET checkpoint_error=NULL,checkpoint_failed_at=NULL,recovery_reason=NULL,unconfirmed_generation=NULL,unconfirmed_since=NULL,unconfirmed_until=NULL WHERE tenant_id=$1 AND id=$2`, actor.TenantID, w.ID); err != nil {
			return err
		}
		if err := confirmGuestCapture(ctx, tx, job, box, capture, work.Payload.Checkpoint.IncludeNew); err != nil {
			return err
		}
		return record(ctx, tx, job.Command, job.ProjectID, &job.ID, "workspace.checkpoint_verified", prior.ID, "saved_local")
	}
	if digest != w.FileDigest || !sameWorkspaceGit(capture.git, w.Git) {
		err = tx.QueryRow(ctx, `UPDATE workspaces SET files=$3,file_digest=$4,git_state=COALESCE($5::jsonb,'[]'),generation=generation+1,version=version+1,updated_at=now()
			WHERE tenant_id=$1 AND id=$2 AND writer_expires_at>clock_timestamp() RETURNING generation,version`,
			actor.TenantID, w.ID, files, digest, capture.git).Scan(&w.CurrentGeneration, &w.Version)
		if errors.Is(err, pgx.ErrNoRows) {
			return conflicts("WORKSPACE_BUSY", "The write lease expired before publication.")
		}
		if err != nil {
			return err
		}
		w.Files, w.FileDigest, w.Git = files, digest, capture.git
	}
	checkpoint, err := saveSelectedCheckpoint(ctx, tx, actor, w, &WriteFence{LeaseID: *box.WorkspaceLeaseID, Epoch: *box.WorkspaceLeaseEpoch}, work.Payload.Checkpoint.IncludeNew)
	if err != nil {
		return err
	}
	planID, err := s.checkpointContinuationPlan(ctx, tx, actor, box, w)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET workspace_checkpoint_id=$3,workspace_generation=$4,
		environment_plan_id=COALESCE($5,environment_plan_id),version=version+1
		WHERE tenant_id=$1 AND id=$2`, actor.TenantID, box.ID, checkpoint.ID, checkpoint.Generation, planID); err != nil {
		return err
	}
	if planID != nil {
		if _, err := tx.Exec(ctx, `UPDATE workspaces SET prepared_plan_id=$3 WHERE tenant_id=$1 AND id=$2 AND prepared_plan_id=$4`,
			actor.TenantID, w.ID, planID, box.PlanID); err != nil {
			return err
		}
	}
	if planID != nil && box.SessionID != nil {
		if err := bindSessionEnvironmentPlan(ctx, tx, actor, *box.SessionID, w.ProjectID, *planID); err != nil {
			return err
		}
	}
	evidence, err := checkpointEvidence(ctx, tx, actor, checkpoint)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE operations SET result_checkpoint=$3 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, job.ID, evidence); err != nil {
		return err
	}
	if err := confirmGuestCapture(ctx, tx, job, box, capture, work.Payload.Checkpoint.IncludeNew); err != nil {
		return err
	}
	return record(ctx, tx, job.Command, job.ProjectID, &job.ID, "workspace.checkpoint", checkpoint.ID, "saved_local")
}

func (s *Service) checkpointContinuationPlan(ctx context.Context, tx pgx.Tx, actor Actor, box sandboxRecord, w workspaceRecord) (*string, error) {
	if box.PlanID == nil || *box.WorkspaceGeneration == w.CurrentGeneration {
		return nil, nil
	}
	changing, err := readEnvironmentPlan(ctx, tx, actor, *box.PlanID)
	if err != nil {
		if sessionNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if changing.WorkspaceID == nil || *changing.WorkspaceID != w.ID || changing.Generation == nil ||
		changing.ProjectID != w.ProjectID || changing.RevisionID != w.BaseRevisionID || changing.RuntimeInstanceID != box.RuntimeInstanceID ||
		changing.TemplateRevisionID != box.TemplateRevisionID || changing.BuildRef != box.BuildRef || changing.Marker != box.MarkerSHA256 {
		return nil, nil
	}
	changing.Generation = &w.CurrentGeneration
	if _, err := s.validateExecutablePlan(ctx, tx, actor, changing, true); err != nil {
		var problem *Error
		if errors.As(err, &problem) {
			return nil, nil
		}
		return nil, err
	}
	if changing.Constraints.SourcePlanID == "" {
		changing.Constraints.SourcePlanID = changing.ID
	}
	changing.ID, changing.CreatedAt, changing.Digest = NewID("env-plan"), time.Now().UTC(), ""
	if err := insertResolvedEnvironmentPlan(ctx, tx, actor, &changing); err != nil {
		// A stale continuation must not roll back a confirmed workspace save.
		var reason *Error
		if errors.As(err, &reason) && reason.Code == "PLAN_STALE" {
			return nil, nil
		}
		return nil, err
	}
	return &changing.ID, nil
}
