package platform

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const knowledgeIndexerVersion = "runisle-text-v2"

type KnowledgeEntry struct {
	ID             string    `json:"entry_id"`
	ProjectID      string    `json:"project_id"`
	Revision       string    `json:"revision"`
	RevisionID     string    `json:"project_revision_manifest_id"`
	SourceID       string    `json:"source_id"`
	SourceRevision string    `json:"source_revision_id"`
	Workspace      *string   `json:"workspace_id"`
	Checkpoint     *string   `json:"checkpoint_id"`
	Path           string    `json:"path"`
	Digest         string    `json:"content_sha256"`
	Kind           string    `json:"source_type"`
	LineStart      int       `json:"line_start"`
	LineEnd        int       `json:"line_end"`
	Excerpt        string    `json:"excerpt"`
	IndexedAt      time.Time `json:"indexed_at"`
	Stale          bool      `json:"stale"`
}

type KnowledgePage struct {
	Items []KnowledgeEntry `json:"items"`
	Next  *string          `json:"next_cursor"`
}

type knowledgeScope struct {
	project, revision, source, workspace, checkpoint string
}

func decodeKnowledgeScope(a environmentArgs) (knowledgeScope, error) {
	k := knowledgeScope{project: a.text("project_id"), revision: a.text("revision"), source: a.text("source_id"),
		workspace: a.text("workspace_id"), checkpoint: a.text("checkpoint_id")}
	other := a.text("project_revision_manifest_id")
	if !ValidID(k.project) || !ValidID(k.revision) || (other != "" && other != k.revision) ||
		(k.source != "" && !ValidID(k.source)) || ((k.workspace == "") != (k.checkpoint == "")) ||
		(k.workspace != "" && (!ValidID(k.workspace) || !ValidID(k.checkpoint))) {
		return k, Invalid("Use one fixed project revision and, for a saved workspace, its workspace and checkpoint IDs.")
	}
	return k, nil
}

func (s *Service) KnowledgeAction(ctx context.Context, cmd Command, name string, fields map[string]any) (any, error) {
	a := environmentArgs(fields)
	switch name {
	case "project_index_build":
		return s.buildKnowledgeIndex(ctx, cmd, a)
	case "project_knowledge_search":
		return s.searchKnowledge(ctx, cmd.Actor, a)
	case "project_knowledge_get":
		return s.getKnowledge(ctx, cmd.Actor, a.text("project_id"), a.text("entry_id"))
	case "project_index_delete":
		return s.deleteKnowledgeIndex(ctx, cmd, a)
	default:
		return nil, Unsupported("The requested project knowledge action is unavailable.")
	}
}

func knowledgeIndexVersion(ctx context.Context, query queryRow, actor Actor, project string, expected *int) error {
	var version int
	var state string
	err := query.QueryRow(ctx, `SELECT version,state FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, project).Scan(&version, &state)
	if err != nil {
		return visibleError(err)
	}
	if state != "active" {
		return conflicts("INVALID_STATE", "The project is no longer active.")
	}
	if expected != nil && version != *expected {
		return StaleVersion()
	}
	return nil
}

func (s *Service) buildKnowledgeIndex(ctx context.Context, cmd Command, a environmentArgs) (Operation, error) {
	k, err := decodeKnowledgeScope(a)
	if err != nil {
		return Operation{}, err
	}
	kinds, err := environmentDecode[[]string](a, "index_kinds")
	if err != nil {
		return Operation{}, err
	}
	slices.Sort(kinds)
	kinds = slices.Compact(kinds)
	if len(kinds) == 0 {
		return Operation{}, Invalid("Select at least one project index kind.")
	}
	for _, kind := range kinds {
		if !slices.Contains([]string{"text", "documents", "dependencies", "symbols", "task_records"}, kind) {
			return Operation{}, Invalid("Unsupported index kind.")
		}
	}
	version := a.int("expected_version")
	return mutate(ctx, s, cmd, "knowledge.build", []any{k.project, k.revision, k.source, k.workspace, k.checkpoint, kinds, version},
		func(tx pgx.Tx, actor Actor) error {
			return authorizeProjectWrite(ctx, tx, actor, k.project)
		}, func(tx pgx.Tx, actor Actor) (Operation, error) {
			if err := knowledgeIndexVersion(ctx, tx, actor, k.project, version); err != nil {
				return Operation{}, err
			}
			input, err := s.knowledgeInputs(ctx, tx, actor, k, kinds)
			if err != nil {
				return Operation{}, err
			}
			index := NewID("knowledge")
			owner := ""
			if k.workspace != "" || slices.Contains(kinds, "task_records") {
				owner = actor.UserID
			}
			if _, err := tx.Exec(ctx, `DELETE FROM project_knowledge_indexes WHERE tenant_id=$1 AND project_id=$2 AND revision_id=$3
				AND COALESCE(owner_id,'')=$4 AND COALESCE(workspace_id,'')=$5 AND COALESCE(checkpoint_id,'')=$6 AND source_id=$7 AND kinds=$8`,
				actor.TenantID, k.project, k.revision, owner, k.workspace, k.checkpoint, k.source, kinds); err != nil {
				return Operation{}, err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO project_knowledge_indexes(tenant_id,project_id,id,revision_id,owner_id,workspace_id,checkpoint_id,source_id,kinds,indexer_version)
				VALUES($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,''),NULLIF($7,''),$8,$9,$10)`, actor.TenantID, k.project, index,
				k.revision, owner, k.workspace, k.checkpoint, k.source, kinds, knowledgeIndexerVersion); err != nil {
				return Operation{}, err
			}
			if err := insertKnowledgeEntries(ctx, tx, actor.TenantID, k.project, index, input); err != nil {
				return Operation{}, err
			}
			return knowledgeOperation(ctx, tx, cmd, actor, k.project, index, "knowledge.build", "")
		})
}

func insertKnowledgeEntries(ctx context.Context, tx pgx.Tx, tenant, project, index string, entries []KnowledgeEntry) error {
	for batch := range slices.Chunk(entries, 128) {
		rows := make([][]any, 0, len(batch))
		for _, entry := range batch {
			rows = append(rows, []any{tenant, project, index, entry.ID, entry.SourceID, entry.SourceRevision, entry.Path,
				entry.Digest, entry.Kind, entry.LineStart, entry.LineEnd, entry.Excerpt})
		}
		columns := []string{"tenant_id", "project_id", "index_id", "id", "source_id", "source_revision_id", "path", "content_sha256",
			"source_type", "line_start", "line_end", "excerpt"}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"project_knowledge_entries"}, columns, pgx.CopyFromRows(rows)); err != nil {
			return err
		}
	}
	return nil
}

const knowledgeJoin = ` FROM project_knowledge_entries e
	JOIN project_knowledge_indexes i ON (e.tenant_id,e.project_id,e.index_id)=(i.tenant_id,i.project_id,i.id)
	JOIN projects p ON (p.tenant_id,p.id)=(i.tenant_id,i.project_id)
	LEFT JOIN workspaces w ON (i.tenant_id,i.workspace_id)=(w.tenant_id,w.id)`
const knowledgeVisibility = ` WHERE i.tenant_id=$1 AND p.id=$4 AND p.state NOT IN ('deleting','deleted')
	AND (i.owner_id IS NULL OR i.owner_id=$2)
	AND (NOT ('task_records'=ANY(i.kinds)) OR i.owner_id=$2) AND ` + readPrivateWorkspace + ` AND ` + readProjectPermission

// Older indexes predate full-file credential screening. Authorized users can
// still see the index metadata and replace it from its original pinned input.
const knowledgeEntryVisibility = knowledgeVisibility + ` AND i.indexer_version='` + knowledgeIndexerVersion + `'
	AND (e.source_type<>'task_record' OR (i.owner_id=$2 AND EXISTS(
		SELECT 1 FROM agent_tasks t WHERE (t.tenant_id,t.project_id,t.id)=(i.tenant_id,i.project_id,e.source_id)
		AND t.owner_id=$2 AND t.base_revision_id=i.revision_id)))`

const knowledgeFields = `e.id,e.project_id,i.revision_id,e.source_id,e.source_revision_id,i.workspace_id,i.checkpoint_id,
	e.path,e.content_sha256,e.source_type,e.line_start,e.line_end,e.excerpt,i.created_at,
	(p.state<>'active' OR CASE WHEN i.workspace_id IS NULL THEN p.current_revision_id IS DISTINCT FROM i.revision_id
	ELSE w.last_checkpoint_id IS DISTINCT FROM i.checkpoint_id OR w.generation IS DISTINCT FROM
		(SELECT c.generation FROM workspace_checkpoints c WHERE c.tenant_id=i.tenant_id AND c.project_id=i.project_id
			AND c.workspace_id=i.workspace_id AND c.id=i.checkpoint_id) END
	OR (e.source_type='task_record' AND NOT EXISTS(SELECT 1 FROM agent_tasks t WHERE t.tenant_id=i.tenant_id
		AND t.project_id=i.project_id AND t.id=e.source_id AND ('version-'||t.version)=e.source_revision_id))
	OR (e.source_type='test_result' AND NOT EXISTS(SELECT 1 FROM test_runs r WHERE r.tenant_id=i.tenant_id
		AND r.project_id=i.project_id AND r.id=e.source_id AND ('version-'||(r.result->>'version'))=e.source_revision_id)))`

func scanKnowledgeEntry(row pgx.Row) (KnowledgeEntry, error) {
	var e KnowledgeEntry
	err := row.Scan(&e.ID, &e.ProjectID, &e.Revision, &e.SourceID, &e.SourceRevision, &e.Workspace, &e.Checkpoint,
		&e.Path, &e.Digest, &e.Kind, &e.LineStart, &e.LineEnd, &e.Excerpt, &e.IndexedAt, &e.Stale)
	e.RevisionID = e.Revision
	return e, visibleError(err)
}

func (s *Service) searchKnowledge(ctx context.Context, actor Actor, a environmentArgs) (KnowledgePage, error) {
	k, err := decodeKnowledgeScope(a)
	if err != nil {
		return KnowledgePage{}, err
	}
	out := KnowledgePage{Items: []KnowledgeEntry{}}
	query := strings.TrimSpace(a.text("query"))
	limit := a.num("limit", 50)
	if !validName(query, 4096) || limit < 1 || limit > 200 {
		return out, Invalid("A search term and valid pagination are required.")
	}
	if err := readEnvironmentProject(ctx, s.pool, actor, k.project); err != nil {
		return out, err
	}
	if k.workspace != "" {
		w, err := readWorkspace(ctx, s.pool, actor, k.workspace, false)
		if err != nil {
			return out, err
		}
		if w.ProjectID != k.project || w.BaseRevisionID != k.revision {
			return out, NotFound()
		}
	}
	// strpos treats percent and underscore as literal terms.
	rows, err := s.pool.Query(ctx, `SELECT `+knowledgeFields+knowledgeJoin+knowledgeEntryVisibility+`
		AND i.revision_id=$5 AND COALESCE(i.workspace_id,'')=$6 AND COALESCE(i.checkpoint_id,'')=$7
		AND ($8='' OR e.source_id=$8) AND (strpos(lower(e.path),lower($9))>0 OR strpos(lower(e.excerpt),lower($9))>0)
		ORDER BY e.path,e.line_start,e.id LIMIT $10`, actor.TenantID, actor.UserID, actor.Role, k.project, k.revision,
		k.workspace, k.checkpoint, k.source, query, limit)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		entry, err := scanKnowledgeEntry(rows)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, entry)
	}
	return out, rows.Err()
}

func (s *Service) getKnowledge(ctx context.Context, actor Actor, project, entry string) (KnowledgeEntry, error) {
	if !ValidID(project) || !ValidID(entry) {
		return KnowledgeEntry{}, Invalid("A project and entry ID are required.")
	}
	return scanKnowledgeEntry(s.pool.QueryRow(ctx, `SELECT `+knowledgeFields+knowledgeJoin+knowledgeEntryVisibility+` AND e.id=$5`,
		actor.TenantID, actor.UserID, actor.Role, project, entry))
}

type KnowledgeIndex struct {
	ID         string    `json:"index_id"`
	Revision   string    `json:"project_revision_manifest_id"`
	Source     string    `json:"source_id,omitempty"`
	Workspace  *string   `json:"workspace_id"`
	Checkpoint *string   `json:"checkpoint_id"`
	Kinds      []string  `json:"index_kinds"`
	Version    string    `json:"indexer_version"`
	CreatedAt  time.Time `json:"indexed_at"`
	Entries    int       `json:"entry_count"`
}

type KnowledgeIndexPage struct {
	Items []KnowledgeIndex `json:"items"`
	Next  *string          `json:"next_cursor"`
}

func (s *Service) ListKnowledgeIndexes(ctx context.Context, actor Actor, project, cursor string, limit int) (KnowledgeIndexPage, error) {
	page := KnowledgeIndexPage{Items: []KnowledgeIndex{}}
	if !ValidID(project) || (cursor != "" && !ValidID(cursor)) || limit < 1 || limit > 200 {
		return page, Invalid("A project and valid index pagination are required.")
	}
	if err := readEnvironmentProject(ctx, s.pool, actor, project); err != nil {
		return page, err
	}
	rows, err := s.pool.Query(ctx, `SELECT i.id,i.revision_id,i.source_id,i.workspace_id,i.checkpoint_id,i.kinds,i.indexer_version,i.created_at,
		(SELECT count(*) FROM project_knowledge_entries e WHERE (e.tenant_id,e.project_id,e.index_id)=(i.tenant_id,i.project_id,i.id))
		FROM project_knowledge_indexes i JOIN projects p ON (p.tenant_id,p.id)=(i.tenant_id,i.project_id)
		LEFT JOIN workspaces w ON (i.tenant_id,i.workspace_id)=(w.tenant_id,w.id)`+knowledgeVisibility+`
		AND i.id>$5 ORDER BY i.id LIMIT $6`, actor.TenantID, actor.UserID, actor.Role, project, cursor, limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Items) == limit {
			page.Next = &page.Items[len(page.Items)-1].ID
			break
		}
		var i KnowledgeIndex
		if err := rows.Scan(&i.ID, &i.Revision, &i.Source, &i.Workspace, &i.Checkpoint, &i.Kinds, &i.Version, &i.CreatedAt, &i.Entries); err != nil {
			return page, err
		}
		page.Items = append(page.Items, i)
	}
	return page, rows.Err()
}

func (s *Service) deleteKnowledgeIndex(ctx context.Context, cmd Command, a environmentArgs) (Operation, error) {
	index, project, version := a.text("index_id"), a.text("project_id"), a.int("expected_version")
	if !ValidID(index) || !ValidID(project) {
		return Operation{}, Invalid("A project and index ID are required.")
	}
	var grant string
	return mutate(ctx, s, cmd, "knowledge.delete", []any{project, index, version}, func(tx pgx.Tx, actor Actor) error {
		if err := authorizeProjectWrite(ctx, tx, actor, project); err != nil {
			return err
		}
		var err error
		grant, err = knowledgeDeleteGrant(ctx, tx, actor, project)
		if err != nil {
			return err
		}
		var owner *string
		err = tx.QueryRow(ctx, `SELECT owner_id FROM project_knowledge_indexes WHERE tenant_id=$1 AND project_id=$2 AND id=$3
			AND (owner_id IS NULL OR owner_id=$4)`, actor.TenantID, project, index, actor.UserID).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) {
			// Only a previous successful deletion by the same active grant can
			// authorize receipt replay. mutate still checks the exact request hash.
			var receipt bool
			return visibleError(tx.QueryRow(ctx, `SELECT true FROM idempotency_keys i JOIN operations o
				ON (o.tenant_id,o.user_id,o.id)=(i.tenant_id,i.user_id,i.response->>'operation_id')
				WHERE i.tenant_id=$1 AND i.user_id=$2 AND i.action='knowledge.delete' AND i.idempotency_key=$3
				AND o.kind=i.action AND o.project_id=$4 AND o.resource_id=$5 AND o.key_id=$6
				AND o.status='succeeded' AND o.payload->>'delete_grant'=$7 FOR SHARE OF i,o`,
				actor.TenantID, actor.UserID, cmd.Key, project, index, actor.KeyID, grant).Scan(&receipt))
		}
		if err != nil {
			return visibleError(err)
		}
		if owner == nil {
			return requireProjectOwnerGrant(ctx, tx, actor, project)
		}
		return nil
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		if err := knowledgeIndexVersion(ctx, tx, actor, project, version); err != nil {
			return Operation{}, err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM project_knowledge_indexes WHERE tenant_id=$1 AND project_id=$2 AND id=$3
			AND (owner_id IS NULL OR owner_id=$4)`, actor.TenantID, project, index, actor.UserID)
		if err != nil {
			return Operation{}, err
		}
		if tag.RowsAffected() != 1 {
			return Operation{}, NotFound()
		}
		return knowledgeOperation(ctx, tx, cmd, actor, project, index, "knowledge.delete", grant)
	})
}

// The tenant membership and project row are already locked. Pin the editor
// grant as well so a revoked and re-added editor cannot replay an old deletion.
func knowledgeDeleteGrant(ctx context.Context, tx pgx.Tx, actor Actor, project string) (string, error) {
	var version int
	var owner bool
	if err := tx.QueryRow(ctx, `SELECT m.version,p.owner_id=$2 FROM tenant_memberships m JOIN projects p ON p.tenant_id=m.tenant_id
		WHERE m.tenant_id=$1 AND m.user_id=$2 AND p.id=$3 AND p.state='active'`, actor.TenantID, actor.UserID, project).Scan(&version, &owner); err != nil {
		return "", visibleError(err)
	}
	var editor string
	if !owner && actor.Role != "admin" {
		if err := tx.QueryRow(ctx, `SELECT secret_grant_id::text FROM project_members
			WHERE tenant_id=$1 AND user_id=$2 AND project_id=$3 AND role='editor' FOR SHARE`,
			actor.TenantID, actor.UserID, project).Scan(&editor); err != nil {
			return "", visibleError(err)
		}
	}
	return contentDigest([]any{version, actor.Role, owner, editor})
}

func knowledgeOperation(ctx context.Context, tx pgx.Tx, cmd Command, actor Actor, project, index, kind, grant string) (Operation, error) {
	payload := map[string]string{}
	if grant != "" {
		payload["delete_grant"] = grant
	}
	op, err := scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o(tenant_id,id,user_id,key_id,project_id,resource_id,kind,request_id,payload,
		status,completed_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'succeeded',now()) RETURNING `+operationFields,
		actor.TenantID, NewID("op"), actor.UserID, actor.KeyID, project, index, kind, cmd.RequestID, payload))
	if err != nil {
		return Operation{}, err
	}
	return op, record(ctx, tx, cmd, &project, &op.ID, kind, index, "succeeded")
}
