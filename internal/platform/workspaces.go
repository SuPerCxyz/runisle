package platform

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type WorkspaceGitHead struct {
	RepositoryID string `json:"repository_id"`
	Mount        string `json:"mount_path"`
	Head         string `json:"head_oid"`
	Branch       string `json:"branch_ref"`
}

type Workspace struct {
	GitHeads              []WorkspaceGitHead `json:"git_repositories,omitempty"`
	ID                    string             `json:"workspace_id"`
	ProjectID             string             `json:"project_id"`
	Name                  string             `json:"name"`
	BaseRevisionID        string             `json:"base_revision"`
	Version               int                `json:"version"`
	CurrentGeneration     int                `json:"current_generation"`
	CheckpointGeneration  *int               `json:"checkpoint_generation"`
	LastCheckpointID      *string            `json:"last_checkpoint_id"`
	PreparedPlanID        *string            `json:"plan_id,omitempty"`
	DirtyState            string             `json:"dirty_state"`
	CheckpointError       *string            `json:"checkpoint_error,omitempty"`
	CheckpointFailedAt    *time.Time         `json:"checkpoint_failed_at,omitempty"`
	UnconfirmedSince      *time.Time         `json:"unconfirmed_since,omitempty"`
	UnconfirmedUntil      *time.Time         `json:"unconfirmed_until,omitempty"`
	RecoveryReason        *string            `json:"recovery_reason,omitempty"`
	UnconfirmedGeneration *int               `json:"unconfirmed_generation,omitempty"`
	SaveState             string             `json:"save_state"`
	Durability            string             `json:"durability"`
	DurabilityScope       *string            `json:"durability_scope"`
	WriterID              *string            `json:"writer_lease_owner"`
	WriterExpiresAt       *time.Time         `json:"writer_lease_expires_at"`
	WriterEpoch           int64              `json:"fencing_epoch"`
	UpdatedAt             time.Time          `json:"updated_at"`
}

type workspaceRecord struct {
	Workspace
	Files        []File
	FileDigest   string
	BaseDigest   string
	WriterLease  *string
	PrivateOwner *string
	Git          []workspaceGitState
}

type Lease struct {
	ID          string    `json:"lease_id"`
	Epoch       int64     `json:"fencing_epoch"`
	ExpiresAt   time.Time `json:"expires_at"`
	Generation  int       `json:"current_generation"`
	Version     int       `json:"workspace_version"`
	WorkspaceID string    `json:"workspace_id"`
}

type WriteFence struct {
	LeaseID string `json:"lease_id"`
	Epoch   int64  `json:"fencing_epoch"`
}

type WorkspaceEdit struct {
	WriteFence
	ExpectedGeneration int          `json:"expected_generation"`
	Changes            []FileChange `json:"changes"`
}

const workspaceSummaryFields = `w.id,w.project_id,w.name,w.base_revision_id,w.version,w.generation,c.generation,w.last_checkpoint_id,
	CASE WHEN w.writer_expires_at>clock_timestamp() THEN w.writer_id END,
	CASE WHEN w.writer_expires_at>clock_timestamp() THEN w.writer_expires_at END,
	w.writer_epoch,w.updated_at,w.file_digest,w.base_digest,
 w.checkpoint_error,w.checkpoint_failed_at,w.unconfirmed_since,w.unconfirmed_until,w.recovery_reason,w.unconfirmed_generation,
 CASE WHEN EXISTS(SELECT 1 FROM runtime_sandboxes sb JOIN operations so ON (so.tenant_id,so.id)=(sb.tenant_id,sb.active_operation_id)
 WHERE sb.tenant_id=w.tenant_id AND sb.workspace_id=w.id AND sb.workspace_lease_id=w.writer_lease_id
 AND so.kind='sandbox.workspace_checkpoint' AND so.status IN ('pending','running')) THEN 'saving'
 WHEN w.checkpoint_error IS NOT NULL THEN 'failed' ELSE 'idle' END,
	w.prepared_plan_id,w.git_state<>'[]'::jsonb,
	(SELECT jsonb_agg(jsonb_build_object(
		'repository_id',g.repository_id,'mount_path',source->>'mount_path',
		'head_oid',coalesce(coalesce(local_state->'archive',g.archive)->>'head_oid',''),
		'branch_ref',coalesce(coalesce(local_state->'archive',g.archive)->>'branch_ref',''))
		ORDER BY source->>'mount_path')
	FROM project_revision_manifests base
	CROSS JOIN LATERAL jsonb_array_elements(base.items) source
	JOIN repository_revisions g ON g.tenant_id=base.tenant_id AND g.project_id=base.project_id
		AND g.repository_id=source->>'project_repository_id' AND g.id=source->>'source_revision_id'
	LEFT JOIN LATERAL jsonb_array_elements(w.git_state) local_state ON local_state->>'repository_id'=g.repository_id
	WHERE base.tenant_id=w.tenant_id AND base.project_id=w.project_id AND base.id=w.base_revision_id
		AND source->>'source_type'='git')`

const workspaceFields = workspaceSummaryFields + `,w.files,w.writer_lease_id,w.private_owner_id,w.git_state`

const readPrivateWorkspace = `(w.private_owner_id IS NULL OR w.private_owner_id=$2)`

const workspaceJoins = `FROM workspaces w JOIN projects p ON p.tenant_id=w.tenant_id AND p.id=w.project_id
	LEFT JOIN workspace_checkpoints c ON c.tenant_id=w.tenant_id AND c.project_id=w.project_id AND c.workspace_id=w.id AND c.id=w.last_checkpoint_id`

func scanWorkspace(row pgx.Row) (workspaceRecord, error) {
	var w workspaceRecord
	var gitDirty bool
	err := row.Scan(&w.ID, &w.ProjectID, &w.Name, &w.BaseRevisionID, &w.Version, &w.CurrentGeneration, &w.CheckpointGeneration,
		&w.LastCheckpointID, &w.WriterID, &w.WriterExpiresAt, &w.WriterEpoch, &w.UpdatedAt, &w.FileDigest, &w.BaseDigest,
		&w.CheckpointError, &w.CheckpointFailedAt, &w.UnconfirmedSince, &w.UnconfirmedUntil, &w.RecoveryReason, &w.UnconfirmedGeneration, &w.SaveState, &w.PreparedPlanID, &gitDirty, &w.GitHeads, &w.Files, &w.WriterLease, &w.PrivateOwner, &w.Git)
	if err != nil {
		return workspaceRecord{}, visibleError(err)
	}
	w.DirtyState, w.Durability = "clean", "none"
	if w.CheckpointError != nil {
		w.DirtyState = "unknown"
	}
	if w.FileDigest != w.BaseDigest || gitDirty {
		w.DirtyState = "dirty"
	}
	if w.LastCheckpointID != nil {
		w.Durability = "saved_local"
		scope := "host_local"
		w.DurabilityScope = &scope
	}
	return w, nil
}

func readWorkspace(ctx context.Context, query queryRow, actor Actor, id string, lock bool) (workspaceRecord, error) {
	statement := `SELECT ` + workspaceFields + ` ` + workspaceJoins + ` WHERE w.tenant_id=$1 AND w.id=$4 AND p.state<>'deleted' AND ` + readProjectPermission + ` AND ` + readPrivateWorkspace
	if lock {
		statement += ` FOR NO KEY UPDATE OF w`
	}
	return scanWorkspace(query.QueryRow(ctx, statement, actor.TenantID, actor.UserID, actor.Role, id))
}

func workspaceWrite(ctx context.Context, tx pgx.Tx, actor Actor, id string) error {
	var projectID string
	err := tx.QueryRow(ctx, `SELECT w.project_id FROM workspaces w WHERE w.tenant_id=$1 AND w.id=$3 AND `+readPrivateWorkspace, actor.TenantID, actor.UserID, id).Scan(&projectID)
	if err != nil {
		return visibleError(err)
	}
	return authorizeProject(ctx, tx, actor, projectID, ` FOR SHARE OF p`)
}

func (s *Service) GetWorkspace(ctx context.Context, actor Actor, id string) (Workspace, error) {
	if !ValidID(id) {
		return Workspace{}, Invalid("Invalid workspace ID.")
	}
	w, err := readWorkspace(ctx, s.pool, actor, id, false)
	return w.Workspace, err
}

type WorkspacePage struct {
	Items      []Workspace `json:"items"`
	NextCursor *string     `json:"next_cursor"`
}

func (s *Service) ListWorkspaces(ctx context.Context, actor Actor, project, cursor string, limit int) (WorkspacePage, error) {
	return listWorkspaces(ctx, s.pool, actor, project, "", cursor, limit)
}

func (s *Service) ListSessionWorkspaces(ctx context.Context, actor Actor, project, session, cursor string, limit int) (WorkspacePage, error) {
	if _, err := s.GetSession(ctx, actor, session); err != nil {
		return WorkspacePage{}, err
	}
	return listWorkspaces(ctx, s.pool, actor, project, session, cursor, limit)
}

func listWorkspaces(ctx context.Context, query sessionQuery, actor Actor, project, session, cursor string, limit int) (WorkspacePage, error) {
	if (project != "" && !ValidID(project)) || (cursor != "" && !ValidID(cursor)) || limit < 1 || limit > 200 {
		return WorkspacePage{}, Invalid("Invalid workspace filters.")
	}
	rows, err := query.Query(ctx, `SELECT `+workspaceSummaryFields+`,NULL::jsonb,NULL::text,NULL::text,NULL::jsonb `+workspaceJoins+` WHERE w.tenant_id=$1 AND p.state<>'deleted' AND `+readProjectPermission+` AND `+readPrivateWorkspace+`
		AND ($4='' OR p.id=$4) AND w.id>$5 AND ($7='' OR EXISTS(SELECT 1 FROM session_workspaces sw
			WHERE sw.tenant_id=w.tenant_id AND sw.session_id=$7 AND sw.workspace_id=w.id))
		ORDER BY w.id LIMIT $6`, actor.TenantID, actor.UserID, actor.Role, project, cursor, limit+1, session)
	if err != nil {
		return WorkspacePage{}, err
	}
	defer rows.Close()
	page := WorkspacePage{Items: make([]Workspace, 0, limit)}
	for rows.Next() {
		if len(page.Items) == limit {
			page.NextCursor = &page.Items[len(page.Items)-1].ID
			break
		}
		w, err := scanWorkspace(rows)
		if err != nil {
			return WorkspacePage{}, err
		}
		page.Items = append(page.Items, w.Workspace)
	}
	return page, rows.Err()
}

func (s *Service) CreateWorkspace(ctx context.Context, cmd Command, project, revisionID, name string) (Workspace, error) {
	if !ValidID(project) || !ValidID(revisionID) || !validName(name, 256) {
		return Workspace{}, Invalid("A project, fixed revision and workspace name are required.")
	}
	return mutate(ctx, s, cmd, "workspace.create", [3]string{project, revisionID, name}, func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (Workspace, error) {
		revision, err := readRevision(ctx, tx, actor.TenantID, project, revisionID)
		if err != nil {
			return Workspace{}, err
		}
		files, err := projectFiles(ctx, tx, actor.TenantID, revision)
		if err != nil {
			return Workspace{}, err
		}
		if err := s.verifyManifest(ctx, tx, actor.TenantID, project, files); err != nil {
			return Workspace{}, err
		}
		digest, err := contentDigest(files)
		if err != nil {
			return Workspace{}, err
		}
		w, err := insertWorkspace(ctx, tx, actor, project, revisionID, name, files, digest, digest)
		if err != nil {
			return Workspace{}, err
		}
		return w.Workspace, record(ctx, tx, cmd, &project, nil, "workspace.create", w.ID, "prepared")
	})
}

func insertWorkspace(ctx context.Context, tx pgx.Tx, actor Actor, project, revision, name string, files []File, digest, baseDigest string) (workspaceRecord, error) {
	return insertOwnedWorkspace(ctx, tx, actor, project, revision, name, files, digest, baseDigest, nil)
}

func insertOwnedWorkspace(ctx context.Context, tx pgx.Tx, actor Actor, project, revision, name string, files []File, digest, baseDigest string, owner *string) (workspaceRecord, error) {
	id := NewID("ws")
	if _, err := tx.Exec(ctx, `INSERT INTO workspaces(tenant_id,id,project_id,name,base_revision_id,files,file_digest,base_digest,private_owner_id)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, actor.TenantID, id, project, name, revision, files, digest, baseDigest, owner); err != nil {
		return workspaceRecord{}, err
	}
	return readWorkspace(ctx, tx, actor, id, false)
}

func (w workspaceRecord) fence(actor Actor, fence WriteFence) error {
	if w.WriterID == nil || w.WriterLease == nil || *w.WriterID != actor.UserID || *w.WriterLease != fence.LeaseID || w.WriterEpoch != fence.Epoch {
		return conflicts("WORKSPACE_BUSY", "A current writer lease and fencing epoch are required.")
	}
	return nil
}

func (s *Service) AcquireWorkspaceLease(ctx context.Context, cmd Command, id string, ttl int, renew *WriteFence) (Lease, error) {
	if !ValidID(id) || ttl < 1 || ttl > 600 {
		return Lease{}, Invalid("Lease duration must be 1 to 600 seconds.")
	}
	return mutate(ctx, s, cmd, "workspace.lease", []any{id, ttl, renew}, func(tx pgx.Tx, actor Actor) error {
		return workspaceWrite(ctx, tx, actor, id)
	}, func(tx pgx.Tx, actor Actor) (Lease, error) {
		w, err := readWorkspace(ctx, tx, actor, id, true)
		if err != nil {
			return Lease{}, err
		}
		if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, id); err != nil {
			return Lease{}, err
		}
		if err := checkWorkspaceReleased(ctx, tx, actor.TenantID, id); err != nil {
			return Lease{}, err
		}
		lease := Lease{ID: NewID("lease"), Epoch: w.WriterEpoch + 1, WorkspaceID: id, Generation: w.CurrentGeneration}
		if renew != nil {
			if err := w.fence(actor, *renew); err != nil {
				return Lease{}, err
			}
			lease.ID, lease.Epoch = renew.LeaseID, renew.Epoch
		} else if w.WriterID != nil {
			return Lease{}, conflicts("WORKSPACE_BUSY", "The workspace already has a current writer.")
		}
		if err := tx.QueryRow(ctx, `UPDATE workspaces SET writer_id=$3,writer_lease_id=$4,writer_epoch=$5,
			writer_expires_at=clock_timestamp()+($6::integer*interval '1 second'),version=version+1,updated_at=now()
			WHERE tenant_id=$1 AND id=$2 RETURNING writer_expires_at,version`, actor.TenantID, id, actor.UserID, lease.ID, lease.Epoch, ttl).
			Scan(&lease.ExpiresAt, &lease.Version); err != nil {
			return Lease{}, err
		}
		return lease, record(ctx, tx, cmd, &w.ProjectID, nil, "workspace.lease", id, "held")
	})
}

func (s *Service) ReleaseWorkspaceLease(ctx context.Context, cmd Command, id string, fence WriteFence) (Workspace, error) {
	if !ValidID(id) {
		return Workspace{}, Invalid("Invalid workspace ID.")
	}
	return mutate(ctx, s, cmd, "workspace.lease.release", []any{id, fence}, func(tx pgx.Tx, actor Actor) error {
		return workspaceWrite(ctx, tx, actor, id)
	}, func(tx pgx.Tx, actor Actor) (Workspace, error) {
		w, err := readWorkspace(ctx, tx, actor, id, true)
		if err != nil {
			return Workspace{}, err
		}
		if err := w.fence(actor, fence); err != nil {
			return Workspace{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE workspaces SET writer_id=NULL,writer_lease_id=NULL,writer_expires_at=NULL,version=version+1,updated_at=now()
			WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id); err != nil {
			return Workspace{}, err
		}
		w, err = readWorkspace(ctx, tx, actor, id, false)
		if err != nil {
			return Workspace{}, err
		}
		return w.Workspace, record(ctx, tx, cmd, &w.ProjectID, nil, "workspace.lease.release", id, "released")
	})
}

func (s *Service) EditWorkspace(ctx context.Context, cmd Command, id string, edit WorkspaceEdit) (Workspace, error) {
	if !ValidID(id) || len(edit.Changes) == 0 {
		return Workspace{}, Invalid("A workspace and at least one edit are required.")
	}
	return mutate(ctx, s, cmd, "workspace.edit", []any{id, edit}, func(tx pgx.Tx, actor Actor) error {
		return workspaceWrite(ctx, tx, actor, id)
	}, func(tx pgx.Tx, actor Actor) (Workspace, error) {
		w, err := readWorkspace(ctx, tx, actor, id, true)
		if err != nil {
			return Workspace{}, err
		}
		if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, id); err != nil {
			return Workspace{}, err
		}
		if err := w.fence(actor, edit.WriteFence); err != nil {
			return Workspace{}, err
		}
		if w.CurrentGeneration != edit.ExpectedGeneration {
			return Workspace{}, StaleVersion()
		}
		files, _, err := applyChanges(w.Files, edit.Changes)
		if err != nil {
			return Workspace{}, err
		}
		if err := s.verifyManifest(ctx, tx, actor.TenantID, w.ProjectID, files); err != nil {
			return Workspace{}, err
		}
		digest, err := contentDigest(files)
		if err != nil {
			return Workspace{}, err
		}
		if digest == w.FileDigest {
			return w.Workspace, nil
		}
		tag, err := tx.Exec(ctx, `UPDATE workspaces SET files=$3,file_digest=$4,generation=generation+1,version=version+1,updated_at=now()
			WHERE tenant_id=$1 AND id=$2 AND writer_expires_at>clock_timestamp()`, actor.TenantID, id, files, digest)
		if err != nil {
			return Workspace{}, err
		}
		if tag.RowsAffected() == 0 {
			return Workspace{}, conflicts("WORKSPACE_BUSY", "The write lease expired before publication.")
		}
		w, err = readWorkspace(ctx, tx, actor, id, false)
		if err != nil {
			return Workspace{}, err
		}
		return w.Workspace, record(ctx, tx, cmd, &w.ProjectID, nil, "workspace.edit", id, w.DirtyState)
	})
}

func (s *Service) WorkspaceManifest(ctx context.Context, actor Actor, id string) ([]File, error) {
	if !ValidID(id) {
		return nil, Invalid("Invalid workspace ID.")
	}
	w, err := readWorkspace(ctx, s.pool, actor, id, false)
	return w.Files, err
}

var errSnapshotDigest = errors.New("checkpoint manifest digest does not match its stored file list")
