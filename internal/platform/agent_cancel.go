package platform

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const agentCancelKind = "agent_task.cancel"

type agentCancelRequest struct {
	Task string `json:"task_id"`
}

func (s *Service) cancelAgentTask(ctx context.Context, cmd Command, a environmentArgs) (Operation, error) {
	id, version := a.text("task_id"), a.int("expected_version")
	if !ValidID(id) {
		return Operation{}, Invalid("An agent task ID is required.")
	}
	op, err := mutate(ctx, s, cmd, agentCancelKind, []any{id, version}, func(tx pgx.Tx, actor Actor) error {
		task, err := readAgentTask(ctx, tx, actor, id, false)
		if err != nil {
			return err
		}
		return authorizeProjectWrite(ctx, tx, actor, task.ProjectID)
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		task, err := readAgentTask(ctx, tx, actor, id, true)
		if err != nil {
			return Operation{}, err
		}
		if version != nil && task.Version != *version {
			return Operation{}, StaleVersion()
		}
		if task.CancelOperation != nil {
			current, err := scanOperation(tx.QueryRow(ctx, `SELECT `+operationFields+` FROM operations o WHERE tenant_id=$1 AND id=$2`,
				actor.TenantID, *task.CancelOperation))
			if err != nil || current.State != "failed" {
				return current, err
			}
			// An authorized retry reuses the same cancellation intent and child-operation keys.
			return scanOperation(tx.QueryRow(ctx, `UPDATE operations o SET status='pending',available_at=now(),attempt_count=0,
				version=version+1,completed_at=NULL,error_code=NULL,error_message=NULL,retryable=false
				WHERE tenant_id=$1 AND id=$2 RETURNING `+operationFields, actor.TenantID, current.ID))
		}
		if task.State == "succeeded" || task.State == "failed" || task.State == "cancelled" {
			return Operation{}, conflicts("INVALID_STATE", "This task already has a terminal outcome.")
		}
		op, err := scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o(tenant_id,id,user_id,key_id,project_id,resource_id,kind,request_id,payload,max_attempts)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,640) RETURNING `+operationFields,
			actor.TenantID, NewID("op"), actor.UserID, actor.KeyID, task.ProjectID, task.ID, agentCancelKind, cmd.RequestID, agentCancelRequest{Task: task.ID}))
		if err != nil {
			return Operation{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_tasks SET state='cancel_requested',cancellation_operation_id=$3,version=version+1
			WHERE tenant_id=$1 AND id=$2`, actor.TenantID, task.ID, op.ID); err != nil {
			return Operation{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_runs SET state='cancel_requested' WHERE tenant_id=$1 AND task_id=$2
			AND state IN ('pending','running','blocked')`, actor.TenantID, task.ID); err != nil {
			return Operation{}, err
		}
		return op, record(ctx, tx, cmd, &task.ProjectID, &op.ID, agentCancelKind, task.ID, "cancel_requested")
	})
	if err == nil && op.State == "pending" {
		// The worker may currently be inside one of these Guest executions.
		if dispatchErr := s.requestAgentChildCancellation(ctx, cmd, id, op.ID); dispatchErr != nil && ctx.Err() == nil {
			s.log.Error("agent cancellation dispatch will be retried", "operation_id", op.ID)
		}
	}
	return op, err
}

type agentChildOperation struct {
	id, kind, state string
}

func agentChildOperations(ctx context.Context, query queryRows, tenant, task string) ([]agentChildOperation, error) {
	rows, err := query.Query(ctx, `SELECT o.id,o.kind,o.status FROM agent_runs r
		JOIN runtime_sandboxes b ON b.tenant_id=r.tenant_id AND b.workspace_id=r.workspace_id
		JOIN operations o ON (o.tenant_id,o.id)=(b.tenant_id,b.active_operation_id)
		WHERE r.tenant_id=$1 AND r.task_id=$2 AND (
			o.status IN ('pending','running','cancel_requested')
			OR (o.status='failed' AND ((o.kind='sandbox.create' AND b.create_dispatched AND b.state NOT IN ('KILLED','DELETED'))
				OR (o.kind='sandbox.exec' AND o.error_code='EXECUTION_CANCELLATION_UNVERIFIED' AND b.state NOT IN ('KILLED','DELETED')))))`,
		tenant, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	step := []agentChildOperation{}
	for rows.Next() {
		var job agentChildOperation
		if err := rows.Scan(&job.id, &job.kind, &job.state); err != nil {
			return nil, err
		}
		step = append(step, job)
	}
	return step, rows.Err()
}

func (s *Service) requestAgentChildCancellation(ctx context.Context, cmd Command, task, operation string) error {
	children, err := agentChildOperations(ctx, s.pool, cmd.Actor.TenantID, task)
	if err != nil {
		return err
	}
	for _, child := range children {
		needsCancellation := child.state == "pending" || child.state == "running"
		if child.kind == "sandbox.create" && (needsCancellation || child.state == "failed") ||
			child.kind == "sandbox.exec" && needsCancellation {
			cmd.Key = operation + ":" + child.id
			if _, err := s.ChangeOperation(ctx, cmd, child.id, nil, false); err != nil {
				var problem *Error
				if !errors.As(err, &problem) || problem.Code != "INVALID_STATE" {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Service) progressAgentCancellation(ctx context.Context, job *claim) error {
	var request agentCancelRequest
	if err := json.Unmarshal(job.Payload, &request); err != nil || !ValidID(request.Task) || job.ProjectID == nil {
		return Invalid("The stored task cancellation request is invalid.")
	}
	if err := s.requestAgentChildCancellation(ctx, job.Command, request.Task, job.ID); err != nil {
		return err
	}
	return s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		if state == "cancel_requested" {
			return finishOperation(ctx, tx, job, "cancelled", nil, 0)
		}
		actor, err := currentActor(ctx, tx, job.Command.Actor)
		if err != nil {
			return err
		}
		if err := authorizeProjectWrite(ctx, tx, actor, *job.ProjectID); err != nil {
			return err
		}
		task, err := readAgentTask(ctx, tx, actor, request.Task, true)
		if err != nil {
			return err
		}
		if task.CancelOperation == nil || *task.CancelOperation != job.ID || task.State != "cancel_requested" {
			return StaleVersion()
		}
		children, err := agentChildOperations(ctx, tx, actor.TenantID, task.ID)
		if err != nil {
			return err
		}
		if len(children) > 0 {
			return finishOperation(ctx, tx, job, "pending", nil, time.Second)
		}
		capturePending := false
		for _, id := range task.Workspaces {
			queued, err := s.requestCancelledGuestCheckpoint(ctx, tx, job, actor, id)
			if err != nil {
				return err
			}
			capturePending = capturePending || queued
		}
		if capturePending {
			return finishOperation(ctx, tx, job, "pending", nil, time.Second)
		}
		for _, id := range task.Workspaces {
			if err := s.retainCancelledWorkspace(ctx, tx, actor, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_runs r SET state='cancelled',result_checkpoint_id=w.last_checkpoint_id
			FROM workspaces w WHERE r.tenant_id=$1 AND r.task_id=$2 AND r.state='cancel_requested'
			AND (w.tenant_id,w.id)=(r.tenant_id,r.workspace_id)`, actor.TenantID, task.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE agent_tasks SET state='cancelled',version=version+1
			WHERE tenant_id=$1 AND id=$2`, actor.TenantID, task.ID); err != nil {
			return err
		}
		return finishOperation(ctx, tx, job, "succeeded", nil, 0)
	})
}

func (s *Service) requestCancelledGuestCheckpoint(ctx context.Context, tx pgx.Tx, job *claim, actor Actor, id string) (bool, error) {
	w, err := readWorkspace(ctx, tx, actor, id, false)
	if err != nil {
		return false, err
	}
	box, err := workspaceSandbox(ctx, tx, actor, w)
	if err != nil || box == nil {
		return false, err
	}
	var attempted bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM operations WHERE tenant_id=$1 AND resource_id=$2 AND kind=$3
		AND payload->'checkpoint'->>'cancellation_operation_id'=$4)`,
		actor.TenantID, box.ID, guestCheckpointOperation, job.ID).Scan(&attempted); err != nil || attempted {
		return false, err
	}
	input := guestCheckpointRequest{IncludeNew: true, CancellationID: job.ID}
	if _, err := s.enqueueGuestCheckpoint(ctx, tx, job.Command, actor, *box, input); err != nil {
		var problem *Error
		if !errors.As(err, &problem) {
			return false, err
		}
		return false, record(ctx, tx, job.Command, job.ProjectID, &job.ID, "agent_task.checkpoint", id, problem.Code)
	}
	return true, nil
}

func (s *Service) retainCancelledWorkspace(ctx context.Context, tx pgx.Tx, actor Actor, id string) error {
	w, err := readWorkspace(ctx, tx, actor, id, true)
	if err != nil {
		return err
	}
	if w.LastCheckpointID != nil && w.CheckpointGeneration != nil && *w.CheckpointGeneration == w.CurrentGeneration {
		return nil
	}
	if w.WriterID != nil {
		// A Guest-specific writer must retain its fence until Runtime reconciles the VM.
		var guestOwns bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM runtime_sandboxes WHERE tenant_id=$1 AND workspace_id=$2
			AND workspace_lease_id=$3 AND workspace_lease_epoch=$4 AND state NOT IN ('KILLED','DELETED'))`,
			actor.TenantID, id, w.WriterLease, w.WriterEpoch).Scan(&guestOwns); err != nil {
			return err
		}
		if guestOwns {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE workspaces SET writer_id=NULL,writer_lease_id=NULL,writer_expires_at=NULL,version=version+1
			WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id); err != nil {
			return err
		}
		w, err = readWorkspace(ctx, tx, actor, id, false)
		if err != nil {
			return err
		}
	}
	if err := s.verifyManifest(ctx, tx, actor.TenantID, w.ProjectID, w.Files); err != nil {
		return err
	}
	_, err = saveCheckpoint(ctx, tx, actor, w, nil)
	return err
}
