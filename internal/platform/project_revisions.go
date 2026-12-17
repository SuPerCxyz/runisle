package platform

import (
	"context"
	"errors"
	"path"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// MaxProjectSources matches the immutable revision limit in the MCP contracts.
const MaxProjectSources = 64

type RevisionItem struct {
	SourceID     string `json:"project_source_id,omitempty"`
	RepositoryID string `json:"project_repository_id,omitempty"`
	SourceType   string `json:"source_type"`
	RevisionID   string `json:"source_revision_id"`
	MountPath    string `json:"mount_path"`
}

func (item RevisionItem) InputID() string {
	if item.SourceType == "git" {
		return item.RepositoryID
	}
	return item.SourceID
}

type ProjectRevision struct {
	ID             string         `json:"project_revision_manifest_id"`
	ProjectID      string         `json:"project_id"`
	Items          []RevisionItem `json:"items"`
	ManifestDigest string         `json:"manifest_digest"`
	CreatedAt      time.Time      `json:"created_at"`
}

type SyncSource struct {
	ConnectorID    string       `json:"local_connector_id,omitempty"`
	ConnectorProof string       `json:"connector_proof,omitempty"`
	SourceID       string       `json:"source_id,omitempty"`
	SourceType     string       `json:"source_type"`
	Name           string       `json:"name,omitempty"`
	MountPath      string       `json:"mount_path"`
	BaseRevisionID *string      `json:"base_revision_id"`
	Changes        []FileChange `json:"changes"`
}

type PublishedSource struct {
	ProjectRevision
	SourceID         string   `json:"source_id"`
	SourceRevisionID string   `json:"source_revision_id"`
	Tombstones       []string `json:"tombstones"`
	ProjectVersion   int      `json:"project_version"`
}

type SourceManifest struct {
	RevisionItem
	Files      []File   `json:"files"`
	Tombstones []string `json:"tombstones"`
}

type queryRow interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func readRevision(ctx context.Context, query queryRow, tenant, project, id string) (ProjectRevision, error) {
	var result ProjectRevision
	err := query.QueryRow(ctx, `SELECT id,project_id,items,manifest_digest,created_at FROM project_revision_manifests
		WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, tenant, project, id).
		Scan(&result.ID, &result.ProjectID, &result.Items, &result.ManifestDigest, &result.CreatedAt)
	return result, visibleError(err)
}

func validSourceType(kind string) bool {
	return kind == "directory" || kind == "archive" || kind == "artifact" || kind == "test_suite"
}

func (s *Service) SyncProjectSource(ctx context.Context, cmd Command, project string, version int, input SyncSource) (PublishedSource, error) {
	if input.MountPath != "." && (!validManifestPath(input.MountPath) || drivePath(input.MountPath)) {
		return PublishedSource{}, WorkspacePathViolation()
	}
	if !ValidID(project) || !validSourceType(input.SourceType) ||
		(input.BaseRevisionID != nil && !ValidID(*input.BaseRevisionID)) || (input.SourceID != "" && !ValidID(input.SourceID)) ||
		(input.SourceID == "" && !validName(input.Name, 256)) {
		return PublishedSource{}, Invalid("Invalid project source, base revision or mount path.")
	}
	proof := input.ConnectorProof
	input.ConnectorProof = ""
	return mutate(ctx, s, cmd, "project.sync", []any{project, version, input}, func(tx pgx.Tx, actor Actor) error {
		if err := authorizeProjectWrite(ctx, tx, actor, project); err != nil {
			return err
		}
		if input.ConnectorID != "" || proof != "" {
			_, err := checkedConnector(ctx, tx, actor, input.ConnectorID, proof, ConnectorAction{Purpose: "sync", Key: cmd.Key, Project: project, Version: version, Sync: &input})
			return err
		}
		return nil
	}, func(tx pgx.Tx, actor Actor) (PublishedSource, error) {
		return s.publishSource(ctx, tx, cmd, actor, project, version, input)
	})
}

func (s *Service) publishSource(ctx context.Context, tx pgx.Tx, cmd Command, actor Actor, project string, version int, input SyncSource) (PublishedSource, error) {
	var current *string
	var actualVersion int
	var state string
	if err := tx.QueryRow(ctx, `SELECT current_revision_id,version,state FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, project).
		Scan(&current, &actualVersion, &state); err != nil {
		return PublishedSource{}, err
	}
	if actualVersion != version {
		return PublishedSource{}, StaleVersion()
	}
	if !sameRevision(current, input.BaseRevisionID) {
		return PublishedSource{}, conflicts("SYNC_CONFLICT", "The aggregate project base revision has changed.")
	}
	if state != "active" {
		return PublishedSource{}, conflicts("INVALID_STATE", "Only active projects accept content publication.")
	}
	items := make([]RevisionItem, 0)
	var currentRevision ProjectRevision
	if current != nil {
		var err error
		currentRevision, err = readRevision(ctx, tx, actor.TenantID, project, *current)
		if err != nil {
			return PublishedSource{}, err
		}
		items = currentRevision.Items
	}
	var base []File
	var parent *string
	item := RevisionItem{SourceID: input.SourceID, SourceType: input.SourceType, MountPath: input.MountPath, RevisionID: NewID("source-rev")}
	if item.SourceID == "" {
		if len(items) >= MaxProjectSources {
			return PublishedSource{}, conflicts("SOURCE_LIMIT_EXCEEDED", "A project revision can contain at most 64 sources.")
		}
		item.SourceID = NewID("source")
		if _, err := tx.Exec(ctx, `INSERT INTO project_sources(tenant_id,project_id,id,kind,name) VALUES($1,$2,$3,$4,$5)`,
			actor.TenantID, project, item.SourceID, item.SourceType, input.Name); err != nil {
			return PublishedSource{}, err
		}
	} else {
		for i := range items {
			if items[i].SourceID == item.SourceID {
				if items[i].SourceType != item.SourceType {
					return PublishedSource{}, Invalid("The source type must match the existing source.")
				}
				if item.SourceType == "directory" && len(input.Changes) == 0 && item.MountPath == items[i].MountPath {
					if err := s.verifyProjectPublication(ctx, tx, actor.TenantID, currentRevision); err != nil {
						return PublishedSource{}, err
					}
					return PublishedSource{ProjectRevision: currentRevision, SourceID: item.SourceID,
						SourceRevisionID: items[i].RevisionID, Tombstones: []string{}, ProjectVersion: version}, nil
				}
				previous := items[i].RevisionID
				parent = &previous
				items = append(items[:i], items[i+1:]...)
				break
			}
		}
		if parent == nil {
			return PublishedSource{}, NotFound()
		}
		var err error
		base, err = loadSourceFiles(ctx, tx, actor.TenantID, project, item.SourceID, *parent)
		if err != nil {
			return PublishedSource{}, err
		}
	}
	files, tombstones, err := applyChanges(base, input.Changes)
	if err != nil {
		return PublishedSource{}, err
	}
	digest, err := contentDigest(files)
	if err != nil {
		return PublishedSource{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO source_revisions(tenant_id,project_id,input_id,id,parent_id,files,tombstones,manifest_digest)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, actor.TenantID, project, item.SourceID, item.RevisionID, parent, files, tombstones, digest); err != nil {
		return PublishedSource{}, err
	}
	items = append(items, item)
	revision, err := s.updateProjectRevision(ctx, tx, actor.TenantID, project, items)
	if err != nil {
		return PublishedSource{}, err
	}
	result := PublishedSource{ProjectRevision: revision, SourceID: item.SourceID, SourceRevisionID: item.RevisionID, Tombstones: tombstones, ProjectVersion: version + 1}
	return result, record(ctx, tx, cmd, &project, nil, "project.sync", revision.ID, "published")
}

func (s *Service) updateProjectRevision(ctx context.Context, tx pgx.Tx, tenant, project string, items []RevisionItem) (ProjectRevision, error) {
	revision := ProjectRevision{ID: NewID("rev"), ProjectID: project, Items: items}
	if err := s.verifyProjectPublication(ctx, tx, tenant, revision); err != nil {
		return ProjectRevision{}, err
	}
	sort.Slice(items, func(i, j int) bool { return items[i].MountPath < items[j].MountPath })
	digest, err := contentDigest(items)
	if err != nil {
		return ProjectRevision{}, err
	}
	revision.ManifestDigest = digest
	if err := tx.QueryRow(ctx, `INSERT INTO project_revision_manifests(tenant_id,project_id,id,items,manifest_digest)
		VALUES($1,$2,$3,$4,$5) RETURNING created_at`, tenant, project, revision.ID, items, digest).Scan(&revision.CreatedAt); err != nil {
		return ProjectRevision{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE projects SET current_revision_id=$3,version=version+1,updated_at=now() WHERE tenant_id=$1 AND id=$2`,
		tenant, project, revision.ID); err != nil {
		return ProjectRevision{}, err
	}
	return revision, nil
}

func (s *Service) verifyProjectPublication(ctx context.Context, tx pgx.Tx, tenant string, revision ProjectRevision) error {
	files, err := projectFiles(ctx, tx, tenant, revision)
	if err != nil {
		return err
	}
	err = s.verifyManifest(ctx, tx, tenant, revision.ProjectID, files)
	if errors.Is(err, errObjectUnavailable) {
		return conflicts("NEEDS_SYNC", "Repair missing or corrupt content before publishing the project.")
	}
	return err
}

func sameRevision(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func loadSourceFiles(ctx context.Context, query queryRow, tenant, project, source, revision string) ([]File, error) {
	var files []File
	err := query.QueryRow(ctx, `SELECT files FROM source_revisions WHERE tenant_id=$1 AND project_id=$2 AND input_id=$3 AND id=$4`,
		tenant, project, source, revision).Scan(&files)
	return files, visibleError(err)
}

func loadRevisionItemFiles(ctx context.Context, query queryRow, tenant, project string, item RevisionItem) ([]File, error) {
	if item.SourceType == "git" {
		var files []File
		err := query.QueryRow(ctx, `SELECT files FROM repository_revisions WHERE tenant_id=$1 AND project_id=$2 AND repository_id=$3 AND id=$4`,
			tenant, project, item.RepositoryID, item.RevisionID).Scan(&files)
		return files, visibleError(err)
	}
	return loadSourceFiles(ctx, query, tenant, project, item.SourceID, item.RevisionID)
}

func projectFiles(ctx context.Context, query queryRow, tenant string, revision ProjectRevision) ([]File, error) {
	index := make(map[string]File)
	mounts := make([]string, 0, len(revision.Items))
	for _, item := range revision.Items {
		for _, mount := range mounts {
			if mountPathsOverlap(mount, item.MountPath) {
				return nil, conflicts("SYNC_CONFLICT", "Project source mounts overlap.")
			}
		}
		mounts = append(mounts, item.MountPath)
		files, err := loadRevisionItemFiles(ctx, query, tenant, revision.ProjectID, item)
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			file.Path = path.Join(item.MountPath, file.Path)
			index[file.Path] = file
		}
	}
	return sortedManifest(index)
}

func (s *Service) Revisions(ctx context.Context, actor Actor, project string, limit int, cursor string) ([]ProjectRevision, error) {
	if limit < 1 || limit > 200 || (cursor != "" && !ValidID(cursor)) {
		return nil, Invalid("Invalid revision filters.")
	}
	if _, err := s.GetProject(ctx, actor, project); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id,project_id,items,manifest_digest,created_at
		FROM project_revision_manifests WHERE tenant_id=$1 AND project_id=$2 AND id>$3 ORDER BY id LIMIT $4`, actor.TenantID, project, cursor, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ProjectRevision, 0)
	for rows.Next() {
		var revision ProjectRevision
		if err := rows.Scan(&revision.ID, &revision.ProjectID, &revision.Items, &revision.ManifestDigest, &revision.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, revision)
	}
	return result, rows.Err()
}

func (s *Service) GetRevision(ctx context.Context, actor Actor, project, id string) (ProjectRevision, error) {
	if !ValidID(id) {
		return ProjectRevision{}, Invalid("Invalid revision ID.")
	}
	if _, err := s.GetProject(ctx, actor, project); err != nil {
		return ProjectRevision{}, err
	}
	return readRevision(ctx, s.pool, actor.TenantID, project, id)
}

func (s *Service) GetSourceManifest(ctx context.Context, actor Actor, project, revisionID, sourceID string) (SourceManifest, error) {
	if !ValidID(sourceID) {
		return SourceManifest{}, Invalid("Invalid source ID.")
	}
	revision, err := s.GetRevision(ctx, actor, project, revisionID)
	if err != nil {
		return SourceManifest{}, err
	}
	for _, item := range revision.Items {
		if item.InputID() != sourceID {
			continue
		}
		manifest := SourceManifest{RevisionItem: item}
		table, key := "source_revisions", "input_id"
		if item.SourceType == "git" {
			table, key = "repository_revisions", "repository_id"
		}
		err := s.pool.QueryRow(ctx, `SELECT files,tombstones FROM `+table+` WHERE tenant_id=$1 AND project_id=$2 AND `+key+`=$3 AND id=$4`,
			actor.TenantID, project, sourceID, item.RevisionID).Scan(&manifest.Files, &manifest.Tombstones)
		return manifest, visibleError(err)
	}
	return SourceManifest{}, NotFound()
}
