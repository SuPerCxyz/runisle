package platform

import (
	"context"
	"errors"
	"path"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5"
)

type SourceImportResult struct {
	ProjectID     string  `json:"project_id"`
	SourceID      string  `json:"source_id"`
	SourceVersion string  `json:"source_revision_id"`
	RevisionID    string  `json:"project_revision_manifest_id"`
	SuiteID       *string `json:"test_suite_id"`
	SuiteVersion  *string `json:"test_suite_revision_id"`
}

type suiteRegistration struct {
	ID      string `json:"test_suite_id"`
	Name    string `json:"name"`
	Version *int   `json:"expected_suite_version"`
}

type testSuiteRef struct {
	Kind           string `json:"kind"`
	RevisionID     string `json:"project_revision_manifest_id,omitempty"`
	SourceID       string `json:"source_id,omitempty"`
	Path           string `json:"path,omitempty"`
	SuiteID        string `json:"test_suite_id,omitempty"`
	SuiteVersion   string `json:"test_suite_revision_id,omitempty"`
	ArtifactID     string `json:"artifact_id,omitempty"`
	ArtifactDigest string `json:"artifact_sha256,omitempty"`
}

func (s *Service) verifyTestSuite(ctx context.Context, query sessionQuery, tenant, project string, suite testSuiteRef) error {
	var files []File
	var err error
	switch suite.Kind {
	case "project_source":
		revision, err := readRevision(ctx, query, tenant, project, suite.RevisionID)
		if err != nil {
			return err
		}
		var source RevisionItem
		for _, item := range revision.Items {
			if item.InputID() == suite.SourceID {
				source = item
				break
			}
		}
		if source.RevisionID == "" {
			return NotFound()
		}
		if suite.Path != "." && !validManifestPath(suite.Path) {
			return Invalid("The suite path must be inside its fixed source.")
		}
		all, err := loadRevisionItemFiles(ctx, query, tenant, project, source)
		if err != nil {
			return err
		}
		for _, file := range all {
			if suite.Path == "." || (file.Path == suite.Path && file.LinkTarget == "") || strings.HasPrefix(file.Path, suite.Path+"/") {
				if suite.Path != "." && file.LinkTarget != "" {
					link := path.Join(path.Dir(file.Path), file.LinkTarget)
					if link != suite.Path && !strings.HasPrefix(link, suite.Path+"/") {
						return Invalid("A symbolic link leaves the selected suite path.")
					}
				}
				files = append(files, file)
			}
		}
	case "test_suite":
		var source, revision string
		err = query.QueryRow(ctx, `SELECT source_id,source_revision_id FROM test_suite_revisions
			WHERE tenant_id=$1 AND project_id=$2 AND suite_id=$3 AND id=$4`, tenant, project, suite.SuiteID, suite.SuiteVersion).
			Scan(&source, &revision)
		if err != nil {
			return visibleError(err)
		}
		files, err = loadSourceFiles(ctx, query, tenant, project, source, revision)
		if err != nil {
			return err
		}
	case "artifact":
		return Unsupported("Publish the suite artifact as a project source before selecting it.")
	default:
		return Invalid("Choose a fixed test suite or project source.")
	}
	if len(files) == 0 {
		return conflicts("SUITE_EMPTY", "The fixed suite contains no files at the requested path.")
	}
	if err := s.verifyManifest(ctx, query, tenant, project, files); err != nil {
		if errors.Is(err, errObjectUnavailable) {
			return conflicts("NEEDS_SYNC", "Restore the fixed suite's missing or corrupt content before execution.")
		}
		return err
	}
	return nil
}

func (s *Service) ImportProjectSource(ctx context.Context, cmd Command, fields map[string]any) (Operation, error) {
	a := environmentArgs(fields)
	if a.text("source_type") == "git_remote" {
		return s.importRemoteSource(ctx, cmd, a)
	}
	if a.text("source_type") == "local_connector" {
		return s.importGitSource(ctx, cmd, a)
	}
	if a.text("source_type") != "workspace_checkpoint" {
		return Operation{}, Unsupported("Use a saved workspace checkpoint for this import path.")
	}
	if a.raw("identity_hints") != nil {
		return Operation{}, Unsupported("Checkpoint imports cannot register identity hints.")
	}
	reg, err := environmentDecode[suiteRegistration](a, "suite_registration")
	if err != nil {
		return Operation{}, err
	}
	if a.raw("suite_registration") != nil && !validName(reg.Name, 256) {
		return Operation{}, Invalid("A suite registration requires a valid name.")
	}
	project, checkpoint, version := a.text("project_id"), a.text("checkpoint_id"), a.num("expected_version", -1)
	return mutate(ctx, s, cmd, "project.import", a.businessFields(), func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		var checkpointFiles []File
		var checkpointBase, digest string
		err := tx.QueryRow(ctx, `SELECT c.files,c.base_revision_id,c.manifest_digest FROM workspace_checkpoints c
			JOIN workspaces w ON (w.tenant_id,w.id)=(c.tenant_id,c.workspace_id)
			WHERE c.tenant_id=$1 AND `+readPrivateWorkspace+` AND c.project_id=$3 AND c.id=$4`, actor.TenantID, actor.UserID, project, checkpoint).Scan(&checkpointFiles, &checkpointBase, &digest)
		if err != nil {
			return Operation{}, visibleError(err)
		}
		actual, err := contentDigest(checkpointFiles)
		if err != nil {
			return Operation{}, err
		}
		if actual != digest {
			return Operation{}, errSnapshotDigest
		}
		var current, kind string
		var projectVersion int
		if err := tx.QueryRow(ctx, `SELECT current_revision_id,version,kind FROM projects WHERE tenant_id=$1 AND id=$2`,
			actor.TenantID, project).Scan(&current, &projectVersion, &kind); err != nil {
			return Operation{}, err
		}
		if expected := a.text("project_kind"); expected != "" && expected != kind {
			return Operation{}, Invalid("The requested import kind differs from the project kind.")
		}
		if projectVersion != version {
			return Operation{}, StaleVersion()
		}
		input := SyncSource{SourceType: "directory", Name: "Checkpoint import", MountPath: "imports/" + NewID("checkpoint"), BaseRevisionID: &current}
		if reg.Name != "" {
			if reg.ID == "" {
				reg.ID = NewID("suite")
			}
			input.Name, input.SourceType, input.MountPath = reg.Name, "test_suite", "suites/"+reg.ID
		}
		var base []File
		if reg.Version != nil {
			var suiteVersion int
			err := tx.QueryRow(ctx, `SELECT source_id,version FROM test_suites WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
				actor.TenantID, project, reg.ID).Scan(&input.SourceID, &suiteVersion)
			if err != nil {
				return Operation{}, visibleError(err)
			}
			if suiteVersion != *reg.Version {
				return Operation{}, StaleVersion()
			}
			base, checkpointFiles, err = suiteUpdateFiles(ctx, tx, actor.TenantID, project, input.SourceID, current, checkpointBase, checkpointFiles)
			if err != nil {
				return Operation{}, err
			}
		}
		if reg.Name != "" && len(checkpointFiles) == 0 {
			return Operation{}, conflicts("SUITE_EMPTY", "Save at least one suite file before registering the checkpoint.")
		}
		input.Changes = checkpointImportChanges(base, checkpointFiles)
		published, err := s.publishSource(ctx, tx, cmd, actor, project, version, input)
		if err != nil {
			return Operation{}, err
		}
		result := SourceImportResult{ProjectID: project, SourceID: published.SourceID, SourceVersion: published.SourceRevisionID, RevisionID: published.ID}
		if reg.Name != "" {
			if err := registerTestSuite(ctx, tx, actor.TenantID, reg, &result); err != nil {
				return Operation{}, err
			}
		}
		return completedSourceImport(ctx, tx, cmd, actor, result)
	})
}

func completedSourceImport(ctx context.Context, tx pgx.Tx, cmd Command, actor Actor, result SourceImportResult) (Operation, error) {
	op, err := scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o (tenant_id,id,user_id,key_id,project_id,resource_id,kind,request_id,payload,
		status,completed_at,result_source_import) VALUES($1,$2,$3,$4,$5,$6,'project.import',$7,'{}','succeeded',now(),$8) RETURNING `+operationFields,
		actor.TenantID, NewID("op"), actor.UserID, actor.KeyID, result.ProjectID, result.SourceID, cmd.RequestID, result))
	if err != nil {
		return Operation{}, err
	}
	return op, record(ctx, tx, cmd, &result.ProjectID, &op.ID, "project.import", result.SourceID, "succeeded")
}

func checkpointImportChanges(base, files []File) []FileChange {
	old := fileIndex(base)
	changes := make([]FileChange, 0, len(files))
	for _, file := range files {
		if prior, ok := old[file.Path]; !ok || !reflect.DeepEqual(prior, file) {
			changes = append(changes, FileChange{Path: file.Path, File: &file})
		}
		delete(old, file.Path)
	}
	for _, file := range base {
		if _, exists := old[file.Path]; exists {
			changes = append(changes, FileChange{Path: file.Path, Delete: true})
		}
	}
	return changes
}

func suiteUpdateFiles(ctx context.Context, query queryRow, tenant, project, source, current, checkpointBase string, files []File) ([]File, []File, error) {
	revision, err := readRevision(ctx, query, tenant, project, current)
	if err != nil {
		return nil, nil, err
	}
	var base []File
	for _, item := range revision.Items {
		if item.SourceID == source {
			base, err = loadSourceFiles(ctx, query, tenant, project, source, item.RevisionID)
			if err != nil {
				return nil, nil, err
			}
			break
		}
	}
	origin, err := readRevision(ctx, query, tenant, project, checkpointBase)
	if err != nil {
		return nil, nil, err
	}
	for _, item := range origin.Items {
		if item.SourceID != source || item.MountPath == "." {
			continue
		}
		var scoped []File
		for _, file := range files {
			if relative, ok := strings.CutPrefix(file.Path, item.MountPath+"/"); ok {
				file.Path = relative
				scoped = append(scoped, file)
			}
		}
		return base, scoped, nil
	}
	return base, files, nil
}

func registerTestSuite(ctx context.Context, tx pgx.Tx, tenant string, reg suiteRegistration, result *SourceImportResult) error {
	if reg.Version == nil {
		if _, err := tx.Exec(ctx, `INSERT INTO test_suites(tenant_id,project_id,id,source_id) VALUES($1,$2,$3,$4)`,
			tenant, result.ProjectID, reg.ID, result.SourceID); err != nil {
			return err
		}
	} else {
		tag, err := tx.Exec(ctx, `UPDATE test_suites SET version=version+1 WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND version=$4`,
			tenant, result.ProjectID, reg.ID, *reg.Version)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return StaleVersion()
		}
	}
	revision := NewID("suite-rev")
	_, err := tx.Exec(ctx, `INSERT INTO test_suite_revisions(tenant_id,project_id,suite_id,id,source_id,source_revision_id,project_revision_id)
		VALUES($1,$2,$3,$4,$5,$6,$7)`, tenant, result.ProjectID, reg.ID, revision, result.SourceID, result.SourceVersion, result.RevisionID)
	result.SuiteID, result.SuiteVersion = &reg.ID, &revision
	return err
}
