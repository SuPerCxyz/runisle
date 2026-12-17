package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Service) SetProjectRetention(ctx context.Context, cmd Command, id string, version, days int) (Project, error) {
	if days < 1 || days > 3650 {
		return Project{}, Invalid("Project retention must be between 1 and 3650 days.")
	}
	var p projectDeletionLock
	return mutate(ctx, s, cmd, "project.retention", []any{cmd.Actor.KeyID, id, version, days}, p.authorize(ctx, id, true),
		func(tx pgx.Tx, actor Actor) (Project, error) {
			if p.Version != version {
				return Project{}, StaleVersion()
			}
			if p.State != "archived" {
				return Project{}, conflicts("INVALID_STATE", "Only archived projects accept retention changes.")
			}
			if err := revokeProjectApprovals(ctx, tx, actor.TenantID, id); err != nil {
				return Project{}, err
			}
			result, err := scanProject(tx.QueryRow(ctx, `UPDATE projects p SET retention_days=$3,version=version+1,updated_at=clock_timestamp()
    WHERE tenant_id=$1 AND id=$2 RETURNING `+projectFields, actor.TenantID, id, days))
			if err != nil {
				return Project{}, err
			}
			return result, record(ctx, tx, cmd, &id, nil, "project.retention", id, fmt.Sprintf("%d_days", days))
		})
}

func (s *Service) RestoreProject(ctx context.Context, cmd Command, id string, version int) (Project, error) {
	var p projectDeletionLock
	return mutate(ctx, s, cmd, "project.restore", []any{cmd.Actor.KeyID, id, version}, p.authorize(ctx, id, true),
		func(tx pgx.Tx, actor Actor) (Project, error) {
			if p.Version != version {
				return Project{}, StaleVersion()
			}
			var operation *string
			state := "active"
			switch p.State {
			case "deleting":
				state = "archived"
				err := tx.QueryRow(ctx, `UPDATE project_retention_actions SET outcome='cancelled',closed_at=clock_timestamp()
     WHERE tenant_id=$1 AND operation_id=(SELECT d.operation_id FROM project_retention_actions d WHERE d.tenant_id=$1 AND d.project_id=$2 ORDER BY d.sequence DESC LIMIT 1)
     AND (outcome='blocked' OR (outcome='scheduled' AND purge_after>clock_timestamp()))
     RETURNING operation_id`, actor.TenantID, id).Scan(&operation)
				if err == pgx.ErrNoRows {
					return Project{}, conflicts("RETENTION_EXPIRED", "The cancellation deadline has passed.")
				}
				if err != nil {
					return Project{}, err
				}
			case "archived":
			default:
				return Project{}, conflicts("INVALID_STATE", "Only an archived or retained project can be restored.")
			}
			if err := revokeProjectApprovals(ctx, tx, actor.TenantID, id); err != nil {
				return Project{}, err
			}
			result, err := scanProject(tx.QueryRow(ctx, `UPDATE projects p SET state=$3,version=version+1,updated_at=clock_timestamp()
    WHERE tenant_id=$1 AND id=$2 RETURNING `+projectFields, actor.TenantID, id, state))
			if err != nil {
				return Project{}, err
			}
			return result, record(ctx, tx, cmd, &id, operation, "project.restore", id, state)
		})
}

func revokeProjectApprovals(ctx context.Context, tx pgx.Tx, tenant, id string) error {
	_, err := tx.Exec(ctx, `UPDATE operation_policy_grants SET revoked_at=clock_timestamp() WHERE tenant_id=$1 AND project_id=$2
 AND used_at IS NULL AND revoked_at IS NULL`, tenant, id)
	return err
}

func (s *Service) GrantProjectDeletion(ctx context.Context, cmd Command, id string, version int, digest string) (PolicyGrant, error) {
	if !digestPattern.MatchString(digest) {
		return PolicyGrant{}, Invalid("The SHA-256 from the current deletion preview is required.")
	}
	var p projectDeletionLock
	return mutate(ctx, s, cmd, "project.delete.grant", []any{cmd.Actor.KeyID, id, version, digest}, p.authorize(ctx, id, true),
		func(tx pgx.Tx, actor Actor) (PolicyGrant, error) {
			if err := p.check(ctx, s, tx, actor, version, ""); err != nil {
				return PolicyGrant{}, err
			}
			if p.Digest != digest {
				return PolicyGrant{}, conflicts("PREVIEW_CHANGED", "Review the latest version and its references before approving.")
			}
			grant, err := p.binding.issue(ctx, tx, actor)
			if err != nil {
				return grant, err
			}
			return grant, record(ctx, tx, cmd, &id, nil, "project.delete.grant", grant.ID, fmt.Sprintf("v%d_%d_days", version, p.Days))
		})
}

func (s *Service) RevokeProjectDeletion(ctx context.Context, cmd Command, id string, version int, grant string) (PolicyGrant, error) {
	if !ValidID(grant) {
		return PolicyGrant{}, Invalid("A grant ID is required.")
	}
	var p projectDeletionLock
	return mutate(ctx, s, cmd, "project.delete.revoke", []any{cmd.Actor.KeyID, id, version, grant}, p.authorize(ctx, id, true),
		func(tx pgx.Tx, actor Actor) (PolicyGrant, error) {
			var result PolicyGrant
			if p.Version != version {
				return result, StaleVersion()
			}
			err := tx.QueryRow(ctx, `UPDATE operation_policy_grants SET revoked_at=clock_timestamp() WHERE tenant_id=$1
    AND project_id=$2 AND id=$3 AND user_id=$4 AND key_id=$5 AND expected_version=$6 AND action='project.delete'
    AND scope='project:delete' AND used_at IS NULL AND revoked_at IS NULL RETURNING id,expires_at,request_digest`,
				actor.TenantID, id, grant, actor.UserID, actor.KeyID, version).Scan(&result.ID, &result.ExpiresAt, &result.Digest)
			if err != nil {
				return result, visibleError(err)
			}
			return result, record(ctx, tx, cmd, &id, nil, "project.delete.revoke", grant, "revoked")
		})
}

func (s *Service) DeleteProject(ctx context.Context, cmd Command, id string, version int) (Operation, error) {
	var p projectDeletionLock
	return mutate(ctx, s, cmd, deleteProjectAction, []any{cmd.Actor.KeyID, id, version}, p.authorize(ctx, id, true),
		func(tx pgx.Tx, actor Actor) (Operation, error) {
			if err := p.check(ctx, s, tx, actor, version, ""); err != nil {
				return Operation{}, err
			}
			op, err := scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o(tenant_id,id,user_id,key_id,project_id,kind,request_id,payload)
    VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+operationFields, actor.TenantID, NewID("op"), actor.UserID, actor.KeyID,
				id, deleteProjectAction, cmd.RequestID, archiveRequest{Version: version}))
			if err != nil {
				return Operation{}, err
			}
			if err := p.binding.consume(ctx, tx, actor, op.ID); err != nil {
				return Operation{}, err
			}
			return op, record(ctx, tx, cmd, &id, &op.ID, "operation.accepted", op.ID, op.State)
		})
}

func (s *Service) stageProjectDeletion(ctx context.Context, tx pgx.Tx, actor Actor, job *claim) error {
	id := *job.ProjectID
	var p projectDeletionLock
	var input archiveRequest
	if err := json.Unmarshal(job.Payload, &input); err != nil {
		return Invalid("Invalid persisted deletion request.")
	}
	if err := p.authorize(ctx, id, true)(tx, actor); err != nil {
		return err
	}
	if err := p.check(ctx, s, tx, actor, input.Version, job.ID); err != nil {
		return err
	}
	if err := p.binding.checkDispatch(ctx, tx, actor, job.ID); err != nil {
		return err
	}
	if err := revokeProjectApprovals(ctx, tx, actor.TenantID, id); err != nil {
		return err
	}
	var deadline time.Time
	err := tx.QueryRow(ctx, `INSERT INTO project_retention_actions(tenant_id,project_id,operation_id,retention_days,scheduled_at,purge_after)
  SELECT $1,$2,$3,$4::integer,stamp,stamp+$4::integer*interval '24 hours' FROM (SELECT clock_timestamp() stamp) at_time
  RETURNING purge_after`, actor.TenantID, id, job.ID, p.Days).Scan(&deadline)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE projects SET state='deleting',version=version+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id); err != nil {
		return err
	}
	outcome := fmt.Sprintf("%d_days_until_%s", p.Days, deadline.UTC().Format(time.RFC3339Nano))
	if err = record(ctx, tx, job.Command, &id, &job.ID, deleteProjectAction, id, outcome); err != nil {
		return err
	}
	return finishOperation(ctx, tx, job, "succeeded", nil, 0)
}
