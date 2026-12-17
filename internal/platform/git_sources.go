package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

type GitConnectorUpload struct {
	ConnectorID  string             `json:"local_connector_id"`
	Repository   string             `json:"repository_ref"`
	BaseRevision *string            `json:"base_revision_id"`
	MountPath    string             `json:"mount_path"`
	Archive      GitArchiveManifest `json:"archive"`
	Pack         File               `json:"pack"`
}

type StagedGitConnector struct {
	ID string `json:"manifest_id"`
}

type gitConnectorStage struct {
	GitConnectorUpload
	Version int
	Digest  string
}

func (s *Service) StageGitConnector(ctx context.Context, cmd Command, project string, version int, input GitConnectorUpload) (StagedGitConnector, error) {
	if drivePath(input.MountPath) {
		return StagedGitConnector{}, WorkspacePathViolation()
	}
	if !ValidID(project) || !ValidID(input.ConnectorID) || !ValidID(input.Repository) || version < 1 ||
		(input.BaseRevision != nil && !ValidID(*input.BaseRevision)) ||
		(input.MountPath != "." && (!validManifestPath(input.MountPath) || !allowedGitPath(input.MountPath))) {
		return StagedGitConnector{}, Invalid("A project, connector, repository reference and valid mount are required.")
	}
	slices.SortFunc(input.Archive.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return mutate(ctx, s, cmd, "repository.connector.stage", []any{project, version, input}, func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (StagedGitConnector, error) {
		if err := gitProjectBase(ctx, tx, actor.TenantID, project, "", version, input.BaseRevision); err != nil {
			return StagedGitConnector{}, err
		}
		for _, entry := range input.Archive.Index {
			if !validManifestPath(entry.Path) || drivePath(entry.Path) {
				return StagedGitConnector{}, WorkspacePathViolation()
			}
		}
		if err := ValidateSourceManifest(input.Archive.Files); err != nil {
			return StagedGitConnector{}, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM git_connector_imports WHERE tenant_id=$1 AND project_id=$2 AND expires_at<=clock_timestamp()`,
			actor.TenantID, project); err != nil {
			return StagedGitConnector{}, err
		}
		if err := s.verifyStoredGitArchive(ctx, tx, actor.TenantID, project, input.Archive, input.Pack); err != nil {
			return StagedGitConnector{}, gitArchiveError(err)
		}
		digest, err := contentDigest(input.Archive)
		if err != nil {
			return StagedGitConnector{}, err
		}
		stage := StagedGitConnector{ID: NewID("git-manifest")}
		if _, err := tx.Exec(ctx, `INSERT INTO git_connector_imports(tenant_id,project_id,creator_id,connector_id,id,base_project_version,
			base_project_revision_id,repository_ref,mount_path,archive,pack,archive_digest)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, actor.TenantID, project, actor.UserID, input.ConnectorID,
			stage.ID, version, input.BaseRevision, input.Repository, input.MountPath, input.Archive, input.Pack, digest); err != nil {
			return StagedGitConnector{}, err
		}
		return stage, audit(ctx, tx, cmd, "repository.connector.stage", stage.ID, "verified")
	})
}

func gitProjectBase(ctx context.Context, query queryRow, tenant, project, kind string, version int, revision *string) error {
	var state, actualKind string
	var actualVersion int
	var current *string
	err := query.QueryRow(ctx, `SELECT state,kind,version,current_revision_id FROM projects WHERE tenant_id=$1 AND id=$2`, tenant, project).
		Scan(&state, &actualKind, &actualVersion, &current)
	if err != nil {
		return visibleError(err)
	}
	if actualVersion != version {
		return StaleVersion()
	}
	if !sameRevision(current, revision) {
		return conflicts("SYNC_CONFLICT", "The fixed aggregate base revision has changed.")
	}
	if state != "active" || (actualKind != "git" && actualKind != "mixed") {
		return conflicts("INVALID_STATE", "Git sources require an active Git or mixed project.")
	}
	if kind != "" && kind != actualKind {
		return Invalid("The requested import kind differs from the project kind.")
	}
	return nil
}

func gitArchiveError(err error) error {
	if errors.Is(err, errObjectUnavailable) {
		return conflicts("NEEDS_SYNC", "Repair missing Git pack or worktree objects before publication.")
	}
	return err
}

func (s *Service) importGitSource(ctx context.Context, cmd Command, a environmentArgs) (Operation, error) {
	project, manifest, connector := a.text("project_id"), a.text("manifest_id"), a.text("local_connector_id")
	kind, version := a.text("project_kind"), a.num("expected_version", -1)
	if !ValidID(project) || !ValidID(manifest) || !ValidID(connector) || version < 1 {
		return Operation{}, Invalid("Git import requires a project and a verified Connector manifest.")
	}
	for _, field := range []string{"identity_hints", "suite_registration", "repository_url", "artifact_id", "artifact_sha256", "test_suite_id",
		"checkpoint_id", "test_suite_revision_id", "credential_connection_id", "empty_project_manifest_id"} {
		if a.raw(field) != nil {
			return Operation{}, Invalid("The Git Connector import uses only its verified staged manifest.")
		}
	}
	return mutate(ctx, s, cmd, "project.import", a.businessFields(), func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		stage, err := readGitConnectorStage(ctx, tx, actor, project, manifest)
		if err != nil {
			return Operation{}, err
		}
		if stage.ConnectorID != connector {
			return Operation{}, NotFound()
		}
		return s.applyGitConnectorStage(ctx, tx, cmd, actor, project, kind, version, stage)
	})
}

func (s *Service) applyGitConnectorStage(ctx context.Context, tx pgx.Tx, cmd Command, actor Actor, project, kind string,
	version int, stage gitConnectorStage) (Operation, error) {
	if version != stage.Version {
		return Operation{}, StaleVersion()
	}
	if err := gitProjectBase(ctx, tx, actor.TenantID, project, kind, version, stage.BaseRevision); err != nil {
		return Operation{}, err
	}
	if err := s.verifyStoredGitArchive(ctx, tx, actor.TenantID, project, stage.Archive, stage.Pack); err != nil {
		return Operation{}, gitArchiveError(err)
	}
	result, err := s.publishGitRepository(ctx, tx, actor, project, stage)
	if err != nil {
		return Operation{}, err
	}
	return completedSourceImport(ctx, tx, cmd, actor, result)
}

func (s *Service) publishGitRepository(ctx context.Context, tx pgx.Tx, actor Actor, project string, stage gitConnectorStage) (SourceImportResult, error) {
	item := RevisionItem{SourceType: "git", MountPath: stage.MountPath, RevisionID: NewID("git-rev")}
	err := tx.QueryRow(ctx, `INSERT INTO project_repositories(tenant_id,project_id,id,creator_id,connector_id,connector_repository_ref)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (tenant_id,project_id,creator_id,connector_id,connector_repository_ref)
		DO UPDATE SET connector_repository_ref=EXCLUDED.connector_repository_ref RETURNING id`, actor.TenantID, project, NewID("repo"),
		actor.UserID, stage.ConnectorID, stage.Repository).Scan(&item.RepositoryID)
	if err != nil {
		return SourceImportResult{}, err
	}
	return s.publishGitRevision(ctx, tx, actor, project, item, stage)
}

func (s *Service) publishGitRevision(ctx context.Context, tx pgx.Tx, actor Actor, project string, item RevisionItem, stage gitConnectorStage) (SourceImportResult, error) {
	var err error
	current := ProjectRevision{Items: []RevisionItem{}}
	if stage.BaseRevision != nil {
		current, err = readRevision(ctx, tx, actor.TenantID, project, *stage.BaseRevision)
		if err != nil {
			return SourceImportResult{}, err
		}
	}
	var parent *string
	tombstones := []string{}
	for i, old := range current.Items {
		if old.RepositoryID == item.RepositoryID {
			parent = &old.RevisionID
			stored, err := readGitRepositoryRevision(ctx, tx, actor.TenantID, project, old)
			if err != nil {
				return SourceImportResult{}, err
			}
			if stored.Digest == stage.Digest && old.MountPath == item.MountPath {
				if err := s.verifyProjectPublication(ctx, tx, actor.TenantID, current); err != nil {
					return SourceImportResult{}, err
				}
				return gitImportResult(project, old, current.ID), nil
			}
			current.Items = append(current.Items[:i], current.Items[i+1:]...)
			tombstones = gitDeletedFiles(stored.Archive.Files, stage.Archive.Files)
			break
		}
	}
	if len(current.Items) >= MaxProjectSources {
		return SourceImportResult{}, conflicts("SOURCE_LIMIT_EXCEEDED", "A project revision can contain at most 64 sources.")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO repository_revisions(tenant_id,project_id,repository_id,id,parent_id,
		archive,pack,archive_digest,files,tombstones) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, actor.TenantID, project, item.RepositoryID,
		item.RevisionID, parent, stage.Archive, stage.Pack, stage.Digest, stage.Archive.Files, tombstones); err != nil {
		return SourceImportResult{}, err
	}
	revision, err := s.updateProjectRevision(ctx, tx, actor.TenantID, project, append(current.Items, item))
	if err != nil {
		return SourceImportResult{}, gitArchiveError(err)
	}
	return gitImportResult(project, item, revision.ID), nil
}

func gitImportResult(project string, item RevisionItem, revision string) SourceImportResult {
	return SourceImportResult{ProjectID: project, SourceID: item.RepositoryID, SourceVersion: item.RevisionID, RevisionID: revision}
}

func gitDeletedFiles(previous, next []File) []string {
	current := fileIndex(next)
	deleted := []string{}
	for _, file := range previous {
		if _, exists := current[file.Path]; !exists {
			deleted = append(deleted, file.Path)
		}
	}
	slices.Sort(deleted)
	return deleted
}

type GitRepositoryRevision struct {
	RevisionItem
	Archive GitArchiveManifest `json:"archive"`
	Digest  string             `json:"archive_digest"`
	pack    File
}

func readGitRepositoryRevision(ctx context.Context, query queryRow, tenant, project string, item RevisionItem) (GitRepositoryRevision, error) {
	stored := GitRepositoryRevision{RevisionItem: item}
	err := query.QueryRow(ctx, `SELECT archive,pack,archive_digest FROM repository_revisions WHERE tenant_id=$1 AND project_id=$2 AND repository_id=$3 AND id=$4`,
		tenant, project, item.RepositoryID, item.RevisionID).Scan(&stored.Archive, &stored.pack, &stored.Digest)
	return stored, visibleError(err)
}

func (s *Service) GetGitRepositoryRevision(ctx context.Context, actor Actor, project, revision, repository string) (GitRepositoryRevision, error) {
	if !ValidID(repository) {
		return GitRepositoryRevision{}, Invalid("Invalid project repository reference.")
	}
	r, err := s.GetRevision(ctx, actor, project, revision)
	if err != nil {
		return GitRepositoryRevision{}, err
	}
	for _, item := range r.Items {
		if item.RepositoryID == repository && item.SourceType == "git" {
			return readGitRepositoryRevision(ctx, s.pool, actor.TenantID, project, item)
		}
	}
	return GitRepositoryRevision{}, NotFound()
}

func (s *Service) GitRepositoryArchive(ctx context.Context, actor Actor, project, revision, repository string) (*PreparedWorkspaceArchive, error) {
	r, err := s.GetGitRepositoryRevision(ctx, actor, project, revision, repository)
	if err != nil {
		return nil, err
	}
	manifest, err := json.Marshal(r.Archive)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(manifest)
	if hex.EncodeToString(digest[:]) != r.Digest {
		return nil, errSnapshotDigest
	}
	store, err := s.objectStore()
	if err != nil {
		return nil, err
	}
	refs := make(map[string]int64)
	for _, file := range append(slices.Clone(r.Archive.Files), r.pack) {
		for _, object := range file.objects() {
			if size, exists := refs[object.SHA256]; exists && size != object.Size {
				return nil, errSnapshotDigest
			}
			refs[object.SHA256] = object.Size
		}
	}
	if err := checkObjectOwnership(ctx, s.pool, actor.TenantID, project, refs); err != nil {
		return nil, err
	}
	pack := r.pack
	pack.Mode = 0600
	files := []File{pack, {Path: "manifest.json", Size: int64(len(manifest)), Mode: 0600}}
	objects := make(map[ObjectRef]bool)
	for _, file := range r.Archive.Files {
		for _, object := range file.objects() {
			objects[object] = true
		}
	}
	for object := range objects {
		files = append(files, File{Path: "content/" + object.SHA256, SHA256: object.SHA256, Size: object.Size, Mode: 0600})
	}
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	stage, release, reserved, err := s.reserveArchiveFile(ctx, actor, files)
	if err != nil {
		return nil, err
	}
	archive, err := prepareFileArchive(ctx, stage, files, r.Digest, reserved, func(file File, target io.Writer) error {
		if file.Path == "manifest.json" {
			_, err := target.Write(manifest)
			return err
		}
		return store.readFile(ctx, actor.TenantID, file, target)
	})
	if err != nil {
		stage.Close()
		release()
		return nil, gitArchiveError(err)
	}
	archive.release = release
	context.AfterFunc(ctx, func() { archive.Close() })
	_, err = s.GetGitRepositoryRevision(ctx, actor, project, revision, repository)
	if err != nil {
		archive.Close()
		return nil, err
	}
	return archive, nil
}
