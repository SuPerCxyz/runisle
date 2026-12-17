package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// The private fetch policy fixes all choices that project_import cannot
// express. Adding a probe or changing a project never initiates I/O.
type remoteImportPolicy struct {
	Ref    string `json:"ref"`
	Format string `json:"object_format"`
	Mount  string `json:"mount_path"`
}

func (p remoteImportPolicy) valid() bool {
	return validGitBranch(p.Ref) && gitObjectLength(p.Format) > 0 && !drivePath(p.Mount) &&
		(p.Mount == "." || validManifestPath(p.Mount) && allowedGitPath(p.Mount))
}

// Reserved independently of any Connector. "@remote" is outside ValidID,
// and cannot be supplied by a Connector or matched by a staged upload.
func reserveRemoteRepository(ctx context.Context, tx pgx.Tx, cmd Command, admin Actor, source RepositorySecretSource) error {
	if source.Purpose != "repository_probe" || source.Tenant != admin.TenantID {
		return NotFound()
	}
	if err := authorizeProjectWrite(ctx, tx, admin, source.Project); err != nil {
		return err
	}
	if _, _, err := repositoryPrincipal(ctx, tx, admin.TenantID, source.option(), true); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO project_repositories(tenant_id,project_id,id,creator_id,connector_id,connector_repository_ref)
		VALUES ($1,$2,$3,$4,'@remote',$5) ON CONFLICT(tenant_id,project_id,id) DO NOTHING`,
		admin.TenantID, source.Project, source.Repository, admin.UserID, NewID("remote"))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		return record(ctx, tx, cmd, &source.Project, nil, "repository.reserve", source.Repository, "unsynced")
	}
	var retained bool
	err = tx.QueryRow(ctx, `SELECT true FROM project_repositories WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND connector_id='@remote' FOR SHARE`,
		admin.TenantID, source.Project, source.Repository).Scan(&retained)
	return visibleError(err)
}

func (s *Service) remoteImportTarget(ctx context.Context, tx pgx.Tx, actor Actor, args environmentArgs) (remoteFetchTarget, time.Time, error) {
	var target remoteFetchTarget
	var zero time.Time
	project, remote, connection := args.text("project_id"), args.text("repository_url"), args.text("credential_connection_id")
	if s.fetchExchange == nil || s.fetchPolicies == "" {
		return target, zero, unavailableSecret()
	}
	policies, err := s.readFetchPolicies(s.fetchPolicies)
	if err != nil {
		return target, zero, err
	}
	var selected *repositoryFetchPolicy
	for i := range policies {
		p := &policies[i]
		if p.Import == nil || p.User != actor.UserID || p.Tenant != actor.TenantID || p.Project != project || p.Remote != remote || connection != "" && connection != p.Connection {
			continue
		}
		if selected != nil {
			return target, zero, unavailableSecret()
		}
		selected = p
	}
	if selected == nil {
		return target, zero, unavailableSecret()
	}
	p := selected
	var reserved bool
	err = tx.QueryRow(ctx, `SELECT true FROM project_repositories WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND connector_id='@remote' FOR SHARE`,
		actor.TenantID, project, p.Repository).Scan(&reserved)
	if err != nil {
		return target, zero, visibleError(err)
	}
	grant, err := s.fetchGrant(ctx, tx, actor, project, p.Repository, p.Import.Ref)
	if err != nil {
		return target, zero, err
	}
	// Both reads of an operator-reloadable policy must agree. A refresh
	// cannot be used to combine an older grant with a new mount or URL.
	if grant.Policy == nil || *grant.Policy != *p.Import || grant.Connection != p.Connection || grant.Request.Remote != remote {
		return target, zero, unavailableSecret()
	}
	target = remoteFetchTarget{Project: project, Ref: p.Import.Ref, Format: p.Import.Format, Scope: grant.Scope,
		Item: RevisionItem{RepositoryID: p.Repository, SourceType: "git", MountPath: p.Import.Mount}}
	return target, grant.Request.Expires, nil
}

func (s *Service) importRemoteSource(ctx context.Context, cmd Command, args environmentArgs) (Operation, error) {
	project, version := args.text("project_id"), args.num("expected_version", -1)
	if !ValidID(project) || version < 1 || args.text("repository_url") == "" || args.raw("credential_connection_id") != nil && !ValidID(args.text("credential_connection_id")) {
		return Operation{}, Invalid("Choose an approved Git source and its current project version.")
	}
	for _, name := range []string{"identity_hints", "suite_registration", "artifact_id", "artifact_sha256", "test_suite_id", "checkpoint_id", "test_suite_revision_id", "empty_project_manifest_id", "local_connector_id", "manifest_id", "approval_token"} {
		if args.raw(name) != nil {
			return Operation{}, Invalid("An HTTPS import uses only its authorized source and approved ref.")
		}
	}
	business := args.businessFields()
	request, err := contentDigest(business)
	if err != nil {
		return Operation{}, err
	}
	key := sha256.Sum256([]byte(cmd.Key))
	var fetched *remoteFetchPlan
	apply := func() (Operation, error) {
		var plan *remoteFetchPlan
		return mutate(ctx, s, cmd, "project.import", business, func(tx pgx.Tx, actor Actor) error {
			if err := authorizeProjectWrite(ctx, tx, actor, project); err != nil {
				return err
			}
			target, until, err := s.remoteImportTarget(ctx, tx, actor, args)
			if err != nil {
				return err
			}
			var done, exact bool
			err = tx.QueryRow(ctx, `SELECT revision_id IS NOT NULL, api_key_id=$4 AND project_id=$5 AND repository_id=$6 AND version=$7 AND request_hash=$8 AND scope_hash=$9
				FROM remote_import_pins WHERE tenant_id=$1 AND user_id=$2 AND key_hash=$3 FOR SHARE`,
				actor.TenantID, actor.UserID, key[:], actor.KeyID, project, target.Item.RepositoryID, version, request, target.Scope).Scan(&done, &exact)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil && !exact {
				return fetchConflict()
			}
			plan = &remoteFetchPlan{Key: key, Request: request, Scope: target.Scope, Version: version, Targets: []remoteFetchTarget{target}, Import: true}
			if done {
				return checkFetchDeadline(ctx, tx, actor, until)
			}
			return nil
		}, func(tx pgx.Tx, actor Actor) (Operation, error) {
			var base *string
			if err := tx.QueryRow(ctx, `SELECT current_revision_id FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, project).Scan(&base); err != nil {
				return Operation{}, err
			}
			if err := gitProjectBase(ctx, tx, actor.TenantID, project, args.text("project_kind"), version, base); err != nil {
				return Operation{}, err
			}
			plan.Base = ProjectRevision{ProjectID: project, ID: valueOrEmpty(base)}
			if base != nil {
				old, err := readRevision(ctx, tx, actor.TenantID, project, *base)
				if err != nil {
					return Operation{}, err
				}
				if err = checkImportMount(ctx, tx, actor, old, plan.Targets[0]); err != nil {
					return Operation{}, err
				}
			}
			if fetched == nil {
				return Operation{}, plan
			}
			if plan.Scope != fetched.Scope || plan.Base.ID != fetched.Base.ID || plan.Targets[0] != fetched.Targets[0] {
				return Operation{}, fetchConflict()
			}
			return s.publishRemoteImport(ctx, tx, cmd, actor, fetched)
		})
	}
	op, err := apply()
	if !errors.As(err, &fetched) {
		return op, err
	}
	if err = s.executeFetch(ctx, cmd, fetched); err != nil {
		return Operation{}, err
	}
	return apply()
}

func checkImportMount(ctx context.Context, tx pgx.Tx, a Actor, base ProjectRevision, target remoteFetchTarget) error {
	same := false
	for _, item := range base.Items {
		if item.RepositoryID == target.Item.RepositoryID {
			prior, err := readGitRepositoryRevision(ctx, tx, a.TenantID, target.Project, item)
			if err != nil {
				return err
			}
			if item.MountPath != target.Item.MountPath || prior.Archive.ObjectFormat != target.Format || prior.Archive.BranchRef != target.Ref {
				return fetchConflict()
			}
			same = true
		} else if mountPathsOverlap(item.MountPath, target.Item.MountPath) {
			return fetchConflict()
		}
	}
	if !same && len(base.Items) >= MaxProjectSources {
		return conflicts("SOURCE_LIMIT_EXCEEDED", "A project revision can contain at most 64 sources.")
	}
	return nil
}

func (s *Service) pinRemoteImport(ctx context.Context, tx pgx.Tx, cmd Command, a Actor, p *remoteFetchPlan) error {
	target := p.Targets[0]
	var base *string
	if p.Base.ID != "" {
		base = &p.Base.ID
	}
	if err := gitProjectBase(ctx, tx, a.TenantID, target.Project, "", p.Version, base); err != nil {
		return err
	}
	grant, err := s.fetchGrant(ctx, tx, a, target.Project, target.Item.RepositoryID, target.Ref)
	if err != nil || grant.Scope != p.Scope {
		return unavailableSecret()
	}
	var same bool
	err = tx.QueryRow(ctx, `INSERT INTO remote_import_pins AS f
		(tenant_id,user_id,key_hash,api_key_id,project_id,repository_id,version,base_id,request_hash,scope_hash,tip)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT (tenant_id,user_id,key_hash) DO UPDATE SET tip=f.tip
		RETURNING f.api_key_id=$4 AND f.project_id=$5 AND f.repository_id=$6 AND f.version=$7 AND f.base_id IS NOT DISTINCT FROM $8
			AND f.request_hash=$9 AND f.scope_hash=$10 AND f.tip=$11 AND f.revision_id IS NULL`, a.TenantID, a.UserID, p.Key[:], a.KeyID, target.Project, target.Item.RepositoryID,
		p.Version, base, p.Request, p.Scope, p.Heads[0]).Scan(&same)
	if err != nil {
		return err
	}
	if !same {
		return fetchConflict()
	}
	if err = checkFetchDeadline(ctx, tx, a, grant.Request.Expires); err != nil {
		return err
	}
	return audit(ctx, tx, cmd, "repository.import", target.Project, "pinned")
}

func (s *Service) publishRemoteImport(ctx context.Context, tx pgx.Tx, cmd Command, a Actor, p *remoteFetchPlan) (Operation, error) {
	target, tip := p.Targets[0], p.Heads[0]
	project, repo := target.Project, target.Item.RepositoryID
	f, err := s.fetchCache(ctx, tx, a, target, tip, true)
	if err != nil {
		return Operation{}, err
	}
	if err = s.activateFetch(ctx, tx, a, target, f); err != nil {
		return Operation{}, err
	}
	if err = s.verifyStoredGitArchiveWith(ctx, tx, a.TenantID, project, f.Archive, f.pack, newFetchBudget().verifyCached); err != nil {
		return Operation{}, gitArchiveError(err)
	}
	digest, err := contentDigest(f.Archive)
	if err != nil || digest != f.Digest || f.Archive.HeadOID != tip || f.Archive.BranchRef != target.Ref || f.Archive.ObjectFormat != target.Format {
		return Operation{}, fetchConflict()
	}
	item := target.Item
	item.RevisionID = NewID("git-rev")
	stage := gitConnectorStage{Digest: digest, Version: p.Version}
	stage.Archive, stage.Pack, stage.MountPath = f.Archive, f.pack, item.MountPath
	if p.Base.ID != "" {
		stage.BaseRevision = &p.Base.ID
	}
	result, err := s.publishGitRevision(ctx, tx, a, project, item, stage)
	if err != nil {
		return Operation{}, err
	}
	tag, err := tx.Exec(ctx, `UPDATE remote_fetch_cache SET revision_id=$7
		WHERE tenant_id=$1 AND project_id=$2 AND repository_id=$3 AND scope_hash=$4 AND ref=$5 AND head=$6`, a.TenantID, project, repo, p.Scope, target.Ref, tip, result.SourceVersion)
	if err != nil {
		return Operation{}, err
	}
	if tag.RowsAffected() != 1 {
		return Operation{}, fetchConflict()
	}
	tag, err = tx.Exec(ctx, `UPDATE remote_import_pins SET revision_id=$4 WHERE tenant_id=$1 AND user_id=$2 AND key_hash=$3
		AND scope_hash=$5 AND tip=$6 AND revision_id IS NULL AND api_key_id=$7 AND request_hash=$8 AND project_id=$9 AND repository_id=$10 AND version=$11
		AND base_id IS NOT DISTINCT FROM $12`, a.TenantID, a.UserID, p.Key[:], result.RevisionID, p.Scope, tip, a.KeyID, p.Request, project, repo, p.Version, stage.BaseRevision)
	if err != nil {
		return Operation{}, err
	}
	if tag.RowsAffected() != 1 {
		return Operation{}, fetchConflict()
	}
	op, err := completedSourceImport(ctx, tx, cmd, a, result)
	if err != nil {
		return Operation{}, err
	}
	grant, err := s.fetchGrant(ctx, tx, a, project, repo, target.Ref)
	if err != nil || grant.Scope != p.Scope {
		return Operation{}, unavailableSecret()
	}
	return op, checkFetchDeadline(ctx, tx, a, grant.Request.Expires)
}
