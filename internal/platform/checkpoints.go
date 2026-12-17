package platform

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

type Checkpoint struct {
	ID               string              `json:"checkpoint_id"`
	WorkspaceID      string              `json:"workspace_id"`
	ProjectID        string              `json:"project_id"`
	BaseRevisionID   string              `json:"project_revision_manifest_id"`
	Generation       int                 `json:"checkpoint_generation"`
	WorkspaceVersion int                 `json:"workspace_version,omitempty"`
	ManifestDigest   string              `json:"manifest_digest"`
	Durability       string              `json:"durability"`
	DurabilityScope  string              `json:"durability_scope"`
	CreatedAt        time.Time           `json:"created_at"`
	Files            []File              `json:"-"`
	Git              []workspaceGitState `json:"-"`
}

func saveCheckpoint(ctx context.Context, tx pgx.Tx, actor Actor, w workspaceRecord, writer *WriteFence) (Checkpoint, error) {
	return saveSelectedCheckpoint(ctx, tx, actor, w, writer, true)
}

// Partial Guest exports cannot clear a previously reported recovery gap.
func saveSelectedCheckpoint(ctx context.Context, tx pgx.Tx, actor Actor, w workspaceRecord, writer *WriteFence, complete bool) (Checkpoint, error) {
	digest, err := contentDigest(w.Files)
	if err != nil {
		return Checkpoint{}, err
	}
	if digest != w.FileDigest {
		return Checkpoint{}, errSnapshotDigest
	}
	c := Checkpoint{ID: NewID("cp"), WorkspaceID: w.ID, ProjectID: w.ProjectID, BaseRevisionID: w.BaseRevisionID,
		Generation: w.CurrentGeneration, ManifestDigest: w.FileDigest, Durability: "saved_local", DurabilityScope: "host_local", Git: w.Git}
	if err := tx.QueryRow(ctx, `INSERT INTO workspace_checkpoints(tenant_id,project_id,workspace_id,id,generation,files,manifest_digest,base_revision_id,git_state)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,COALESCE($9::jsonb,'[]')) RETURNING created_at`, actor.TenantID, c.ProjectID, w.ID, c.ID, c.Generation, w.Files, c.ManifestDigest, c.BaseRevisionID, w.Git).
		Scan(&c.CreatedAt); err != nil {
		return Checkpoint{}, err
	}
	var leaseID *string
	epoch := w.WriterEpoch
	if writer != nil {
		leaseID, epoch = &writer.LeaseID, writer.Epoch
	}
	err = tx.QueryRow(ctx, `UPDATE workspaces SET last_checkpoint_id=$3,
    checkpoint_error=CASE WHEN NOT $10 THEN checkpoint_error END,checkpoint_failed_at=CASE WHEN NOT $10 THEN checkpoint_failed_at END,
    recovery_reason=CASE WHEN NOT $10 THEN recovery_reason END,unconfirmed_generation=CASE WHEN NOT $10 THEN unconfirmed_generation END,
    unconfirmed_since=CASE WHEN NOT $10 THEN unconfirmed_since END,unconfirmed_until=CASE WHEN NOT $10 THEN unconfirmed_until END,version=version+1,updated_at=now()
		WHERE tenant_id=$1 AND id=$2 AND version=$4 AND generation=$5 AND file_digest=$6 AND writer_epoch=$7
		AND (($9::text IS NULL AND (writer_expires_at IS NULL OR writer_expires_at<=clock_timestamp()))
		OR (writer_id=$8 AND writer_lease_id=$9 AND writer_expires_at>clock_timestamp())) RETURNING version`,
		actor.TenantID, w.ID, c.ID, w.Version, w.CurrentGeneration, w.FileDigest, epoch, actor.UserID, leaseID, complete).Scan(&c.WorkspaceVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return Checkpoint{}, conflicts("WORKSPACE_BUSY", "The workspace generation or writer lease changed before checkpoint publication.")
	}
	return c, err
}

func (s *Service) CheckpointWorkspace(ctx context.Context, cmd Command, id, target string, version int, writer *WriteFence) (Checkpoint, error) {
	result, err := s.requestWorkspaceCheckpoint(ctx, cmd, id, target, version, writer, true, false, false)
	return result.Checkpoint, err
}

type WorkspaceCheckpointResult struct {
	Checkpoint
	Operation *Operation `json:"operation,omitempty"`
}

func (s *Service) RequestWorkspaceCheckpoint(ctx context.Context, cmd Command, id, target string, version int, writer *WriteFence, includeNew, operationOnly bool) (WorkspaceCheckpointResult, error) {
	return s.requestWorkspaceCheckpoint(ctx, cmd, id, target, version, writer, includeNew, operationOnly, true)
}

func (s *Service) requestWorkspaceCheckpoint(ctx context.Context, cmd Command, id, target string, version int, writer *WriteFence, includeNew, operationOnly, allowGuest bool) (WorkspaceCheckpointResult, error) {
	if !ValidID(id) || target == "" {
		return WorkspaceCheckpointResult{}, Invalid("A workspace and durability target are required.")
	}
	if target != "host_local" {
		return WorkspaceCheckpointResult{}, Unsupported("This storage backend provides host-local checkpoint durability.")
	}
	input := []any{id, target, version, writer}
	if !includeNew || operationOnly {
		input = append(input, includeNew, operationOnly)
	}
	return mutate(ctx, s, cmd, "workspace.checkpoint", input, func(tx pgx.Tx, actor Actor) error {
		return workspaceWrite(ctx, tx, actor, id)
	}, func(tx pgx.Tx, actor Actor) (WorkspaceCheckpointResult, error) {
		result := WorkspaceCheckpointResult{}
		before, err := readWorkspace(ctx, tx, actor, id, false)
		if err != nil {
			return result, err
		}
		box, err := workspaceSandbox(ctx, tx, actor, before)
		if err != nil {
			return result, err
		}
		w, err := readWorkspace(ctx, tx, actor, id, true)
		if err != nil {
			return result, err
		}
		if w.Version != version {
			return result, StaleVersion()
		}
		if before.WriterEpoch != w.WriterEpoch || valueOrEmpty(before.WriterLease) != valueOrEmpty(w.WriterLease) {
			return result, StaleVersion()
		}
		if box != nil {
			if !allowGuest {
				return result, conflicts("WORKSPACE_BUSY", "Use the owning Sandbox to obtain a current Guest checkpoint.")
			}
			if writer != nil {
				if err := w.fence(actor, *writer); err != nil {
					return result, err
				}
			}
			op, err := s.enqueueGuestCheckpoint(ctx, tx, cmd, actor, *box, guestCheckpointRequest{IncludeNew: includeNew})
			result.Operation = &op
			return result, err
		}
		if w.WriterID != nil || writer != nil {
			if writer == nil {
				return result, conflicts("WORKSPACE_BUSY", "The checkpoint needs the current writer lease.")
			}
			if err := w.fence(actor, *writer); err != nil {
				return result, err
			}
		}
		if err := s.verifyManifest(ctx, tx, actor.TenantID, w.ProjectID, w.Files); err != nil {
			return result, err
		}
		c, err := saveCheckpoint(ctx, tx, actor, w, writer)
		if err != nil {
			return result, err
		}
		result.Checkpoint = c
		if operationOnly {
			op, err := completedWorkspaceCheckpoint(ctx, tx, cmd, actor, c)
			if err != nil {
				return result, err
			}
			result.Operation = &op
		}
		return result, record(ctx, tx, cmd, &w.ProjectID, nil, "workspace.checkpoint", c.ID, "saved_local")
	})
}

func readCheckpoint(ctx context.Context, query queryRow, actor Actor, w workspaceRecord, id string) (Checkpoint, error) {
	checkpoint := Checkpoint{ID: id, WorkspaceID: w.ID, ProjectID: w.ProjectID, Durability: "saved_local", DurabilityScope: "host_local"}
	err := query.QueryRow(ctx, `SELECT generation,files,manifest_digest,base_revision_id,created_at,git_state FROM workspace_checkpoints
		WHERE tenant_id=$1 AND project_id=$2 AND workspace_id=$3 AND id=$4`, actor.TenantID, w.ProjectID, w.ID, id).
		Scan(&checkpoint.Generation, &checkpoint.Files, &checkpoint.ManifestDigest, &checkpoint.BaseRevisionID, &checkpoint.CreatedAt, &checkpoint.Git)
	return checkpoint, visibleError(err)
}

type WorkspaceCheckpointPage struct {
	Items      []Checkpoint `json:"items"`
	NextCursor *string      `json:"next_cursor"`
}

func (s *Service) ListWorkspaceCheckpoints(ctx context.Context, actor Actor, id, cursor string, limit int) (WorkspaceCheckpointPage, error) {
	if !ValidID(id) || cursor != "" && !ValidID(cursor) || limit < 1 || limit > 200 {
		return WorkspaceCheckpointPage{}, Invalid("Invalid workspace checkpoint filters.")
	}
	w, err := readWorkspace(ctx, s.pool, actor, id, false)
	if err != nil {
		return WorkspaceCheckpointPage{}, err
	}
	var cutoff *time.Time
	var generation int
	if cursor != "" {
		var stamp time.Time
		err := s.pool.QueryRow(ctx, `SELECT generation,created_at FROM workspace_checkpoints WHERE tenant_id=$1 AND project_id=$2 AND workspace_id=$3 AND id=$4`,
			actor.TenantID, w.ProjectID, w.ID, cursor).Scan(&generation, &stamp)
		if err != nil {
			return WorkspaceCheckpointPage{}, visibleError(err)
		}
		cutoff = &stamp
	}
	rows, err := s.pool.Query(ctx, `SELECT id,generation,base_revision_id,manifest_digest,created_at FROM workspace_checkpoints
		WHERE tenant_id=$1 AND project_id=$2 AND workspace_id=$3 AND ($4::timestamptz IS NULL OR (generation,created_at,id)<($5,$4,$6))
		ORDER BY generation DESC,created_at DESC,id DESC LIMIT $7`, actor.TenantID, w.ProjectID, w.ID, cutoff, generation, cursor, limit+1)
	if err != nil {
		return WorkspaceCheckpointPage{}, err
	}
	defer rows.Close()
	result := WorkspaceCheckpointPage{Items: make([]Checkpoint, 0, limit)}
	for rows.Next() {
		if len(result.Items) == limit {
			last := result.Items[limit-1].ID
			result.NextCursor = &last
			break
		}
		c := Checkpoint{WorkspaceID: w.ID, ProjectID: w.ProjectID, Durability: "saved_local", DurabilityScope: "host_local"}
		if err := rows.Scan(&c.ID, &c.Generation, &c.BaseRevisionID, &c.ManifestDigest, &c.CreatedAt); err != nil {
			return WorkspaceCheckpointPage{}, err
		}
		result.Items = append(result.Items, c)
	}
	return result, rows.Err()
}

func (s *Service) RestoreWorkspace(ctx context.Context, cmd Command, id, checkpointID, name string, version int) (Workspace, error) {
	if !ValidID(id) || !ValidID(checkpointID) || !validName(name, 256) {
		return Workspace{}, Invalid("A workspace, checkpoint and new workspace name are required.")
	}
	return mutate(ctx, s, cmd, "workspace.restore", []any{id, checkpointID, name, version}, func(tx pgx.Tx, actor Actor) error {
		return workspaceWrite(ctx, tx, actor, id)
	}, func(tx pgx.Tx, actor Actor) (Workspace, error) {
		w, err := readWorkspace(ctx, tx, actor, id, true)
		if err != nil {
			return Workspace{}, err
		}
		if w.Version != version {
			return Workspace{}, StaleVersion()
		}
		restored, err := s.restoreWorkspaceCopy(ctx, tx, actor, w, checkpointID, name)
		if err != nil {
			return Workspace{}, err
		}
		return restored.Workspace, record(ctx, tx, cmd, &w.ProjectID, nil, "workspace.restore", restored.ID, "prepared")
	})
}

func (s *Service) restoreWorkspaceCopy(ctx context.Context, tx pgx.Tx, actor Actor, source workspaceRecord, checkpointID, name string) (workspaceRecord, error) {
	checkpoint, err := readCheckpoint(ctx, tx, actor, source, checkpointID)
	if err != nil {
		return workspaceRecord{}, err
	}
	digest, err := contentDigest(checkpoint.Files)
	if err != nil {
		return workspaceRecord{}, err
	}
	if digest != checkpoint.ManifestDigest {
		return workspaceRecord{}, errSnapshotDigest
	}
	if err := s.verifyManifest(ctx, tx, actor.TenantID, source.ProjectID, checkpoint.Files); err != nil {
		return workspaceRecord{}, err
	}
	baseDigest := source.BaseDigest
	if checkpoint.BaseRevisionID != source.BaseRevisionID {
		revision, err := readRevision(ctx, tx, actor.TenantID, source.ProjectID, checkpoint.BaseRevisionID)
		if err != nil {
			return workspaceRecord{}, err
		}
		files, err := projectFiles(ctx, tx, actor.TenantID, revision)
		if err != nil {
			return workspaceRecord{}, err
		}
		baseDigest, err = contentDigest(files)
		if err != nil {
			return workspaceRecord{}, err
		}
	}
	restored, err := insertOwnedWorkspace(ctx, tx, actor, source.ProjectID, checkpoint.BaseRevisionID, name, checkpoint.Files,
		checkpoint.ManifestDigest, baseDigest, source.PrivateOwner)
	if err != nil {
		return workspaceRecord{}, err
	}
	if err := assignRestoredGit(ctx, tx, actor, &restored, checkpoint.Git); err != nil {
		return workspaceRecord{}, err
	}
	if _, err := saveCheckpoint(ctx, tx, actor, restored, nil); err != nil {
		return workspaceRecord{}, err
	}
	return readWorkspace(ctx, tx, actor, restored.ID, false)
}

type WorkspaceDiff struct {
	WorkspaceID  string   `json:"workspace_id"`
	BaseRevision string   `json:"base_revision"`
	Generation   int      `json:"generation"`
	Changed      []File   `json:"changed_files"`
	Deleted      []string `json:"deleted_files"`
	Truncated    bool     `json:"truncated"`
}

func (s *Service) DiffWorkspace(ctx context.Context, actor Actor, id, baseRevision string, maxBytes int) (WorkspaceDiff, error) {
	if !ValidID(id) || (baseRevision != "" && !ValidID(baseRevision)) || maxBytes < 1024 || maxBytes > 8<<20 {
		return WorkspaceDiff{}, Invalid("Invalid diff request.")
	}
	w, err := readWorkspace(ctx, s.pool, actor, id, false)
	if err != nil {
		return WorkspaceDiff{}, err
	}
	if baseRevision == "" {
		baseRevision = w.BaseRevisionID
	}
	baseline, err := readRevision(ctx, s.pool, actor.TenantID, w.ProjectID, baseRevision)
	if err != nil {
		return WorkspaceDiff{}, err
	}
	files, err := projectFiles(ctx, s.pool, actor.TenantID, baseline)
	if err != nil {
		return WorkspaceDiff{}, err
	}
	base := fileIndex(files)
	result := WorkspaceDiff{WorkspaceID: id, BaseRevision: baseRevision, Generation: w.CurrentGeneration, Changed: make([]File, 0), Deleted: make([]string, 0)}
	for _, file := range w.Files {
		previous, exists := base[file.Path]
		delete(base, file.Path)
		if exists && reflect.DeepEqual(file, previous) {
			continue
		}
		encoded, err := json.Marshal(file)
		if err != nil {
			return WorkspaceDiff{}, err
		}
		maxBytes -= len(encoded) + 1
		if maxBytes < 0 {
			result.Truncated = true
			continue
		}
		result.Changed = append(result.Changed, file)
	}
	deleted := make([]string, 0, len(base))
	for path := range base {
		deleted = append(deleted, path)
	}
	sort.Strings(deleted)
	for _, path := range deleted {
		encoded, err := json.Marshal(path)
		if err != nil {
			return WorkspaceDiff{}, err
		}
		maxBytes -= len(encoded) + 1
		if maxBytes < 0 {
			result.Truncated = true
			break
		}
		result.Deleted = append(result.Deleted, path)
	}
	return result, nil
}
