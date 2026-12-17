package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const deleteProjectAction = "project.delete"

type ProjectBlocker struct {
	Kind   string `json:"kind"`
	Count  int64  `json:"count"`
	Remedy string `json:"remedy"`
}
type ProjectInventory struct {
	Revisions      int64 `json:"revisions"`
	Workspaces     int64 `json:"workspaces"`
	Checkpoints    int64 `json:"checkpoints"`
	Objects        int64 `json:"objects"`
	ExclusiveBytes int64 `json:"exclusive_bytes"`
	SharedBytes    int64 `json:"shared_bytes"`
}
type ProjectDeletion struct {
	ProjectID      string           `json:"project_id"`
	Name           string           `json:"name"`
	State          string           `json:"state"`
	Version        int              `json:"version"`
	Days           int              `json:"retention_days"`
	PurgeAfter     *time.Time       `json:"purge_after,omitempty"`
	CanCancel      bool             `json:"can_cancel"`
	OperationID    string           `json:"operation_id,omitempty"`
	Outcome        string           `json:"outcome,omitempty"`
	PendingObjects int64            `json:"pending_objects"`
	Inventory      ProjectInventory `json:"inventory"`
	Blockers       []ProjectBlocker `json:"blockers"`
	Digest         string           `json:"request_digest,omitempty"`
	Grant          *PolicyGrant     `json:"grant,omitempty"`
}
type projectDeletionLock struct {
	ProjectDeletion
	binding policyBinding
}

func (p *projectDeletionLock) authorize(ctx context.Context, id string, write bool) func(pgx.Tx, Actor) error {
	return func(tx pgx.Tx, actor Actor) error {
		if !ValidID(id) {
			return Invalid("A project ID is required.")
		}
		if err := requireAdmin(tx, actor); err != nil {
			return err
		}
		lock := " FOR SHARE"
		if write {
			lock = " FOR UPDATE"
		}
		err := tx.QueryRow(ctx, `SELECT id,name,state,version,retention_days FROM projects
   WHERE tenant_id=$1 AND id=$2`+lock, actor.TenantID, id).Scan(&p.ProjectID, &p.Name, &p.State, &p.Version, &p.Days)
		if err != nil {
			return visibleError(err)
		}
		_, err = currentActor(ctx, tx, actor)
		return err
	}
}

func (s *Service) ProjectDeletionPreview(ctx context.Context, actor Actor, id string) (ProjectDeletion, error) {
	var p projectDeletionLock
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		current, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if err = p.authorize(ctx, id, false)(tx, current); err != nil {
			return err
		}
		p.Blockers = []ProjectBlocker{}
		err = tx.QueryRow(ctx, `SELECT operation_id,outcome,purge_after,outcome='blocked' OR (outcome='scheduled' AND purge_after>clock_timestamp()),
   (SELECT count(*) FROM project_object_gc q WHERE q.tenant_id=d.tenant_id AND q.operation_id=d.operation_id)
   FROM project_retention_actions d WHERE tenant_id=$1 AND project_id=$2 ORDER BY sequence DESC LIMIT 1`, actor.TenantID, id).
			Scan(&p.OperationID, &p.Outcome, &p.PurgeAfter, &p.CanCancel, &p.PendingObjects)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if p.State == "deleted" || p.State == "deleting" {
			if p.Outcome == "blocked" && p.State == "deleting" {
				p.Blockers = []ProjectBlocker{{"policy_changed", 1, "Restore to archive to review changed authorization or references."}}
			}
			return nil
		}
		if err = p.inspect(ctx, s, tx, current, ""); err != nil {
			return err
		}
		p.CanCancel = false
		if p.State == "archived" && len(p.Blockers) == 0 {
			p.Grant, err = p.binding.pending(ctx, tx, current)
			return err
		}
		return nil
	})
	return p.ProjectDeletion, err
}

const activeProjectReferences = `SELECT kind,count,remedy FROM (
 SELECT 'operations' kind,count(*) count,'Wait for pending operations or cancel them.' remedy FROM operations WHERE tenant_id=$1 AND project_id=$2 AND id<>$3 AND status IN ('pending','running','cancel_requested')
 UNION ALL SELECT 'sessions',count(*),'Close or unbind active business sessions.' FROM session_project_bindings b JOIN business_sessions s ON (b.tenant_id,b.session_id)=(s.tenant_id,s.id)
 WHERE b.tenant_id=$1 AND b.project_id=$2 AND b.ended_at IS NULL AND s.state='active'
 UNION ALL SELECT 'pushes',count(*),'Wait for pending pushes and verify the remote tip of unconfirmed pushes.' FROM repository_pushes WHERE tenant_id=$1 AND project_id=$2 AND state IN ('queued','dispatched','unknown')
 UNION ALL SELECT 'leases',count(*),'Release workspace writers or wait for expiry.' FROM workspaces WHERE tenant_id=$1 AND project_id=$2 AND writer_expires_at>clock_timestamp()
 UNION ALL SELECT 'private_workspaces',count(*),'The private owner must authorize removal. Keep this project archived if ownership conflicts.' FROM workspaces WHERE tenant_id=$1 AND project_id=$2 AND private_owner_id<>$4
 UNION ALL SELECT 'sandboxes',count(*),'Save work, then destroy affected sandboxes and verify termination.' FROM runtime_sandboxes
 WHERE tenant_id=$1 AND project_id=$2 AND state NOT IN ('KILLED','DELETED') AND NOT (state='FAILED' AND NOT create_dispatched)
 UNION ALL SELECT 'recovery',count(*),'Reconcile retained disks or snapshots before proceeding.' FROM runtime_sandboxes b WHERE tenant_id=$1 AND project_id=$2
 AND (hard_expiry_evidence->'native_recovery' IS NOT NULL OR EXISTS(SELECT 1 FROM runtime_native_snapshots n WHERE n.tenant_id=b.tenant_id AND n.sandbox_id=b.id AND n.restored_incarnation_id IS NULL AND NOT n.resumed_in_source))
 UNION ALL SELECT 'volumes',count(*),'Detach and resolve persistent volumes and independent backups first.' FROM volumes WHERE tenant_id=$1 AND project_id=$2 AND state<>'deleted'
 UNION ALL SELECT 'agents',count(*),'Finish or cancel agent tasks.' FROM agent_tasks WHERE tenant_id=$1 AND project_id=$2 AND state NOT IN ('succeeded','failed','cancelled')
 UNION ALL SELECT 'test_runs',count(*),'Wait for test completion or cancel the run.' FROM test_runs WHERE tenant_id=$1 AND project_id=$2 AND state IN ('queued','planning','running','cancelling')
 UNION ALL SELECT 'test_sessions',count(*),'Verify remote browser session cleanup.' FROM test_webdriver_sessions WHERE tenant_id=$1 AND project_id=$2 AND state<>'closed'
 UNION ALL SELECT 'test_routes',count(*),'Verify service route cleanup.' FROM test_service_bindings WHERE tenant_id=$1 AND project_id=$2 AND state<>'closed'
 UNION ALL SELECT 'artifacts',count(*),'Wait for diagnostic retention to expire.' FROM test_artifacts WHERE tenant_id=$1 AND project_id=$2 AND body IS NOT NULL AND (expires_at IS NULL OR expires_at>clock_timestamp())
 UNION ALL SELECT 'exports',count(*),'Wait for outstanding download tickets to expire.' FROM workspace_export_artifacts WHERE tenant_id=$1 AND project_id=$2 AND expires_at>clock_timestamp()
 UNION ALL SELECT 'sandbox_artifacts',count(*),'Delete saved sandbox artifacts or wait for pending saves to expire.' FROM sandbox_artifacts WHERE tenant_id=$1 AND project_id=$2 AND (expires_at IS NULL OR expires_at>clock_timestamp())
 UNION ALL SELECT 'file_exports',count(*),'Wait for sandbox downloads to expire.' FROM runtime_file_exports WHERE tenant_id=$1 AND project_id=$2 AND expires_at>clock_timestamp()
 UNION ALL SELECT 'uploads',count(*),'Complete uploads before archiving or wait for their reservations to expire.' FROM uploads u WHERE tenant_id=$1 AND project_id=$2
 AND (EXISTS(SELECT 1 FROM object_upload_reservations r WHERE r.tenant_id=u.tenant_id AND r.upload_id=u.id)
 OR (expires_at>clock_timestamp() AND EXISTS(SELECT 1 FROM jsonb_array_elements(u.chunks) c WHERE NOT EXISTS (
 SELECT 1 FROM project_objects po WHERE po.tenant_id=u.tenant_id AND po.project_id=u.project_id AND po.digest=c->>'sha256'))))
 UNION ALL SELECT 'imports',count(*),'Wait for staged Git imports to expire.' FROM git_connector_imports WHERE tenant_id=$1 AND project_id=$2 AND expires_at>clock_timestamp()
 ) refs WHERE count>0 ORDER BY kind`

// Stream identities and immutable digests to avoid aggregating arbitrary file bodies.
// A change of ownership on a shared digest changes the reviewed effect.
const projectInventorySQL = `SELECT 'manifest' kind,id,manifest_digest digest,0::bigint bytes,false shared FROM project_revision_manifests WHERE tenant_id=$1 AND project_id=$2
 UNION ALL SELECT 'workspace',id,concat_ws('/',version,generation,file_digest,last_checkpoint_id),0,false FROM workspaces WHERE tenant_id=$1 AND project_id=$2
 UNION ALL SELECT 'checkpoint',id,manifest_digest,0,false FROM workspace_checkpoints WHERE tenant_id=$1 AND project_id=$2
 UNION ALL SELECT 'source',id,manifest_digest,0,false FROM source_revisions WHERE tenant_id=$1 AND project_id=$2
 UNION ALL SELECT 'repository',id,archive_digest,0,false FROM repository_revisions WHERE tenant_id=$1 AND project_id=$2
 UNION ALL SELECT 'identity',id,version::text,0,false FROM project_identities WHERE tenant_id=$1 AND project_id=$2
 UNION ALL SELECT 'object',a.digest,a.digest,a.size_bytes,
 EXISTS(SELECT 1 FROM project_objects b WHERE b.tenant_id=a.tenant_id AND b.digest=a.digest AND b.project_id<>a.project_id)
 FROM project_objects a WHERE a.tenant_id=$1 AND a.project_id=$2
 ORDER BY 1,2,3`

func (p *projectDeletionLock) inspect(ctx context.Context, s *Service, tx pgx.Tx, actor Actor, excludeOperation string) error {
	rows, err := tx.Query(ctx, activeProjectReferences, actor.TenantID, p.ProjectID, excludeOperation, actor.UserID)
	if err != nil {
		return err
	}
	p.Blockers, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ProjectBlocker])
	if err != nil {
		return err
	}
	for _, provider := range s.browserProviders {
		if provider.config.TenantID == actor.TenantID && provider.config.ProjectID == p.ProjectID {
			p.Blockers = append(p.Blockers, ProjectBlocker{"browser_provider", 1, "Detach browser provider configuration before deleting this project."})
			break
		}
	}
	rows, err = tx.Query(ctx, projectInventorySQL, actor.TenantID, p.ProjectID)
	if err != nil {
		return err
	}
	defer rows.Close()
	sum := sha256.New()
	encode := json.NewEncoder(sum)
	for rows.Next() {
		var kind, id, digest string
		var bytes int64
		var shared bool
		if err := rows.Scan(&kind, &id, &digest, &bytes, &shared); err != nil {
			return err
		}
		if err := encode.Encode([]any{kind, id, digest, bytes, shared}); err != nil {
			return err
		}
		switch kind {
		case "manifest":
			p.Inventory.Revisions++
		case "workspace":
			p.Inventory.Workspaces++
		case "checkpoint":
			p.Inventory.Checkpoints++
		case "object":
			p.Inventory.Objects++
			if shared {
				p.Inventory.SharedBytes += bytes
			} else {
				p.Inventory.ExclusiveBytes += bytes
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	p.binding, err = bindPolicy(actor, deleteProjectAction, "project:delete", p.ProjectID, p.Version,
		[]any{p.Days, "keep_offline_backups", hex.EncodeToString(sum.Sum(nil))})
	p.Digest = p.binding.digest
	return err
}

func (p *projectDeletionLock) check(ctx context.Context, s *Service, tx pgx.Tx, actor Actor, version int, excludeOperation string) error {
	if p.Version != version {
		return StaleVersion()
	}
	if p.State != "archived" {
		return conflicts("INVALID_STATE", "Archive the project before requesting deletion.")
	}
	if _, err := lockStorageBudget(ctx, tx, actor.TenantID); err != nil {
		return err
	}
	if err := p.inspect(ctx, s, tx, actor, excludeOperation); err != nil {
		return err
	}
	if len(p.Blockers) > 0 {
		return conflicts("PROJECT_REFERENCED", "Resolve the active references in the deletion preview first.")
	}
	return nil
}
