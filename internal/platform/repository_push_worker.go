package platform

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

type RepositoryPushStatus struct {
	Operation string             `json:"operation_id"`
	State     string             `json:"state"`
	Plan      RepositoryPushPlan `json:"plan"`
}

func loadPush(ctx context.Context, tx pgx.Tx, tenant, operation string) (RepositoryPushStatus, error) {
	result := RepositoryPushStatus{Operation: operation}
	err := tx.QueryRow(ctx, `SELECT state,plan FROM repository_pushes WHERE tenant_id=$1 AND operation_id=$2`, tenant, operation).Scan(&result.State, &result.Plan)
	return result, visibleError(err)
}

func (s *Service) RepositoryPushStatus(ctx context.Context, actor Actor, repository, operation string) (RepositoryPushStatus, error) {
	return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) (RepositoryPushStatus, error) {
		result, err := loadPush(ctx, tx, actor.TenantID, operation)
		if err != nil {
			return result, err
		}
		if result.Plan.Repository != repository {
			return RepositoryPushStatus{}, NotFound()
		}
		if _, err = readWorkspace(ctx, tx, actor, result.Plan.Workspace, false); err != nil {
			return RepositoryPushStatus{}, err
		}
		if err = lockProjectRead(ctx, tx, actor, result.Plan.Project); err != nil {
			return RepositoryPushStatus{}, err
		}
		return result, nil
	})
}

func exhaustRepositoryPush(ctx context.Context, tx pgx.Tx, job *claim) error {
	var state string
	err := tx.QueryRow(ctx, `UPDATE repository_pushes SET completed_at=clock_timestamp(),state=CASE WHEN state='queued' THEN 'failed' ELSE 'unknown' END
 WHERE tenant_id=$1 AND operation_id=$2 AND state IN ('queued','dispatched') RETURNING state`, job.Command.Actor.TenantID, job.ID).Scan(&state)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE operations SET retryable=false,
 error_code=CASE WHEN $3='unknown' THEN 'PUSH_UNCONFIRMED' ELSE error_code END,
 error_message=CASE WHEN $3='unknown' THEN $4 ELSE error_message END
 WHERE tenant_id=$1 AND id=$2`, job.Command.Actor.TenantID, job.ID, state, pushUnknown().Message)
	if err != nil {
		return err
	}
	return record(ctx, tx, job.Command, job.ProjectID, &job.ID, "repository.push", job.ID, state)
}

type WorkspacePushStatus struct {
	Grant    *PolicyGrant          `json:"grant,omitempty"`
	Stale    bool                  `json:"approval_stale,omitempty"`
	Approved *RepositoryPushPlan   `json:"approved_plan,omitempty"`
	Latest   *RepositoryPushStatus `json:"latest,omitempty"`
}

// Reload approvals only for the signed-in key. An unresolved dispatch takes
// precedence over later successful branches until its outcome is confirmed.
func (s *Service) WorkspacePushStatus(ctx context.Context, actor Actor, workspace, repository string) (WorkspacePushStatus, error) {
	if !ValidID(workspace) || !ValidID(repository) {
		return WorkspacePushStatus{}, Invalid("Choose a workspace repository.")
	}
	return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) (WorkspacePushStatus, error) {
		var result WorkspacePushStatus
		w, err := readWorkspace(ctx, tx, actor, workspace, false)
		if err != nil {
			return result, err
		}
		if err = lockProjectRead(ctx, tx, actor, w.ProjectID); err != nil {
			return result, err
		}
		var g PolicyGrant
		var p RepositoryPushPlan
		err = tx.QueryRow(ctx, `SELECT g.id,g.request_digest,g.expires_at,a.plan FROM operation_policy_grants g
   JOIN repository_push_approvals a ON (a.tenant_id,a.grant_id)=(g.tenant_id,g.id)
   JOIN tenant_memberships m ON (m.tenant_id,m.user_id,m.version)=(g.tenant_id,g.user_id,g.membership_version)
   WHERE g.tenant_id=$1 AND g.user_id=$2 AND g.key_id=$3 AND g.project_id=$4 AND g.action='repository.push'
   AND g.used_at IS NULL AND g.revoked_at IS NULL AND g.expires_at>clock_timestamp()
   AND a.plan->>'workspace_id'=$5 AND a.plan->>'repository_id'=$6`, actor.TenantID, actor.UserID, actor.KeyID, w.ProjectID, workspace, repository).
			Scan(&g.ID, &g.Digest, &g.ExpiresAt, &p)
		if err == nil {
			result.Grant, result.Approved = &g, &p
			link, err := s.repositoryConnection(ctx, tx, actor, p.Project, p.Repository, p.Remote, pushPurpose)
			result.Stale = err != nil || link.Ref != p.Ref || link.Remote != p.Origin || link.SecretRef != p.SecretRef || link.Version != p.CredentialVersion || w.Version != p.Version || valueOrEmpty(w.LastCheckpointID) != p.Checkpoint
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return WorkspacePushStatus{}, err
		}
		var latest RepositoryPushStatus
		err = tx.QueryRow(ctx, `SELECT r.operation_id,r.state,r.plan FROM repository_pushes r
   JOIN operations o ON (r.tenant_id,r.operation_id)=(o.tenant_id,o.id)
   WHERE r.tenant_id=$1 AND o.user_id=$2 AND r.project_id=$3 AND r.workspace_id=$4 AND r.repository_id=$5
   ORDER BY CASE WHEN r.state='unknown' THEN 0 WHEN r.state IN ('queued','dispatched') THEN 1 ELSE 2 END,o.created_at DESC,r.operation_id DESC LIMIT 1`,
			actor.TenantID, actor.UserID, w.ProjectID, workspace, repository).Scan(&latest.Operation, &latest.State, &latest.Plan)
		if err == nil {
			result.Latest = &latest
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return WorkspacePushStatus{}, err
		}
		return result, nil
	})
}

func pushUnknown() *Error {
	return conflicts("PUSH_UNCONFIRMED", "Remote update unconfirmed. Inspect the branch and reconcile this operation. Do not resend it.")
}

func (s *Service) processRepositoryPush(ctx context.Context, job *claim) error {
	var cancelled atomic.Bool
	work, lease, stop := s.watchRuntimeLease(ctx, job, &cancelled)
	defer stop()
	bounded, end := context.WithTimeout(work, 90*time.Second)
	defer end()
	var plan RepositoryPushPlan
	var revision GitRepositoryRevision
	var handled bool
	err := s.transaction(bounded, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(bounded, tx, job); err != nil {
			return err
		}
		result, err := loadPush(bounded, tx, job.Command.Actor.TenantID, job.ID)
		if err != nil {
			return err
		}
		plan = result.Plan
		if result.State != "queued" {
			// A previous holder may have crossed the dispatch boundary. A second
			// create, even with the same old tip, could run remote hooks twice.
			handled = true
			return finishRepositoryPush(bounded, tx, job, "unknown", pushUnknown())
		}
		actor, err := currentActor(bounded, tx, job.Command.Actor)
		if err != nil {
			return err
		}
		if err = authorizePush(bounded, plan.RepositoryPushInput)(tx, actor); err != nil {
			return err
		}
		if err = s.comparePushSnapshot(bounded, tx, actor, plan); err != nil {
			return err
		}
		binding, err := plan.policy(actor)
		if err != nil {
			return err
		}
		if err = binding.checkDispatch(bounded, tx, actor, job.ID); err != nil {
			return err
		}
		_, _, revision, err = commitSnapshot(bounded, tx, actor, WorkspaceGitCommitInput{Workspace: plan.Workspace, Repository: plan.Repository, Version: &plan.Version, ExpectedHead: plan.Source}, plan.Checkpoint)
		return err
	})
	if handled {
		return err
	}
	outcome := "failed"
	if err == nil {
		err = s.preparePushPack(bounded, job.Command.Actor, plan, revision, func(pack io.Reader, size int64) error {
			if size != plan.Bytes {
				return conflicts("PREVIEW_CHANGED", "Push pack size changed.")
			}
			// Commit the fence before any irreversible network traffic. If this
			// transaction loses its receipt, the worker never attempts the POST.
			if err := s.armRepositoryPush(bounded, job, plan); err != nil {
				return err
			}
			return s.transaction(bounded, func(tx pgx.Tx) error {
				actor, err := currentActor(bounded, tx, job.Command.Actor)
				if err != nil {
					return err
				}
				if err = authorizePush(bounded, plan.RepositoryPushInput)(tx, actor); err != nil {
					return err
				}
				if err = s.comparePushSnapshot(bounded, tx, actor, plan); err != nil {
					return err
				}
				endpoint, err := s.pushEndpoint(bounded, tx, actor, plan)
				if err != nil {
					return err
				}
				remote, err := endpoint.head(bounded, plan.Destination, plan.Format)
				if err != nil {
					return err
				}
				if remote != plan.Expected {
					return conflicts("REMOTE_TIP_CHANGED", "The approved branch changed before dispatch. Review a new plan.")
				}
				binding, err := plan.policy(actor)
				if err != nil {
					return err
				}
				if err = binding.checkDispatch(bounded, tx, actor, job.ID); err != nil {
					return err
				}
				var held bool
				err = tx.QueryRow(bounded, `SELECT EXISTS(SELECT 1 FROM operations o JOIN repository_pushes r ON
     (r.tenant_id,r.operation_id)=(o.tenant_id,o.id) WHERE o.tenant_id=$1 AND o.id=$2 AND o.status='running'
     AND o.lease_holder=$3 AND o.epoch=$4 AND o.lease_until>clock_timestamp()+interval '9 seconds' AND r.state='dispatched')`,
					actor.TenantID, job.ID, job.Worker, job.Epoch).Scan(&held)
				if err != nil {
					return err
				}
				if !held {
					return errLeaseLost
				}
				// Revalidate expiry after the remote read while membership, credential
				// and project locks still exclude concurrent changes.
				credential, err := s.repositorySecret(bounded, tx, actor, plan.Project, plan.Repository, plan.Origin, pushPurpose, plan.Ref)
				if err != nil {
					return err
				}
				if credential != endpoint.credential {
					return StaleVersion()
				}
				if err = binding.checkDispatch(bounded, tx, actor, job.ID); err != nil {
					return err
				}
				var grantExpiry time.Time
				if err = tx.QueryRow(bounded, `SELECT expires_at FROM operation_policy_grants WHERE tenant_id=$1 AND operation_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp()`, actor.TenantID, job.ID).Scan(&grantExpiry); err != nil {
					return Forbidden()
				}
				if grantExpiry.Before(endpoint.expires) {
					endpoint.expires = grantExpiry
				}
				outcome = "unknown"
				result := endpoint.update(bounded, plan, pack, size)
				if result == "rejected" {
					outcome = "rejected"
					return nil
				}
				// Read-only confirmation is safe even if a successful response was lost.
				if tip, err := endpoint.head(bounded, plan.Destination, plan.Format); err == nil && tip == plan.Head {
					outcome = "confirmed"
				}
				return nil
			})
		})
	}
	if lease.Err() != nil {
		return context.Cause(lease)
	}
	var problem *Error
	switch outcome {
	case "confirmed":
	case "unknown":
		problem = pushUnknown()
	case "rejected":
		problem = conflicts("PUSH_REJECTED", "The Git server rejected this branch update.")
	default:
		if !errors.As(err, &problem) {
			problem = conflicts("PUSH_NOT_SENT", "The approved push could not be prepared. Review a new plan.")
		}
	}
	return s.transaction(lease, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(lease, tx, job); err != nil {
			return err
		}
		return finishRepositoryPush(lease, tx, job, outcome, problem)
	})
}

func (s *Service) armRepositoryPush(ctx context.Context, job *claim, plan RepositoryPushPlan) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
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
		if actor.Role != "admin" {
			return Forbidden()
		}
		binding, err := plan.policy(actor)
		if err != nil {
			return err
		}
		if err = binding.checkDispatch(ctx, tx, actor, job.ID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE repository_pushes SET state='dispatched',dispatched_at=clock_timestamp()
   WHERE tenant_id=$1 AND operation_id=$2 AND state='queued'`, actor.TenantID, job.ID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errLeaseLost
		}
		return record(ctx, tx, job.Command, &plan.Project, &job.ID, "repository.push.dispatch", plan.Repository, "fenced")
	})
}

func finishRepositoryPush(ctx context.Context, tx pgx.Tx, job *claim, outcome string, problem *Error) error {
	tag, err := tx.Exec(ctx, `UPDATE repository_pushes SET state=$3,completed_at=clock_timestamp() WHERE tenant_id=$1 AND operation_id=$2
 AND state IN ('queued','dispatched')`, job.Command.Actor.TenantID, job.ID, outcome)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errLeaseLost
	}
	if err = record(ctx, tx, job.Command, job.ProjectID, &job.ID, "repository.push", job.ID, outcome); err != nil {
		return err
	}
	state := "failed"
	if outcome == "confirmed" {
		state = "succeeded"
	}
	return finishOperation(ctx, tx, job, state, problem, 0)
}

func (s *Service) ReconcileRepositoryPush(ctx context.Context, cmd Command, repository, operation string) (RepositoryPushStatus, error) {
	if !ValidID(repository) || !ValidID(operation) {
		return RepositoryPushStatus{}, Invalid("Invalid repository or operation.")
	}
	return mutate(ctx, s, cmd, "repository.push.reconcile", []string{cmd.Actor.KeyID, repository, operation}, func(tx pgx.Tx, actor Actor) error {
		if err := requireAdmin(tx, actor); err != nil {
			return err
		}
		item, err := loadPush(ctx, tx, actor.TenantID, operation)
		if err != nil {
			return err
		}
		if item.Plan.Repository != repository {
			return NotFound()
		}
		if _, err = readWorkspace(ctx, tx, actor, item.Plan.Workspace, false); err != nil {
			return err
		}
		return lockProjectRead(ctx, tx, actor, item.Plan.Project)
	}, func(tx pgx.Tx, actor Actor) (RepositoryPushStatus, error) {
		item, err := loadPush(ctx, tx, actor.TenantID, operation)
		if err != nil {
			return item, err
		}
		p := item.Plan
		if p.Repository != repository {
			return item, NotFound()
		}
		if err = lockProjectRead(ctx, tx, actor, p.Project); err != nil {
			return item, err
		}
		if item.State != "unknown" {
			return item, conflicts("INVALID_STATE", "Reconciliation requires a push with an unknown outcome.")
		}
		// A new credential may inspect the same branch after a rotation.
		// Nothing from this local copy can authorize a new POST.
		var owns bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM operations WHERE tenant_id=$1 AND id=$2 AND user_id=$3)`, actor.TenantID, operation, actor.UserID).Scan(&owns)
		if err != nil {
			return item, err
		}
		if !owns {
			return item, Forbidden()
		}
		link, err := s.repositoryConnection(ctx, tx, actor, p.Project, p.Repository, p.Remote, pushPurpose)
		if err != nil {
			return item, err
		}
		if link.Remote != p.Origin {
			return item, Forbidden()
		}
		p.Ref, p.SecretRef, p.CredentialVersion = link.Ref, link.SecretRef, link.Version
		endpoint, err := s.pushEndpoint(ctx, tx, actor, p)
		if err != nil {
			return item, err
		}
		if _, err = currentActor(ctx, tx, actor); err != nil {
			return item, err
		}
		tip, err := endpoint.head(ctx, p.Destination, p.Format)
		if err != nil {
			return item, err
		}
		if tip != p.Head {
			return item, pushUnknown()
		}
		tag, err := tx.Exec(ctx, `UPDATE repository_pushes SET state='confirmed',completed_at=clock_timestamp()
   WHERE tenant_id=$1 AND operation_id=$2 AND state='unknown'`, actor.TenantID, operation)
		if err != nil {
			return item, err
		}
		if tag.RowsAffected() != 1 {
			return item, StaleVersion()
		}
		item.State = "confirmed"
		if err = audit(ctx, tx, cmd, "repository.push.readback", link.Ref, "confirmed"); err != nil {
			return item, err
		}
		return item, record(ctx, tx, cmd, &p.Project, &operation, "repository.push.reconcile", operation, "confirmed")
	})
}
