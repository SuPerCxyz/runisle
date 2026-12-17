package platform

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

type AgentRunFinish struct {
	State      string `json:"state"`
	Summary    string `json:"result_summary"`
	Checkpoint string `json:"checkpoint_id,omitempty"`
}

func (s *Service) FinishAgentRun(ctx context.Context, cmd Command, id string, version int, input AgentRunFinish) (AgentRun, error) {
	if !ValidID(id) || version < 1 || (input.State != "succeeded" && input.State != "failed") ||
		!validName(strings.TrimSpace(input.Summary), 16384) || (input.Checkpoint != "" && !ValidID(input.Checkpoint)) {
		return AgentRun{}, Invalid("A run outcome, summary and fixed task version are required.")
	}
	return mutate(ctx, s, cmd, "agent_run.finish", []any{id, version, input}, agentRunWrite(ctx, id),
		func(tx pgx.Tx, actor Actor) (AgentRun, error) {
			run, task, err := loadRunMutation(ctx, tx, actor, id, version)
			if err != nil {
				return AgentRun{}, err
			}
			if task.State == "cancel_requested" || run.State == "cancelled" || run.State == "failed" || run.State == "succeeded" {
				return AgentRun{}, conflicts("INVALID_STATE", "The run already has a terminal outcome or a cancellation request.")
			}
			busy, err := runHasGuestWork(ctx, tx, actor.TenantID, run.WorkspaceID)
			if err != nil {
				return AgentRun{}, err
			}
			if busy {
				return AgentRun{}, conflicts("WORKSPACE_BUSY", "The run still has a pending or unconfirmed Guest operation.")
			}
			checkpoint, err := s.finishRunCheckpoint(ctx, tx, actor, run, input)
			if err != nil {
				return AgentRun{}, err
			}
			if _, err := tx.Exec(ctx, `UPDATE agent_runs SET state=$3,result_summary=$4,result_checkpoint_id=$5
				WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id, input.State, input.Summary, checkpoint); err != nil {
				return AgentRun{}, err
			}
			if err := refreshAgentTaskState(ctx, tx, actor.TenantID, task.ID, true); err != nil {
				return AgentRun{}, err
			}
			result, err := readAgentRun(ctx, tx, actor, id)
			if err != nil {
				return AgentRun{}, err
			}
			return result.AgentRun, record(ctx, tx, cmd, &run.Project, nil, "agent_run.finish", run.ID, input.State)
		})
}

func (s *Service) finishRunCheckpoint(ctx context.Context, tx pgx.Tx, actor Actor, run agentRun, input AgentRunFinish) (*string, error) {
	w, err := readWorkspace(ctx, tx, actor, run.WorkspaceID, true)
	if err != nil {
		return nil, err
	}
	if input.State == "failed" && input.Checkpoint == "" {
		if err := s.retainCancelledWorkspace(ctx, tx, actor, run.WorkspaceID); err != nil {
			return nil, err
		}
		current, err := readWorkspace(ctx, tx, actor, run.WorkspaceID, false)
		return current.LastCheckpointID, err
	}
	if input.Checkpoint == "" || w.LastCheckpointID == nil || *w.LastCheckpointID != input.Checkpoint ||
		w.CheckpointGeneration == nil || w.CurrentGeneration != *w.CheckpointGeneration {
		return nil, conflicts("NEEDS_CHECKPOINT", "Save the current run workspace before recording the result.")
	}
	cp, err := readCheckpoint(ctx, tx, actor, w, input.Checkpoint)
	if err != nil {
		return nil, err
	}
	if err := s.verifyManifest(ctx, tx, actor.TenantID, run.Project, cp.Files); err != nil {
		return nil, err
	}
	if input.State == "succeeded" {
		var lastSuccess bool
		err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT e.state='exited' AND e.exit_code=0 AND o.completed_at<= $3
			FROM runtime_executions e JOIN runtime_sandboxes b ON (b.tenant_id,b.id)=(e.tenant_id,e.sandbox_id)
			JOIN operations o ON (o.tenant_id,o.id)=(e.tenant_id,e.operation_id)
			WHERE b.tenant_id=$1 AND b.workspace_id=$2 ORDER BY o.created_at DESC,o.id DESC LIMIT 1),FALSE)`,
			actor.TenantID, run.WorkspaceID, cp.CreatedAt).Scan(&lastSuccess)
		if err != nil {
			return nil, err
		}
		if !lastSuccess {
			return nil, conflicts("RUN_EVIDENCE_REQUIRED", "A successful final Guest step and its subsequent checkpoint are required.")
		}
	}
	return &cp.ID, nil
}

func agentRunWrite(ctx context.Context, id string) func(pgx.Tx, Actor) error {
	return func(tx pgx.Tx, actor Actor) error {
		run, err := readAgentRun(ctx, tx, actor, id)
		if err != nil {
			return err
		}
		return authorizeProjectWrite(ctx, tx, actor, run.Project)
	}
}

func loadRunMutation(ctx context.Context, tx pgx.Tx, actor Actor, id string, expected int) (agentRun, agentTask, error) {
	run, err := readAgentRun(ctx, tx, actor, id)
	if err != nil {
		return agentRun{}, agentTask{}, err
	}
	task, err := readAgentTask(ctx, tx, actor, run.TaskID, true)
	if err != nil {
		return agentRun{}, agentTask{}, err
	}
	if task.Version != expected {
		return agentRun{}, agentTask{}, StaleVersion()
	}
	var eligible bool
	if err := tx.QueryRow(ctx, `SELECT `+latestAgentRun+` FROM agent_runs r WHERE r.tenant_id=$1 AND r.id=$2`, actor.TenantID, id).Scan(&eligible); err != nil {
		return agentRun{}, agentTask{}, err
	}
	if !eligible {
		return agentRun{}, agentTask{}, conflicts("STALE_VERSION", "The run already has a newer attempt.")
	}
	return run, task, nil
}

func runHasGuestWork(ctx context.Context, query queryRow, tenant, workspace string) (bool, error) {
	var busy bool
	err := query.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM runtime_sandboxes b JOIN operations o
		ON (b.tenant_id,b.active_operation_id)=(o.tenant_id,o.id)
		WHERE b.tenant_id=$1 AND b.workspace_id=$2 AND (o.status IN ('pending','running','cancel_requested') OR
			(b.state NOT IN ('KILLED','DELETED') AND (o.error_code='EXECUTION_CANCELLATION_UNVERIFIED'
			OR o.status='failed' AND o.kind='sandbox.create' AND b.create_dispatched))))`,
		tenant, workspace).Scan(&busy)
	return busy, err
}

func (s *Service) RetryAgentRun(ctx context.Context, cmd Command, id string, version int) (AgentRun, error) {
	if !ValidID(id) || version < 1 {
		return AgentRun{}, Invalid("An agent run and fixed task version are required.")
	}
	return mutate(ctx, s, cmd, "agent_run.retry", []any{id, version}, agentRunWrite(ctx, id),
		func(tx pgx.Tx, actor Actor) (AgentRun, error) {
			run, task, err := loadRunMutation(ctx, tx, actor, id, version)
			if err != nil {
				return AgentRun{}, err
			}
			if task.State == "cancel_requested" || (run.State != "failed" && run.State != "cancelled") ||
				run.Checkpoint == nil || len(task.Runs) >= 100 {
				return AgentRun{}, conflicts("INVALID_STATE", "Retry requires a failed or cancelled run with a retained checkpoint.")
			}
			old, err := readWorkspace(ctx, tx, actor, run.WorkspaceID, true)
			if err != nil {
				return AgentRun{}, err
			}
			checkpoint, err := readCheckpoint(ctx, tx, actor, old, *run.Checkpoint)
			if err != nil {
				return AgentRun{}, err
			}
			digest, err := contentDigest(checkpoint.Files)
			if err != nil || digest != checkpoint.ManifestDigest {
				return AgentRun{}, errSnapshotDigest
			}
			if err := s.verifyManifest(ctx, tx, actor.TenantID, run.Project, checkpoint.Files); err != nil {
				return AgentRun{}, err
			}
			old.Files, old.FileDigest = checkpoint.Files, checkpoint.ManifestDigest
			prepared, err := s.prepareAgentRun(ctx, tx, actor, task, old, run.Position, run.Attempt+1)
			if err != nil {
				return AgentRun{}, err
			}
			if _, err := tx.Exec(ctx, `UPDATE agent_tasks SET cancellation_operation_id=NULL WHERE tenant_id=$1 AND id=$2`,
				actor.TenantID, task.ID); err != nil {
				return AgentRun{}, err
			}
			if err := refreshAgentTaskState(ctx, tx, actor.TenantID, task.ID, true); err != nil {
				return AgentRun{}, err
			}
			return prepared.AgentRun, record(ctx, tx, cmd, &run.Project, nil, "agent_run.retry", prepared.ID, prepared.State)
		})
}
