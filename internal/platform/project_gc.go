package platform

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Revalidate the recorded decision, not a fresh bearer token. Natural expiry of
// the credential after dispatch does not revoke an effective retention policy.
// Membership changes, explicit revocation and changes to the effect fail closed.
func (s *Service) purgeDueProject(ctx context.Context, tx pgx.Tx) (bool, error) {
	var p projectDeletionLock
	var actor Actor
	var operation, digest string
	var version int
	var authorized bool
	err := tx.QueryRow(ctx, `SELECT p.tenant_id,p.id,p.version,p.retention_days,g.user_id,g.key_id,d.operation_id,g.expected_version,g.request_digest,
  m.revoked_at IS NULL AND m.role='admin' AND m.version=g.membership_version AND k.revoked_at IS NULL AND k.user_id=m.user_id
  AND g.action='project.delete' AND g.scope='project:delete' AND g.revoked_at IS NULL AND g.used_at IS NOT NULL
  AND o.kind='project.delete' AND o.status='succeeded' AND o.user_id=g.user_id AND o.key_id=g.key_id
  AND d.retention_days=p.retention_days AND p.version=g.expected_version+1
  FROM project_retention_actions d JOIN projects p ON (d.tenant_id,d.project_id)=(p.tenant_id,p.id)
  JOIN operation_policy_grants g ON (d.tenant_id,d.project_id,d.operation_id)=(g.tenant_id,g.project_id,g.operation_id)
  JOIN operations o ON (d.tenant_id,d.project_id,d.operation_id)=(o.tenant_id,o.project_id,o.id)
  JOIN tenant_memberships m ON (g.tenant_id,g.user_id)=(m.tenant_id,m.user_id)
  JOIN api_keys k ON (g.tenant_id,g.key_id)=(k.tenant_id,k.id)
  WHERE d.outcome='scheduled' AND d.purge_after<=clock_timestamp() AND p.state='deleting'
  ORDER BY d.purge_after LIMIT 1 FOR UPDATE OF p FOR UPDATE OF d SKIP LOCKED FOR SHARE OF g,m,k,o`).
		Scan(&actor.TenantID, &p.ProjectID, &p.Version, &p.Days, &actor.UserID, &actor.KeyID, &operation, &version, &digest, &authorized)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tenant, id := actor.TenantID, p.ProjectID
	if _, err = lockStorageBudget(ctx, tx, tenant); err != nil {
		return false, err
	}
	p.Version = version
	if err = p.inspect(ctx, s, tx, actor, operation); err != nil {
		return false, err
	}
	cmd := Command{Actor: actor, RequestID: NewID("req"), auditActor: "system.project_gc"}
	outcome := "purged"
	if !authorized || p.Digest != digest || len(p.Blockers) > 0 {
		outcome = "blocked"
	} else {
		if p.Inventory.Objects > 0 && s.objects == nil {
			return false, Unsupported("Persistent object storage is required to finish project deletion.")
		}
		// Ownership changes and the reclamation queue commit atomically. A shared
		// digest remains owned and charged until the final reference goes away.
		_, err = tx.Exec(ctx, `WITH released AS (DELETE FROM project_objects WHERE tenant_id=$1 AND project_id=$2 RETURNING tenant_id,digest,size_bytes)
   INSERT INTO project_object_gc(tenant_id,operation_id,digest,size_bytes) SELECT tenant_id,$3,digest,size_bytes FROM released
   WHERE NOT EXISTS(SELECT 1 FROM project_objects b WHERE b.tenant_id=$1 AND b.project_id<>$2 AND b.digest=released.digest)`, tenant, id, operation)
		if err != nil {
			return false, err
		}
		// Preserve revision manifests, checkpoint history and audit evidence. Remove
		// derived search excerpts and expired grants to materialize project content.
		for _, stmt := range []string{
			`DELETE FROM project_knowledge_entries WHERE tenant_id=$1 AND project_id=$2`,
			`DELETE FROM uploads WHERE tenant_id=$1 AND project_id=$2`,
			`DELETE FROM workspace_export_artifacts WHERE tenant_id=$1 AND project_id=$2`,
			`UPDATE project_identities SET revoked_at=clock_timestamp(),version=version+1 WHERE tenant_id=$1 AND project_id=$2 AND revoked_at IS NULL`,
			`UPDATE projects SET state='deleted',version=version+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`,
		} {
			if _, err = tx.Exec(ctx, stmt, tenant, id); err != nil {
				return false, err
			}
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE project_retention_actions SET outcome=$3,closed_at=clock_timestamp()
 WHERE tenant_id=$1 AND operation_id=$2`, tenant, operation, outcome); err != nil {
		return false, err
	}
	return true, record(ctx, tx, cmd, &id, &operation, "project.purge", id, outcome)
}

// Publication, reservation and reclamation share the tenant's storage lock.
func (s *Service) sweepProjectObject(ctx context.Context, tx pgx.Tx) (bool, error) {
	var tenant, project, operation string
	var obj ObjectRef
	err := tx.QueryRow(ctx, `SELECT q.tenant_id,d.project_id,q.operation_id,q.digest,q.size_bytes
 FROM project_object_gc q JOIN project_retention_actions d USING (tenant_id,operation_id)
 JOIN projects p ON (p.tenant_id,p.id)=(d.tenant_id,d.project_id)
 WHERE q.retry_after<=clock_timestamp() AND d.outcome='purged' AND p.state='deleted'
 ORDER BY q.retry_after LIMIT 1 FOR UPDATE OF q SKIP LOCKED`).Scan(&tenant, &project, &operation, &obj.SHA256, &obj.Size)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err = lockStorageBudget(ctx, tx, tenant); err != nil {
		return false, err
	}
	var referenced, reserved, registered bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM project_objects WHERE tenant_id=$1 AND digest=$2),
 EXISTS(SELECT 1 FROM object_upload_reservations WHERE tenant_id=$1 AND digest=$2 UNION ALL SELECT 1 FROM remote_fetch_staged WHERE tenant_id=$1 AND digest=$2),
 EXISTS(SELECT 1 FROM content_objects WHERE tenant_id=$1 AND digest=$2 AND size_bytes=$3)`, tenant, obj.SHA256, obj.Size).
		Scan(&referenced, &reserved, &registered)
	if err != nil {
		return false, err
	}
	outcome := "shared"
	if !referenced && registered {
		if reserved {
			outcome = "reserved"
		} else if err := s.objects.reclaim(ctx, tenant, obj); err != nil {
			outcome = "retry"
			s.log.Error("project object reclamation deferred", "operation_id", operation, "error_type", fmt.Sprintf("%T", err))
		} else {
			outcome = "reclaimed"
			if _, err = tx.Exec(ctx, `DELETE FROM content_objects WHERE tenant_id=$1 AND digest=$2 AND size_bytes=$3`, tenant, obj.SHA256, obj.Size); err != nil {
				return false, err
			}
		}
	}
	if outcome == "reserved" || outcome == "retry" {
		_, err = tx.Exec(ctx, `UPDATE project_object_gc SET retry_after=clock_timestamp()+interval '5 minutes'
   WHERE tenant_id=$1 AND operation_id=$2 AND digest=$3`, tenant, operation, obj.SHA256)
	} else {
		_, err = tx.Exec(ctx, `DELETE FROM project_object_gc WHERE tenant_id=$1 AND operation_id=$2 AND digest=$3`, tenant, operation, obj.SHA256)
	}
	if err != nil {
		return false, err
	}
	cmd := Command{Actor: Actor{TenantID: tenant}, RequestID: NewID("req"), auditActor: "system.project_gc"}
	return true, audit(ctx, tx, cmd, "project.object_gc", operation, outcome)
}

func (s *Service) maintainProjectRetention(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	type pass struct {
		limit int
		run   func(context.Context, pgx.Tx) (bool, error)
	}
	passes := []pass{{8, s.purgeDueProject}}
	if s.objects != nil {
		passes = append(passes, pass{64, s.sweepProjectObject})
	}
	for _, sweep := range passes {
		for range sweep.limit {
			var found bool
			if err := s.transaction(ctx, func(tx pgx.Tx) error {
				var err error
				found, err = sweep.run(ctx, tx)
				return err
			}); err != nil {
				return err
			}
			if !found {
				break
			}
		}
	}
	return nil
}
