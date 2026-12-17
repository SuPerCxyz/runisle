package platform

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
)

type WorkspacePrepareInput struct {
	ProjectID    string              `json:"project_id"`
	SessionID    string              `json:"session_id,omitempty"`
	Mode         string              `json:"mode"`
	WorkspaceID  string              `json:"workspace_id,omitempty"`
	BaseRevision string              `json:"base_revision,omitempty"`
	CheckpointID string              `json:"checkpoint_id,omitempty"`
	Name         string              `json:"name,omitempty"`
	Version      *int                `json:"expected_version,omitempty"`
	Context      *EnvironmentContext `json:"environment_context,omitempty"`
	Request      *EnvironmentRequest `json:"environment_request,omitempty"`
	PlanID       string              `json:"plan_id,omitempty"`
}

func (input WorkspacePrepareInput) valid() bool {
	if !ValidID(input.ProjectID) || (input.SessionID != "" && !ValidID(input.SessionID)) ||
		(input.Name != "" && !validName(input.Name, 256)) || (input.Context != nil && !input.Context.valid()) ||
		(input.PlanID != "" && (!ValidID(input.PlanID) || input.Request != nil)) ||
		input.Version != nil && *input.Version < 0 || input.Request != nil && !validWorkspaceEnvironmentRequest(*input.Request) {
		return false
	}
	switch input.Mode {
	case "resume_specific":
		return ValidID(input.WorkspaceID) && input.BaseRevision == "" && input.CheckpointID == "" && input.Name == ""
	case "fork_project_revision":
		return ValidID(input.BaseRevision) && input.WorkspaceID == "" && input.CheckpointID == ""
	case "fork_checkpoint":
		return ValidID(input.CheckpointID) && (input.WorkspaceID == "" || ValidID(input.WorkspaceID)) && input.BaseRevision == ""
	default:
		return false
	}
}

func validWorkspaceEnvironmentRequest(request EnvironmentRequest) bool {
	switch request.Mode {
	case "auto":
		return request.ProfileID == "" && request.ProfileRevisionID == "" && request.PlanID == ""
	case "profile":
		return ValidID(request.ProfileID) && (request.ProfileRevisionID == "" || ValidID(request.ProfileRevisionID)) && request.PlanID == ""
	case "locked_plan":
		return ValidID(request.PlanID) && request.ProfileID == "" && request.ProfileRevisionID == ""
	default:
		return false
	}
}

func (s *Service) PrepareWorkspace(ctx context.Context, cmd Command, input WorkspacePrepareInput) (Operation, error) {
	if !input.valid() {
		return Operation{}, Invalid("Select a project and one matching workspace baseline, and provide a valid environment request.")
	}
	return mutate(ctx, s, cmd, "workspace.prepare", input, func(tx pgx.Tx, actor Actor) error {
		if input.SessionID == "" {
			return authorizeProjectWrite(ctx, tx, actor, input.ProjectID)
		}
		session, err := readSession(ctx, tx, actor, input.SessionID, true)
		if err != nil {
			return err
		}
		if err := authorizeProjectWrite(ctx, tx, actor, input.ProjectID); err != nil {
			return err
		}
		if session.State != "active" || !slices.Contains(session.ProjectIDs, input.ProjectID) {
			return conflicts("BINDING_CONFLICT", "The active session must already be bound to the selected project.")
		}
		return nil
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		var version int
		var state string
		if err := tx.QueryRow(ctx, `SELECT state,version FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, input.ProjectID).Scan(&state, &version); err != nil {
			return Operation{}, visibleError(err)
		}
		if state != "active" {
			return Operation{}, conflicts("INVALID_STATE", "Only an active project can prepare a workspace.")
		}
		w, err := s.prepareWorkspaceBaseline(ctx, tx, actor, input, version)
		if err != nil {
			return Operation{}, err
		}
		plan, err := s.pinPreparedWorkspacePlan(ctx, tx, actor, w, input)
		if err != nil {
			return Operation{}, err
		}
		if input.SessionID != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO session_workspaces(tenant_id,session_id,project_id,workspace_id)
				VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, actor.TenantID, input.SessionID, w.ProjectID, w.ID); err != nil {
				return Operation{}, err
			}
			if plan != nil {
				if err := bindSessionEnvironmentPlan(ctx, tx, actor, input.SessionID, w.ProjectID, *plan); err != nil {
					return Operation{}, err
				}
			}
		}
		return completedWorkspaceAction(ctx, tx, cmd, actor, w, "workspace.prepare")
	})
}

func (s *Service) prepareWorkspaceBaseline(ctx context.Context, tx pgx.Tx, actor Actor, input WorkspacePrepareInput, projectVersion int) (workspaceRecord, error) {
	name := input.Name
	if name == "" {
		name = "Workspace"
	}
	switch input.Mode {
	case "fork_project_revision":
		if input.Version != nil && *input.Version != projectVersion {
			return workspaceRecord{}, StaleVersion()
		}
		revision, err := readRevision(ctx, tx, actor.TenantID, input.ProjectID, input.BaseRevision)
		if err != nil {
			return workspaceRecord{}, err
		}
		files, err := projectFiles(ctx, tx, actor.TenantID, revision)
		if err != nil {
			return workspaceRecord{}, err
		}
		if err := s.verifyManifest(ctx, tx, actor.TenantID, input.ProjectID, files); err != nil {
			return workspaceRecord{}, gitArchiveError(err)
		}
		digest, err := contentDigest(files)
		if err != nil {
			return workspaceRecord{}, err
		}
		return insertWorkspace(ctx, tx, actor, input.ProjectID, revision.ID, name, files, digest, digest)
	case "fork_checkpoint":
		if input.WorkspaceID == "" {
			if err := tx.QueryRow(ctx, `SELECT c.workspace_id FROM workspace_checkpoints c JOIN workspaces w
				ON (c.tenant_id,c.project_id,c.workspace_id)=(w.tenant_id,w.project_id,w.id)
				WHERE c.tenant_id=$1 AND `+readPrivateWorkspace+` AND c.project_id=$3 AND c.id=$4`,
				actor.TenantID, actor.UserID, input.ProjectID, input.CheckpointID).Scan(&input.WorkspaceID); err != nil {
				return workspaceRecord{}, visibleError(err)
			}
		}
	}
	w, err := readWorkspace(ctx, tx, actor, input.WorkspaceID, true)
	if err != nil {
		return workspaceRecord{}, err
	}
	if w.ProjectID != input.ProjectID {
		return workspaceRecord{}, NotFound()
	}
	if input.Version != nil && *input.Version != w.Version {
		return workspaceRecord{}, StaleVersion()
	}
	if input.Mode == "fork_checkpoint" {
		return s.restoreWorkspaceCopy(ctx, tx, actor, w, input.CheckpointID, name)
	}
	busy, err := workspaceHasWriter(ctx, tx, actor, w)
	if err != nil {
		return workspaceRecord{}, err
	}
	if busy {
		active, err := activeSessionSandbox(ctx, tx, actor, input.SessionID, w)
		if err != nil {
			return workspaceRecord{}, err
		}
		if active == nil || input.Context != nil || input.Request != nil || input.PlanID != "" {
			return workspaceRecord{}, conflicts("WORKSPACE_BUSY", "Only the current session can reuse a workspace with an active writer.")
		}
	}
	return w, gitArchiveError(s.verifyManifest(ctx, tx, actor.TenantID, input.ProjectID, w.Files))
}

func (s *Service) pinPreparedWorkspacePlan(ctx context.Context, tx pgx.Tx, actor Actor, workspace workspaceRecord, input WorkspacePrepareInput) (*string, error) {
	if input.Context == nil && input.Request == nil && input.PlanID == "" {
		return nil, nil
	}
	intent, request := defaultEnvironmentContext(), EnvironmentRequest{Mode: "auto"}
	if input.Context != nil {
		intent = *input.Context
	}
	if input.Request != nil {
		request = *input.Request
	} else if input.PlanID != "" {
		request = EnvironmentRequest{Mode: "locked_plan", PlanID: input.PlanID}
	}
	if request.Mode == "locked_plan" && input.Context == nil {
		plan, err := readEnvironmentPlan(ctx, tx, actor, request.PlanID)
		if err != nil {
			return nil, err
		}
		intent = plan.Context
	}
	var target *testTarget
	if intent.TargetID != "" {
		selected, err := readTestTarget(ctx, tx, actor.TenantID, workspace.ProjectID, intent.TargetID)
		if err != nil {
			return nil, err
		}
		target = &selected
	}
	resolved, err := s.resolveEnvironment(ctx, tx, actor, environmentResolveInput{Project: workspace.ProjectID, Revision: workspace.BaseRevisionID,
		Context: intent, Request: request, Workspace: &workspace, BindLockedWorkspace: true, Target: target})
	if err != nil {
		return nil, err
	}
	if resolved.Plan == nil {
		if resolved.Resolution.Status == "needs_revalidation" {
			return nil, conflicts("PLAN_STALE", "The requested environment plan requires revalidation.")
		}
		return nil, conflicts("NEEDS_SELECTION", "Resolve an authorized environment for the selected workspace.")
	}
	if target != nil {
		plan, err := readEnvironmentPlan(ctx, tx, actor, resolved.Plan.ID)
		if err != nil {
			return nil, err
		}
		if _, err := s.validateExecutablePlan(ctx, tx, actor, plan, false); err != nil {
			return nil, err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE workspaces SET prepared_plan_id=$3,version=version+1,updated_at=now() WHERE tenant_id=$1 AND id=$2
		AND prepared_plan_id IS DISTINCT FROM $3`, actor.TenantID, workspace.ID, resolved.Plan.ID)
	return &resolved.Plan.ID, err
}

func completedWorkspaceAction(ctx context.Context, tx pgx.Tx, cmd Command, actor Actor, ws workspaceRecord, action string) (Operation, error) {
	var evidence *CheckpointEvidence
	if ws.LastCheckpointID != nil {
		checkpoint, err := readCheckpoint(ctx, tx, actor, ws, *ws.LastCheckpointID)
		if err != nil {
			return Operation{}, err
		}
		value, err := checkpointEvidence(ctx, tx, actor, checkpoint)
		if err != nil {
			return Operation{}, err
		}
		evidence = &value
	}
	op, err := scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o(tenant_id,id,user_id,key_id,project_id,resource_id,kind,request_id,payload,status,
		completed_at,result_checkpoint) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'{}','succeeded',now(),$9) RETURNING `+operationFields,
		actor.TenantID, NewID("op"), actor.UserID, actor.KeyID, ws.ProjectID, ws.ID, action, cmd.RequestID, evidence))
	if err != nil {
		return Operation{}, err
	}
	return op, record(ctx, tx, cmd, &ws.ProjectID, &op.ID, action, ws.ID, "succeeded")
}

func (s *Service) RestoreWorkspaceAction(ctx context.Context, cmd Command, id, checkpointID, mode string, version int) (Operation, error) {
	if !ValidID(id) || !ValidID(checkpointID) || (mode != "new_workspace" && mode != "replace_current") || version < 1 {
		return Operation{}, Invalid("A workspace, checkpoint, restore mode and fixed version are required.")
	}
	return mutate(ctx, s, cmd, "workspace.restore.tool", []any{id, checkpointID, mode, version}, func(tx pgx.Tx, actor Actor) error {
		if err := workspaceWrite(ctx, tx, actor, id); err != nil {
			return err
		}
		if mode == "replace_current" {
			w, err := readWorkspace(ctx, tx, actor, id, false)
			if err != nil {
				return err
			}
			return requireProjectOwnerGrant(ctx, tx, actor, w.ProjectID)
		}
		return nil
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		w, err := readWorkspace(ctx, tx, actor, id, true)
		if err != nil {
			return Operation{}, err
		}
		if w.Version != version {
			return Operation{}, StaleVersion()
		}
		if mode == "new_workspace" {
			w, err = s.restoreWorkspaceCopy(ctx, tx, actor, w, checkpointID, "Restored workspace")
		} else {
			w, err = s.replaceWorkspaceFromCheckpoint(ctx, tx, actor, w, checkpointID)
		}
		if err != nil {
			return Operation{}, err
		}
		return completedWorkspaceAction(ctx, tx, cmd, actor, w, "workspace.restore")
	})
}

func (s *Service) replaceWorkspaceFromCheckpoint(ctx context.Context, tx pgx.Tx, actor Actor, w workspaceRecord, checkpointID string) (workspaceRecord, error) {
	busy, err := workspaceHasWriter(ctx, tx, actor, w)
	if err != nil {
		return w, err
	}
	if busy {
		return w, conflicts("WORKSPACE_BUSY", "The workspace still has a writer or an unresolved Guest.")
	}
	if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, w.ID); err != nil {
		return w, err
	}
	checkpoint, err := readCheckpoint(ctx, tx, actor, w, checkpointID)
	if err != nil {
		return w, err
	}
	digest, err := contentDigest(checkpoint.Files)
	if err != nil || digest != checkpoint.ManifestDigest || checkpoint.BaseRevisionID != w.BaseRevisionID {
		return w, errors.Join(errSnapshotDigest, err)
	}
	if err := s.verifyManifest(ctx, tx, actor.TenantID, w.ProjectID, checkpoint.Files); err != nil {
		return w, gitArchiveError(err)
	}
	if digest != w.FileDigest || !sameWorkspaceGit(checkpoint.Git, w.Git) {
		if w.CheckpointGeneration == nil || *w.CheckpointGeneration != w.CurrentGeneration {
			if err := s.verifyManifest(ctx, tx, actor.TenantID, w.ProjectID, w.Files); err != nil {
				return w, gitArchiveError(err)
			}
			if _, err := saveCheckpoint(ctx, tx, actor, w, nil); err != nil {
				return w, err
			}
		}
		if err := tx.QueryRow(ctx, `UPDATE workspaces SET files=$3,file_digest=$4,generation=generation+1,version=version+1,updated_at=now()
			WHERE tenant_id=$1 AND id=$2 RETURNING generation,version`, actor.TenantID, w.ID, checkpoint.Files, digest).
			Scan(&w.CurrentGeneration, &w.Version); err != nil {
			return w, err
		}
		w.Files, w.FileDigest = checkpoint.Files, digest
		if err := assignRestoredGit(ctx, tx, actor, &w, checkpoint.Git); err != nil {
			return w, err
		}
	}
	if _, err := saveCheckpoint(ctx, tx, actor, w, nil); err != nil {
		return w, err
	}
	return readWorkspace(ctx, tx, actor, w.ID, false)
}

func workspaceHasWriter(ctx context.Context, tx pgx.Tx, actor Actor, w workspaceRecord) (bool, error) {
	if w.WriterID != nil || w.WriterLease == nil {
		return w.WriterID != nil, nil
	}
	var activeGuest bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM runtime_sandboxes WHERE tenant_id=$1 AND workspace_id=$2
		AND workspace_lease_id=$3 AND workspace_lease_epoch=$4 AND state NOT IN ('STOPPED','DELETED','KILLED'))`,
		actor.TenantID, w.ID, w.WriterLease, w.WriterEpoch).Scan(&activeGuest)
	return activeGuest, err
}
