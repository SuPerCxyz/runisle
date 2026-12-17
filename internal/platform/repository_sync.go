package platform

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

type GitSyncPlan struct {
	ID                  string   `json:"sync_plan_id"`
	ProjectID           string   `json:"project_id"`
	RepositoryID        string   `json:"repository_id,omitempty"`
	BaseGeneration      int      `json:"base_generation"`
	MissingObjects      []string `json:"missing_objects"`
	Changed             []string `json:"changed_files"`
	Deleted             []string `json:"deleted_files"`
	Conflicts           []string `json:"conflicts"`
	RequiredUploadBytes int64    `json:"required_upload_bytes"`
	RequiresConnector   bool     `json:"requires_connector"`
	RemoteCheckStatus   string   `json:"remote_check_status"`
}

func (s *Service) RepositoryAction(ctx context.Context, cmd Command, name string, fields map[string]any) (any, error) {
	a := environmentArgs(fields)
	switch name {
	case "repository_probe":
		return s.probeRepository(ctx, cmd.Actor, a)
	case "repository_sync_plan":
		return s.planGitSync(ctx, cmd.Actor, a)
	case "repository_sync_apply":
		return s.applyGitSync(ctx, cmd, a)
	default:
		return nil, Unsupported("This repository operation is unavailable.")
	}
}

func readGitConnectorStage(ctx context.Context, query queryRow, actor Actor, project, manifest string) (gitConnectorStage, error) {
	var stage gitConnectorStage
	err := query.QueryRow(ctx, `SELECT connector_id,repository_ref,mount_path,base_project_version,base_project_revision_id,archive,pack,archive_digest
		FROM git_connector_imports WHERE tenant_id=$1 AND project_id=$2 AND creator_id=$3 AND id=$4 AND expires_at>clock_timestamp()`,
		actor.TenantID, project, actor.UserID, manifest).
		Scan(&stage.ConnectorID, &stage.Repository, &stage.MountPath, &stage.Version, &stage.BaseRevision,
			&stage.Archive, &stage.Pack, &stage.Digest)
	return stage, visibleError(err)
}

func (s *Service) planGitSync(ctx context.Context, actor Actor, a environmentArgs) (GitSyncPlan, error) {
	project, repository, manifest := a.text("project_id"), a.text("repository_id"), a.text("source_manifest_id")
	base := a.num("base_generation", -1)
	if !ValidID(project) || !ValidID(manifest) || (repository != "" && !ValidID(repository)) || base < 0 {
		return GitSyncPlan{}, Invalid("A project, Connector manifest and base generation are required.")
	}
	plan := GitSyncPlan{ID: NewID("sync"), ProjectID: project, RepositoryID: repository, BaseGeneration: base,
		MissingObjects: []string{}, Changed: []string{}, Deleted: []string{}, Conflicts: []string{},
		RemoteCheckStatus: "not_checked"}
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		current, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if err := readEnvironmentProject(ctx, tx, current, project); err != nil {
			return err
		}
		stage, err := readGitConnectorStage(ctx, tx, current, project, manifest)
		if err != nil {
			return err
		}
		if base != stage.Version {
			return StaleVersion()
		}
		if err := gitProjectBase(ctx, tx, current.TenantID, project, "", stage.Version, stage.BaseRevision); err != nil {
			return err
		}
		if head := a.text("head_revision"); head != "" && head != stage.Archive.HeadOID &&
			(stage.BaseRevision == nil || head != *stage.BaseRevision) {
			return conflicts("SYNC_CONFLICT", "The staged archive does not contain the requested HEAD.")
		}
		plan.RepositoryID, err = existingConnectorRepository(ctx, tx, current, project, stage, repository)
		if err != nil {
			return err
		}
		if err := compareGitSyncFiles(ctx, tx, current, stage, &plan); err != nil {
			return err
		}
		plan.MissingObjects, plan.RequiredUploadBytes, err = s.missingGitObjects(ctx, tx, current, project, stage)
		if err != nil {
			return err
		}
		plan.RequiresConnector = len(plan.MissingObjects) != 0
		_, err = tx.Exec(ctx, `INSERT INTO repository_sync_plans(tenant_id,project_id,id,creator_id,manifest_id,result)
			VALUES($1,$2,$3,$4,$5,$6)`, current.TenantID, project, plan.ID, current.UserID, manifest, plan)
		return err
	})
	return plan, err
}

func existingConnectorRepository(ctx context.Context, query queryRow, actor Actor, project string, stage gitConnectorStage, requested string) (string, error) {
	var registered string
	err := query.QueryRow(ctx, `SELECT id FROM project_repositories WHERE tenant_id=$1 AND project_id=$2 AND creator_id=$3
		AND connector_id=$4 AND connector_repository_ref=$5`, actor.TenantID, project, actor.UserID, stage.ConnectorID, stage.Repository).Scan(&registered)
	if errors.Is(err, pgx.ErrNoRows) && requested == "" {
		return "", nil
	}
	if err != nil {
		return "", visibleError(err)
	}
	if requested != "" && requested != registered {
		return "", NotFound()
	}
	return registered, nil
}

func compareGitSyncFiles(ctx context.Context, query queryRow, actor Actor, stage gitConnectorStage, plan *GitSyncPlan) error {
	files := []File{}
	if stage.BaseRevision != nil {
		baseline, err := readRevision(ctx, query, actor.TenantID, plan.ProjectID, *stage.BaseRevision)
		if err != nil {
			return err
		}
		for _, item := range baseline.Items {
			switch {
			case plan.RepositoryID != "" && item.RepositoryID == plan.RepositoryID:
				files, err = loadRevisionItemFiles(ctx, query, actor.TenantID, plan.ProjectID, item)
				if err != nil {
					return err
				}
			case mountPathsOverlap(item.MountPath, stage.MountPath):
				plan.Conflicts = append(plan.Conflicts, stage.MountPath)
			}
		}
	}
	plan.Conflicts = slices.Compact(plan.Conflicts)
	index := fileIndex(files)
	for _, file := range stage.Archive.Files {
		if !reflect.DeepEqual(index[file.Path], file) {
			plan.Changed = append(plan.Changed, file.Path)
		}
	}
	plan.Deleted = gitDeletedFiles(files, stage.Archive.Files)
	return nil
}

func mountPathsOverlap(a, b string) bool {
	return a == "." || b == "." || a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

func (s *Service) missingGitObjects(ctx context.Context, query queryRows, actor Actor, project string, stage gitConnectorStage) ([]string, int64, error) {
	refs := map[string]ObjectRef{}
	files := append(slices.Clone(stage.Archive.Files), stage.Pack)
	for _, file := range files {
		for _, ref := range file.objects() {
			refs[ref.SHA256] = ref
		}
	}
	if len(refs) > maxManifestFiles {
		return nil, 0, Invalid("The staged Git archive exceeds the sync plan object limit.")
	}
	chunks := make([]ObjectRef, 0, len(refs))
	for _, ref := range refs {
		chunks = append(chunks, ref)
	}
	slices.SortFunc(chunks, func(a, b ObjectRef) int { return strings.Compare(a.SHA256, b.SHA256) })
	store, err := s.objectStore()
	if err != nil {
		return nil, 0, err
	}
	upload, err := missingChunks(ctx, query, store, actor, uploadRecord{Upload: Upload{ProjectID: project}, chunks: chunks})
	if err != nil {
		return nil, 0, err
	}
	missing := make([]string, 0, len(upload.MissingChunks))
	for _, ref := range upload.MissingChunks {
		missing = append(missing, ref.SHA256)
	}
	return missing, upload.RequiredUploadBytes, nil
}

func readGitSyncPlan(ctx context.Context, query queryRow, actor Actor, plan, project string) (GitSyncPlan, string, *string, error) {
	var result GitSyncPlan
	var manifest string
	var operation *string
	err := query.QueryRow(ctx, `SELECT sp.result,sp.manifest_id,sp.applied_operation_id FROM repository_sync_plans sp
		JOIN projects p ON (p.tenant_id,p.id)=(sp.tenant_id,sp.project_id)
		WHERE sp.tenant_id=$1 AND sp.creator_id=$2 AND sp.id=$4 AND ($5='' OR sp.project_id=$5)
		AND p.state<>'deleted' AND `+readProjectPermission, actor.TenantID, actor.UserID, actor.Role, plan, project).
		Scan(&result, &manifest, &operation)
	return result, manifest, operation, visibleError(err)
}

func (s *Service) GetGitSyncPlan(ctx context.Context, actor Actor, id string) (GitSyncPlan, error) {
	if !ValidID(id) {
		return GitSyncPlan{}, Invalid("A sync plan ID is required.")
	}
	result, _, _, err := readGitSyncPlan(ctx, s.pool, actor, id, "")
	return result, err
}

func (s *Service) applyGitSync(ctx context.Context, cmd Command, a environmentArgs) (Operation, error) {
	project, planID := a.text("project_id"), a.text("sync_plan_id")
	version := a.num("expected_version", -1)
	if !ValidID(project) || !ValidID(planID) || version < 1 {
		return Operation{}, Invalid("A project, sync plan and expected version are required.")
	}
	artifacts, err := environmentDecode[[]string](a, "uploaded_artifact_ids")
	if err != nil {
		return Operation{}, err
	}
	slices.Sort(artifacts)
	artifacts = slices.Compact(artifacts)
	return mutate(ctx, s, cmd, "repository.sync.apply", []any{project, planID, version, append([]string{}, artifacts...)}, func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		plan, manifest, operation, err := readGitSyncPlan(ctx, tx, actor, planID, project)
		if err != nil {
			return Operation{}, err
		}
		if plan.BaseGeneration != version {
			return Operation{}, StaleVersion()
		}
		if operation != nil {
			return scanOperation(tx.QueryRow(ctx, `SELECT `+operationFields+` FROM operations o WHERE tenant_id=$1 AND id=$2`, actor.TenantID, *operation))
		}
		if len(plan.Conflicts) > 0 {
			return Operation{}, conflicts("SYNC_CONFLICT", "The Git mount overlaps another project source.")
		}
		stage, err := readGitConnectorStage(ctx, tx, actor, project, manifest)
		if err != nil {
			return Operation{}, err
		}
		for _, id := range artifacts {
			upload, err := scanUpload(tx.QueryRow(ctx, uploadFields, actor.TenantID, actor.UserID, actor.Role, id))
			if err != nil {
				return Operation{}, err
			}
			if upload.ProjectID != project {
				return Operation{}, NotFound()
			}
		}
		result, err := s.applyGitConnectorStage(ctx, tx, cmd, actor, project, "", version, stage)
		if err != nil {
			return Operation{}, err
		}
		_, err = tx.Exec(ctx, `UPDATE repository_sync_plans SET applied_operation_id=$4 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
			actor.TenantID, project, planID, result.ID)
		return result, err
	})
}

func (s *Service) ApplyGitSyncPlan(ctx context.Context, cmd Command, id string, expected int, uploads []string) (Operation, error) {
	p, err := s.GetGitSyncPlan(ctx, cmd.Actor, id)
	if err != nil {
		return Operation{}, err
	}
	return s.applyGitSync(ctx, cmd, environmentArgs{"project_id": p.ProjectID, "sync_plan_id": id, "expected_version": expected, "uploaded_artifact_ids": uploads})
}
