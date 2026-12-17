package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

type OperationView struct {
	ID           string              `json:"operation_id"`
	State        string              `json:"state"`
	StatusURI    string              `json:"status_uri"`
	ResourceID   *string             `json:"resource_id,omitempty"`
	Progress     int                 `json:"progress_percent"`
	CreatedAt    time.Time           `json:"created_at"`
	CompletedAt  *time.Time          `json:"completed_at"`
	ErrorCode    *string             `json:"error_code"`
	ErrorMessage *string             `json:"error_message"`
	SourceImport *SourceImportResult `json:"result_source_import,omitempty"`
	Checkpoint   *CheckpointEvidence `json:"result_checkpoint,omitempty"`
}

type Operation struct {
	OperationView
	ObservedMountState string `json:"observed_mount_state,omitempty"`
	Version            int    `json:"version"`
}

type archiveRequest struct {
	Version int `json:"expected_version"`
}

const operationFields = `o.id,o.status,COALESCE(o.resource_id,o.project_id),o.created_at,o.completed_at,o.error_code,o.error_message,o.version,o.result_source_import,o.result_checkpoint,coalesce(o.payload->>'observed_mount_state','')`

const readOperationPermission = `(o.kind<>'image.build' OR $3::text='admin') AND (o.user_id=$2 OR $3::text='admin') AND (o.project_id IS NULL OR (o.kind='project.delete' AND $3::text='admin') OR EXISTS (
	SELECT 1 FROM projects p WHERE p.tenant_id=o.tenant_id AND p.id=o.project_id AND ` + readProjectPermission + `))`

func scanOperation(row pgx.Row) (Operation, error) {
	var op Operation
	err := row.Scan(&op.ID, &op.State, &op.ResourceID, &op.CreatedAt, &op.CompletedAt, &op.ErrorCode, &op.ErrorMessage, &op.Version, &op.SourceImport, &op.Checkpoint, &op.ObservedMountState)
	if err != nil {
		return Operation{}, visibleError(err)
	}
	op.StatusURI = "urn:runisle:operation:" + op.ID
	if op.State == "succeeded" {
		op.Progress = 100
	}
	return op, nil
}

func (s *Service) ArchiveProject(ctx context.Context, cmd Command, id string, expectedVersion int) (Operation, error) {
	if !ValidID(id) {
		return Operation{}, Invalid("Invalid project ID.")
	}
	return mutate(ctx, s, cmd, "project.archive", []any{id, expectedVersion}, func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, id)
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		var version int
		var state string
		if err := tx.QueryRow(ctx, `SELECT version,state FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id).Scan(&version, &state); err != nil {
			return Operation{}, err
		}
		if version != expectedVersion {
			return Operation{}, StaleVersion()
		}
		if state != "active" {
			return Operation{}, conflicts("INVALID_STATE", "Only an active project can be archived.")
		}
		op, err := scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o (tenant_id,id,user_id,key_id,project_id,kind,request_id,payload)
			VALUES($1,$2,$3,$4,$5,'project.archive',$6,$7) RETURNING `+operationFields,
			actor.TenantID, NewID("op"), actor.UserID, actor.KeyID, id, cmd.RequestID, archiveRequest{Version: expectedVersion}))
		if err != nil {
			return Operation{}, err
		}
		return op, record(ctx, tx, cmd, &id, &op.ID, "operation.accepted", op.ID, op.State)
	})
}

func (s *Service) GetOperation(ctx context.Context, actor Actor, id string) (Operation, error) {
	return s.getOperation(ctx, actor, id, false)
}

func (s *Service) GetSandboxOperation(ctx context.Context, actor Actor, id string) (Operation, error) {
	return s.getOperation(ctx, actor, id, true)
}

func (s *Service) getOperation(ctx context.Context, actor Actor, id string, sandboxOnly bool) (Operation, error) {
	if !ValidID(id) {
		return Operation{}, Invalid("Invalid operation ID.")
	}
	return scanOperation(s.pool.QueryRow(ctx, `SELECT `+operationFields+` FROM operations o
		WHERE o.tenant_id=$1 AND o.id=$4 AND (NOT $5::boolean OR o.kind LIKE 'sandbox.%') AND `+readOperationPermission,
		actor.TenantID, actor.UserID, actor.Role, id, sandboxOnly))
}

// A console may control infrastructure work, including template builds.
// Development commands and test-owned operations retain their own APIs.
func resourceOperation(kind string) bool {
	if volumeOperation(kind) {
		return true
	}
	switch kind {
	case imageBuildOperation, "sandbox.create", "sandbox.kill", "sandbox.destroy", "sandbox.pause", "sandbox.resume", "sandbox.reconcile",
		sandboxStart, sandboxStop, sandboxReboot, nativeHibernateOperation, nativeRestoreOperation, nativeExplicitRestoreOperation, nativeCaptureOperation,
		e2bHibernateOperation, e2bResumeOperation, e2bPolicyOperation, guestCheckpointOperation:
		return true
	}
	return false
}

func (s *Service) ChangeOperation(ctx context.Context, cmd Command, id string, expectedVersion *int, retry bool) (Operation, error) {
	if !ValidID(id) {
		return Operation{}, Invalid("Invalid operation ID.")
	}
	action := "operation.cancel"
	if retry {
		action = "operation.retry"
	}
	// Authorization also applies to idempotent replay. Hold the operation
	// through authorization and settlement, in the same order as workers.
	var state, kind string
	var epoch int64
	var version int
	var retryable, dispatched bool
	var project, resource, parentTest *string
	return mutate(ctx, s, cmd, action, []any{id, expectedVersion}, func(tx pgx.Tx, actor Actor) error {
		if actor.Role == "viewer" {
			return Forbidden()
		}
		err := tx.QueryRow(ctx, `SELECT o.status,o.kind,o.epoch,o.version,o.retryable,o.project_id,o.resource_id,o.parent_test_operation_id,o.provider_dispatched
			FROM operations o WHERE o.tenant_id=$1 AND o.id=$4 AND `+readOperationPermission+` FOR UPDATE OF o`,
			actor.TenantID, actor.UserID, actor.Role, id).Scan(&state, &kind, &epoch, &version, &retryable, &project, &resource, &parentTest, &dispatched)
		if err != nil {
			return visibleError(err)
		}
		if (cmd.Console || strings.HasPrefix(actor.KeyID, "web_")) && (!resourceOperation(kind) || parentTest != nil) {
			return Forbidden()
		}
		if volumeOperation(kind) {
			if resource == nil {
				return NotFound()
			}
			return authorizeVolume(ctx, tx, actor, *resource, kind == "volume.delete")
		}
		if kind == imageBuildOperation || kind == repositoryPushAction || kind == deleteProjectAction || kind == sandboxExpireOperation ||
			runtimeTermination(kind) || kind == nativeExplicitRestoreOperation || kind == deleteFileOperation {
			if err := requireAdmin(tx, actor); err != nil {
				return err
			}
		}
		if project != nil && kind != deleteProjectAction {
			if err := authorizeProjectWrite(ctx, tx, actor, *project); err != nil {
				return err
			}
		}
		_, err = currentActor(ctx, tx, actor)
		return err
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		// Retry resets attempt_count, but epoch is monotonic. A pending
		// retry may already have caused a side effect in an earlier epoch.
		if kind == imageBuildOperation && retry {
			return Operation{}, conflicts("BUILD_RESTART_REQUIRED", "Start a new image build with the approved recipe and a fresh idempotency key.")
		}
		if parentTest != nil || kind == "test.run" {
			return Operation{}, conflicts("TEST_RUN_MANAGED", "Use the TestRun endpoints to change this operation.")
		}
		if kind == repositoryPushAction {
			if retry {
				return Operation{}, Forbidden()
			}
			if epoch > 0 {
				return Operation{}, conflicts("INVALID_STATE", "Push can only be cancelled before the worker starts.")
			}
		}
		if kind == deleteProjectAction && retry {
			return Operation{}, Forbidden()
		}
		if kind == sandboxExpireOperation && !retry {
			return Operation{}, conflicts("INVALID_STATE", "The scheduled lifecycle operation cannot be cancelled.")
		}
		if expectedVersion != nil && version != *expectedVersion {
			return Operation{}, StaleVersion()
		}
		if (kind == agentCancelKind || kind == ptyCloseOperation || kind == debugStopOperation) && !retry {
			return Operation{}, conflicts("INVALID_STATE", "A requested task cancellation must be allowed to finish.")
		}
		if volumeOperation(kind) && !retry && (dispatched || state == "running") {
			return Operation{}, conflicts("INVALID_STATE", "A running or previously dispatched disk operation cannot be cancelled.")
		}
		if powerOperation(kind) && !retry && epoch > 0 {
			return Operation{}, conflicts("INVALID_STATE", "Power transitions can only be cancelled before the worker starts.")
		}
		// A lost worker acknowledgment may already represent a real Guest deletion.
		// Once a lease has been claimed only replay of that exact receipt is safe.
		if kind == deleteFileOperation && !retry && epoch > 0 {
			return Operation{}, conflicts("INVALID_STATE", "File deletion can only be cancelled before the worker starts.")
		}
		var op Operation
		var err error
		switch {
		case retry && state == "failed" && retryable:
			next := "pending"
			if kind == "sandbox.create" && resource != nil {
				var desired string
				if err := tx.QueryRow(ctx, `SELECT desired_state FROM runtime_sandboxes WHERE tenant_id=$1 AND id=$2 AND active_operation_id=$3`,
					actor.TenantID, *resource, id).Scan(&desired); err != nil {
					return Operation{}, visibleError(err)
				}
				if desired == "KILLED" {
					next = "cancel_requested"
				}
			}
			op, err = scanOperation(tx.QueryRow(ctx, `UPDATE operations o SET status=$3,available_at=now(),attempt_count=0,
				version=version+1,completed_at=NULL,error_code=NULL,error_message=NULL,retryable=false
				WHERE tenant_id=$1 AND id=$2 RETURNING `+operationFields, actor.TenantID, id, next))
		case !retry && (state == "pending" || state == "running"):
			next := "cancel_requested"
			if state == "pending" && kind != "sandbox.create" && (!isRuntimeOperation(kind) || epoch == 0) {
				next = "cancelled"
			}
			op, err = scanOperation(tx.QueryRow(ctx, `UPDATE operations o SET status=$3,version=version+1,
				completed_at=CASE WHEN $3='cancelled' THEN now() ELSE NULL END
				WHERE tenant_id=$1 AND id=$2 RETURNING `+operationFields, actor.TenantID, id, next))
		case !retry && kind == "sandbox.create" && state == "failed" && resource != nil:
			var eligible bool
			err = tx.QueryRow(ctx, `SELECT create_dispatched AND termination_accepted_at IS NULL FROM runtime_sandboxes
				WHERE tenant_id=$1 AND id=$2 AND active_operation_id=$3 FOR NO KEY UPDATE`, actor.TenantID, *resource, id).Scan(&eligible)
			if err != nil {
				return Operation{}, visibleError(err)
			}
			if !eligible {
				return Operation{}, conflicts("INVALID_STATE", "The sandbox does not have a dispatched creation to cancel.")
			}
			op, err = scanOperation(tx.QueryRow(ctx, `UPDATE operations o SET status='cancel_requested',attempt_count=0,available_at=now(),
				version=version+1,completed_at=NULL,error_code=NULL,error_message=NULL,retryable=false
				WHERE tenant_id=$1 AND id=$2 RETURNING `+operationFields, actor.TenantID, id))
		case !retry && (state == "cancel_requested" || state == "cancelled"):
			return scanOperation(tx.QueryRow(ctx, `SELECT `+operationFields+` FROM operations o WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id))
		default:
			return Operation{}, conflicts("INVALID_STATE", "The operation cannot make the requested transition.")
		}
		if err != nil {
			return Operation{}, err
		}
		if kind == imageBuildOperation && op.State == "cancelled" {
			if err := changeImageBuildStage(ctx, tx, &claim{ID: id, Command: cmd}, "cancelled"); err != nil {
				return Operation{}, err
			}
		}
		if volumeOperation(kind) && op.State == "cancelled" {
			if err := settleVolumeFailure(ctx, tx, actor.TenantID, id); err != nil {
				return Operation{}, err
			}
		}
		if kind == repositoryPushAction && op.State == "cancelled" {
			tag, err := tx.Exec(ctx, `UPDATE repository_pushes SET state='cancelled',completed_at=clock_timestamp()
    WHERE tenant_id=$1 AND operation_id=$2 AND state='queued'`, actor.TenantID, id)
			if err != nil {
				return Operation{}, err
			}
			if tag.RowsAffected() != 1 {
				return Operation{}, StaleVersion()
			}
		}
		if kind == "sandbox.create" && op.State == "cancel_requested" {
			if _, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET desired_state='KILLED',guest_agent_ready=false,
				version=version+1 WHERE tenant_id=$1 AND id=$2 AND active_operation_id=$3`, actor.TenantID, resource, id); err != nil {
				return Operation{}, err
			}
		}
		return op, record(ctx, tx, cmd, project, &op.ID, action, op.ID, op.State)
	})
}

type claim struct {
	ID          string
	ProjectID   *string
	Command     Command
	Kind        string
	Payload     json.RawMessage
	Epoch       int64
	Attempts    int
	MaxAttempts int
	Worker      string
	ParentTest  *string
	LeaseUntil  time.Time
}

const operationLease = 20 * time.Second

var errLeaseLost = errors.New("operation lease lost")

func (s *Service) claimOperation(ctx context.Context, worker string, lease time.Duration) (*claim, error) {
	return s.claimOperationQueue(ctx, worker, lease, false)
}

func (s *Service) claimOperationQueue(ctx context.Context, worker string, lease time.Duration, tests bool) (*claim, error) {
	if tests {
		return s.claimOperationKind(ctx, worker, lease, "test.run")
	}
	return s.claimOperationKind(ctx, worker, lease, "")
}

func (s *Service) claimOperationKind(ctx context.Context, worker string, lease time.Duration, kind string) (*claim, error) {
	return s.claimOperationSelection(ctx, worker, lease, kind, false)
}

func (s *Service) claimOperationSelection(ctx context.Context, worker string, lease time.Duration, kind string, testChildOnly bool) (*claim, error) {
	return s.claimOperationCandidates(ctx, worker, lease, kind, testChildOnly, "")
}

func (s *Service) claimFilteredOperation(ctx context.Context, worker string, lease time.Duration, kind, deadlineLane string) (*claim, error) {
	return s.claimOperationCandidates(ctx, worker, lease, kind, false, deadlineLane)
}

func (s *Service) claimOperationCandidates(ctx context.Context, worker string, lease time.Duration, kind string, testChildOnly bool, deadlineLane string) (*claim, error) {
	bindings := s.runtimeBindings()
	tenants, instances, identities := make([]string, len(bindings)), make([]string, len(bindings)), make([]string, len(bindings))
	for i, binding := range bindings {
		tenants[i], instances[i], identities[i] = binding.TenantID, binding.InstanceID, binding.Provider.Fingerprint()
	}
	if kind == imageBuildOperation {
		// Image workers own exact tenant, recipe and digest tuples. Having
		// access to another runtime of the same tenant is insufficient.
		tenants, instances, identities = nil, nil, nil
		for _, slot := range s.imageBuilders {
			tenants = append(tenants, slot.Recipe.Tenant)
			instances = append(instances, slot.Recipe.ID)
			identities = append(identities, slot.digest)
		}
	}
	var claimed *claim
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		var job claim
		var state string
		actor := &job.Command.Actor
		err := tx.QueryRow(ctx, `SELECT id,tenant_id,user_id,key_id,project_id,kind,request_id,payload,epoch,attempt_count,max_attempts,status,parent_test_operation_id
			FROM operations o WHERE (o.kind NOT LIKE 'sandbox.%' OR EXISTS (
				SELECT 1 FROM runtime_sandboxes b JOIN unnest($1::text[],$3::text[],$4::text[]) AS r(tenant_id,instance_id,identity)
				ON (r.tenant_id,r.instance_id,r.identity)=(b.tenant_id,b.runtime_instance_id,b.provider_identity)
				WHERE b.tenant_id=o.tenant_id AND b.id=o.payload->>'sandbox_id'))
			AND (o.kind NOT LIKE 'volume.%' OR EXISTS(SELECT 1 FROM volumes v JOIN unnest($1::text[],$3::text[],$4::text[]) AS r(tenant_id,instance_id,identity)
				ON (r.tenant_id,r.instance_id,r.identity)=(v.tenant_id,v.host_id,v.host_identity) WHERE v.tenant_id=o.tenant_id AND v.id=o.resource_id))
			AND (o.kind<>'repository.push' OR concat_ws('/',o.tenant_id,o.user_id,o.project_id,o.resource_id)=ANY($7::text[]))
   AND (($2='' AND o.kind NOT IN ('test.run','sandbox.expire','image.build')) OR
				(o.kind=$2 AND (o.kind='repository.push' OR o.tenant_id=ANY($1::text[]))))
			AND (o.kind<>'image.build' OR EXISTS (
				SELECT 1 FROM unnest($1::text[],$3::text[],$4::text[]) AS r(tenant_id,recipe,digest)
				WHERE (r.tenant_id,r.recipe,r.digest)=(o.tenant_id,o.payload->>'recipe_artifact_id',o.payload->>'recipe_sha256')))
			AND (NOT $5::boolean OR (o.kind LIKE 'sandbox.%' AND o.parent_test_operation_id IS NOT NULL))
			AND ($6::text='' OR ($6='idle')=(coalesce(o.payload#>>'{expiry,reason}','')='idle_timeout_seconds')) AND (
			(status='pending' AND available_at<=now()) OR
			(status='running' AND lease_until<=now()) OR
			(status='cancel_requested' AND available_at<=now() AND (lease_until IS NULL OR lease_until<=now())))
			ORDER BY CASE o.payload#>>'{expiry,reason}' WHEN 'max_runtime_seconds' THEN 1 ELSE 0 END,
				available_at,created_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`, tenants, kind, instances, identities, testChildOnly, deadlineLane, s.repositoryPushWorkerKeys()).
			Scan(&job.ID, &actor.TenantID, &actor.UserID, &actor.KeyID, &job.ProjectID, &job.Kind, &job.Command.RequestID,
				&job.Payload, &job.Epoch, &job.Attempts, &job.MaxAttempts, &state, &job.ParentTest)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if job.Kind == sandboxExpireOperation {
			job.Command.auditActor = sandboxExpiryActor
		}
		if state == "running" || state == "cancel_requested" {
			if _, err := tx.Exec(ctx, `UPDATE operation_attempts SET outcome='lease_expired',finished_at=now()
				WHERE tenant_id=$1 AND operation_id=$2 AND epoch=$3 AND outcome IS NULL`, actor.TenantID, job.ID, job.Epoch); err != nil {
				return err
			}
		}
		runtimeJob := isRuntimeOperation(job.Kind) || job.Kind == "test.run" || job.Kind == imageBuildOperation
		maxClaims := job.MaxAttempts
		if job.Kind == "test.run" || job.Kind == imageBuildOperation {
			// One final lease is reserved for settling resources after normal claims expire.
			maxClaims++
		}
		if (state == "cancel_requested" && !runtimeJob) || job.Attempts >= maxClaims {
			next, code := "failed", "LEASE_EXPIRED"
			if state == "cancel_requested" && !runtimeJob {
				next, code = "cancelled", ""
			}
			if job.Kind == imageBuildOperation {
				unconfirmed, err := failExhaustedImageBuild(ctx, tx, &job)
				if err != nil {
					return err
				}
				if unconfirmed {
					code = "BUILD_CLEANUP_UNKNOWN"
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE operations SET status=$3,version=version+1,lease_holder=NULL,lease_until=NULL,completed_at=now(),
				error_code=NULLIF($4,''),error_message=CASE WHEN $4='' THEN NULL WHEN $4='BUILD_CLEANUP_UNKNOWN' THEN 'Check the isolated build slot before retrying.' ELSE 'Worker lease expired.' END,
				retryable=($4<>'' AND kind NOT IN ('test.run','image.build'))
				WHERE tenant_id=$1 AND id=$2`, actor.TenantID, job.ID, next, code); err != nil {
				return err
			}
			if job.Kind == repositoryPushAction {
				if err := exhaustRepositoryPush(ctx, tx, &job); err != nil {
					return err
				}
			}
			if job.Kind == "test.run" {
				if err := failExhaustedTestRun(ctx, tx, &job); err != nil {
					return err
				}
			}
			if volumeOperation(job.Kind) {
				var dispatched bool
				if err := tx.QueryRow(ctx, `SELECT provider_dispatched FROM operations WHERE tenant_id=$1 AND id=$2`, actor.TenantID, job.ID).Scan(&dispatched); err != nil {
					return err
				}
				if dispatched {
					_, err := tx.Exec(ctx, `UPDATE volumes SET state='uncertain' WHERE tenant_id=$1 AND operation_id=$2 AND id=(SELECT resource_id FROM operations WHERE tenant_id=$1 AND id=$2)`, actor.TenantID, job.ID)
					if err != nil {
						return err
					}
				} else if next == "cancelled" {
					if err := settleVolumeFailure(ctx, tx, actor.TenantID, job.ID); err != nil {
						return err
					}
				}
			}
			if job.Kind == "sandbox.create" && state == "cancel_requested" {
				if _, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET state=CASE WHEN create_dispatched THEN 'UNKNOWN' ELSE 'FAILED' END,
					desired_state='KILLED',guest_agent_ready=false,version=version+1 WHERE tenant_id=$1 AND active_operation_id=$2`,
					actor.TenantID, job.ID); err != nil {
					return err
				}
			}
			if job.Kind == sandboxExpireOperation {
				if _, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET state='UNKNOWN',guest_agent_ready=false,version=version+1
					WHERE tenant_id=$1 AND active_operation_id=$2`, actor.TenantID, job.ID); err != nil {
					return err
				}
			}
			return record(ctx, tx, job.Command, job.ProjectID, &job.ID, "operation.finished", job.ID, next)
		}
		job.Worker = worker
		job.Epoch++
		job.Attempts++
		job.LeaseUntil = time.Now().Add(lease)
		if _, err := tx.Exec(ctx, `UPDATE operations SET status=CASE WHEN status='cancel_requested' THEN status ELSE 'running' END,lease_holder=$3,
			lease_until=clock_timestamp()+($4::bigint*interval '1 millisecond'),epoch=$5,version=version+1,attempt_count=$6
			WHERE tenant_id=$1 AND id=$2`, actor.TenantID, job.ID, worker, lease.Milliseconds(), job.Epoch, job.Attempts); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operation_attempts(tenant_id,operation_id,epoch,worker_id) VALUES ($1,$2,$3,$4)`,
			actor.TenantID, job.ID, job.Epoch, worker); err != nil {
			return err
		}
		if err := publish(ctx, tx, actor.TenantID, job.ProjectID, &job.ID, "operation.claimed", job.ID, "running"); err != nil {
			return err
		}
		claimed = &job
		return nil
	})
	return claimed, err
}

func lockOperationLease(ctx context.Context, tx pgx.Tx, job *claim) (string, error) {
	var state string
	err := tx.QueryRow(ctx, `SELECT status FROM operations WHERE tenant_id=$1 AND id=$2 AND lease_holder=$3 AND epoch=$4
		AND lease_until>clock_timestamp() AND status IN ('running','cancel_requested') FOR UPDATE`,
		job.Command.Actor.TenantID, job.ID, job.Worker, job.Epoch).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errLeaseLost
	}
	return state, err
}

func finishOperation(ctx context.Context, tx pgx.Tx, job *claim, state string, problem *Error, backoff time.Duration) error {
	var code, message string
	var retryable bool
	if problem != nil {
		code, message, retryable = problem.Code, problem.Message, problem.Retryable
	}
	tenantID := job.Command.Actor.TenantID
	tag, err := tx.Exec(ctx, `UPDATE operations SET status=$5,version=version+1,lease_holder=NULL,lease_until=NULL,
		available_at=clock_timestamp()+($6::bigint*interval '1 millisecond'),completed_at=CASE WHEN $5 IN ('pending','cancel_requested') THEN NULL ELSE now() END,
		error_code=NULLIF($7,''),error_message=NULLIF($8,''),retryable=$9
		WHERE tenant_id=$1 AND id=$2 AND lease_holder=$3 AND epoch=$4 AND lease_until>clock_timestamp()`,
		tenantID, job.ID, job.Worker, job.Epoch, state, backoff.Milliseconds(), code, message, retryable)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errLeaseLost
	}
	step := state
	if step == "pending" || step == "cancel_requested" {
		step = "retry_scheduled"
	}
	if _, err := tx.Exec(ctx, `UPDATE operation_attempts SET outcome=$4,finished_at=now()
		WHERE tenant_id=$1 AND operation_id=$2 AND epoch=$3`, tenantID, job.ID, job.Epoch, step); err != nil {
		return err
	}
	return record(ctx, tx, job.Command, job.ProjectID, &job.ID, "operation.finished", job.ID, state)
}

func (s *Service) processOperation(ctx context.Context, job *claim) error {
	if job.Kind == repositoryPushAction {
		return s.processRepositoryPush(ctx, job)
	}
	if job.Kind == deleteFileOperation {
		err := s.processFileDelete(ctx, job)
		if err == nil || errors.Is(err, errLeaseLost) {
			return err
		}
		return s.finishFailedControlOperation(ctx, job, err)
	}
	if job.Kind == ptyCloseOperation {
		return s.processPTYClose(ctx, job)
	}
	if job.Kind == debugStopOperation {
		return s.processDebugStop(ctx, job)
	}
	if isRuntimeOperation(job.Kind) {
		return s.processRuntimeOperation(ctx, job)
	}
	var err error
	switch job.Kind {
	case agentCancelKind:
		err = s.progressAgentCancellation(ctx, job)
	case "volume.create", "volume.extend", "volume.backup", "volume.restore", "volume.verify", "volume.delete":
		err = s.processVolume(ctx, job)
	case workspaceCommitOperation:
		err = s.processWorkspaceGitCommit(ctx, job)
	default:
		err = s.processControlOperation(ctx, job)
	}
	if err == nil || errors.Is(err, errLeaseLost) {
		return err
	}
	return s.finishFailedControlOperation(ctx, job, err)
}

func (s *Service) processControlOperation(ctx context.Context, job *claim) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		actor, authErr := currentActor(ctx, tx, job.Command.Actor)
		state, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		if state == "cancel_requested" {
			return finishOperation(ctx, tx, job, "cancelled", nil, 0)
		}
		if authErr != nil {
			return authErr
		}
		if job.Kind == deleteProjectAction && job.ProjectID != nil {
			return s.stageProjectDeletion(ctx, tx, actor, job)
		}
		if job.Kind != "project.archive" || job.ProjectID == nil {
			return Unsupported("The operation kind is unavailable on this worker.")
		}
		if err := authorizeProjectWrite(ctx, tx, actor, *job.ProjectID); err != nil {
			return err
		}
		var input archiveRequest
		if err := json.Unmarshal(job.Payload, &input); err != nil {
			return Invalid("The persisted request cannot be decoded.")
		}
		tag, err := tx.Exec(ctx, `UPDATE projects SET state='archived',version=version+1,updated_at=now()
			WHERE tenant_id=$1 AND id=$2 AND version=$3 AND state='active'`, actor.TenantID, *job.ProjectID, input.Version)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return StaleVersion()
		}
		if err := record(ctx, tx, job.Command, job.ProjectID, &job.ID, "project.archive", *job.ProjectID, "archived"); err != nil {
			return err
		}
		return finishOperation(ctx, tx, job, "succeeded", nil, 0)
	})
}

func (s *Service) finishFailedControlOperation(ctx context.Context, job *claim, err error) error {
	var problem *Error
	if !errors.As(err, &problem) {
		s.log.Error("operation execution failed", "operation_id", job.ID, "error_type", fmt.Sprintf("%T", err))
		problem = &Error{Code: "PERSISTENCE_FAILED", Message: "The operation could not be committed.", Retryable: true}
	}
	return s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		if state == "cancel_requested" {
			return finishOperation(ctx, tx, job, "cancelled", nil, 0)
		}
		if problem.Retryable && job.Attempts < job.MaxAttempts {
			backoff := time.Second << min(job.Attempts-1, 6)
			return finishOperation(ctx, tx, job, "pending", problem, backoff)
		}
		return finishOperation(ctx, tx, job, "failed", problem, 0)
	})
}

func (s *Service) RunWorker(ctx context.Context) {
	if len(s.runtimeBindings()) != 0 || len(s.imageBuilders) > 0 {
		var workers sync.WaitGroup
		if s.vmStore != "" {
			workers.Go(func() { s.runVMFactory(ctx) })
		}
		if len(s.imageBuilders) > 0 {
			workers.Go(func() { s.runImageBuilder(ctx) })
			stop := s.WatchImageBuilds(ctx)
			defer stop()
		}
		workers.Go(func() { s.runCheckpointScheduler(ctx) })
		workers.Go(func() { s.runGuestPolicies(ctx) })
		workers.Go(func() { s.runNativeHostMonitor(ctx) })
		workers.Go(func() { s.runTestWorker(ctx, false) })
		for range MaxTestParallelism - 1 {
			workers.Go(func() { s.runTestWorker(ctx, true) })
		}
		workers.Go(func() { s.runSandboxExpiryWorker(ctx, "deadline") })
		workers.Go(func() { s.runSandboxExpiryWorker(ctx, "idle") })
		defer workers.Wait()
	}
	worker := NewID("worker")
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var nextStorageCleanup time.Time
	for ctx.Err() == nil {
		queryContext, cancel := context.WithTimeout(ctx, 5*time.Second)
		if time.Now().After(nextStorageCleanup) {
			nextStorageCleanup = time.Now().Add(time.Minute)
			if err := s.cleanupExpiredStorage(queryContext); err != nil && ctx.Err() == nil {
				s.log.Error("object reservation maintenance failed", "error_type", fmt.Sprintf("%T", err))
			}
			if err := s.cleanupExpiredTestArtifacts(queryContext); err != nil && ctx.Err() == nil {
				s.log.Error("test artifact maintenance failed", "error_type", fmt.Sprintf("%T", err))
			}
			if err := s.maintainProjectRetention(queryContext); err != nil && ctx.Err() == nil {
				s.log.Error("project retention maintenance failed", "error_type", fmt.Sprintf("%T", err))
			}
			if err := s.cleanupExpiredWorkspaceExports(queryContext); err != nil && ctx.Err() == nil {
				s.log.Error("workspace export maintenance failed", "error_type", fmt.Sprintf("%T", err))
			}
		}
		job, err := s.claimOperation(queryContext, worker, operationLease)
		cancel()
		if err == nil && job != nil {
			if isRuntimeOperation(job.Kind) || volumeOperation(job.Kind) || job.Kind == workspaceCommitOperation || job.Kind == repositoryPushAction {
				err = s.processOperation(ctx, job)
			} else {
				jobContext, cancelJob := context.WithTimeout(ctx, operationLease/2)
				err = s.processOperation(jobContext, job)
				cancelJob()
			}
			if err == nil || errors.Is(err, errLeaseLost) {
				continue
			}
		}
		if err != nil && ctx.Err() == nil {
			s.log.Error("operation worker interrupted", "error_type", fmt.Sprintf("%T", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ConsoleControls describes a single observed operation version. Mutations
// still take their own locks and recheck permissions and runtime state.
func (s *Service) ConsoleControls(ctx context.Context, a Actor, op Operation) (cancel, retry bool, err error) {
	if a.Role == "viewer" || op.State != "pending" && op.State != "running" && op.State != "failed" {
		return false, false, nil
	}
	var kind string
	var epoch int64
	var retryable, dispatched bool
	err = s.pool.QueryRow(ctx, `SELECT o.kind,o.epoch,o.retryable,o.provider_dispatched FROM operations o
 WHERE o.tenant_id=$1 AND o.id=$4 AND o.version=$5 AND o.parent_test_operation_id IS NULL AND `+readOperationPermission+`
 AND (o.project_id IS NULL OR EXISTS(SELECT 1 FROM projects p WHERE p.tenant_id=o.tenant_id AND p.id=o.project_id AND `+writeProjectPermission+`))
 AND (o.kind NOT LIKE 'volume.%' OR EXISTS(SELECT 1 FROM volumes v WHERE v.tenant_id=o.tenant_id AND v.id=o.resource_id AND ($3='admin' OR v.owner_id=$2)))`,
		a.TenantID, a.UserID, a.Role, op.ID, op.Version).Scan(&kind, &epoch, &retryable, &dispatched)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if !resourceOperation(kind) || a.Role != "admin" && (kind == imageBuildOperation || kind == "volume.delete" || runtimeTermination(kind) || kind == nativeExplicitRestoreOperation) {
		return false, false, nil
	}
	if op.State == "failed" {
		return false, retryable && kind != imageBuildOperation, nil
	}
	if volumeOperation(kind) && (dispatched || op.State == "running") || powerOperation(kind) && epoch > 0 {
		return false, false, nil
	}
	return true, false, nil
}
