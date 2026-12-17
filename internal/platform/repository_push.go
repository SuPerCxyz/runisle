package platform

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const repositoryPushAction = "repository.push"
const pushPurpose = "repository_push"

func (s *Service) HasRepositoryPush(actor Actor) bool {
	return s != nil && s.objects != nil && s.repositoryProbe != nil && s.HasRepositorySecret(actor, pushPurpose)
}

// Workers only claim operations configured for their deployment. Keep an
// expired binding eligible for settlement but never for a remote request.
func (s *Service) repositoryPushWorkerKeys() []string {
	keys := []string{}
	if s.objects != nil && s.repositoryProbe != nil {
		for _, source := range s.repositorySecrets {
			if source.Purpose == pushPurpose {
				keys = append(keys, strings.Join([]string{source.Tenant, source.User, source.Project, source.Repository}, "/"))
			}
		}
	}
	return keys
}

type RepositoryPushInput struct {
	Project     string `json:"project_id"`
	Repository  string `json:"repository_id"`
	Workspace   string `json:"workspace_id"`
	Source      string `json:"source_revision"`
	Destination string `json:"destination_ref"`
	Remote      string `json:"remote_name"`
}

func (in *RepositoryPushInput) validate() error {
	if !ValidID(in.Project) || !ValidID(in.Repository) || !ValidID(in.Workspace) || !ValidID(in.Source) || !validGitBranch(in.Destination) || in.Remote != "" && !repositoryName.MatchString(in.Remote) {
		return Invalid("Choose one registered remote, saved source revision and one full refs/heads/ branch.")
	}
	return nil
}

type RepositoryPushPlan struct {
	RepositoryPushInput
	Version           int    `json:"workspace_version"`
	ProjectVersion    int    `json:"project_version"`
	Checkpoint        string `json:"checkpoint_id"`
	Origin            string `json:"target_url"`
	Instance          string `json:"provider_instance_id"`
	ProviderID        string `json:"provider_repo_id,omitempty"`
	Ref               string `json:"credential_connection_id"`
	SecretRef         string `json:"secret_ref"`
	CredentialVersion int    `json:"secret_version"`
	Archive           string `json:"archive_sha256"`
	Format            string `json:"object_format"`
	Head              string `json:"new_tip"`
	Expected          string `json:"expected_old_tip"`
	Bytes             int64  `json:"pack_bytes"`
	Digest            string `json:"request_digest,omitempty"`
}

func (p RepositoryPushPlan) policy(actor Actor) (policyBinding, error) {
	p.Digest = ""
	return bindPolicy(actor, repositoryPushAction, "repository:push", p.Project, p.Version, p)
}

// A repository may have several explicitly approved push targets. Never
// guess an alias when the caller did not specify one.
func resolvePushAlias(ctx context.Context, tx pgx.Tx, actor Actor, in *RepositoryPushInput) error {
	if in.Remote != "" {
		return nil
	}
	var count int
	err := tx.QueryRow(ctx, `SELECT count(*),coalesce(min(v.remote_name),'') FROM repository_secret_versions v
 JOIN secret_refs k ON (v.tenant_id,v.ref_id,v.version)=(k.tenant_id,k.id,k.version)
 WHERE v.tenant_id=$1 AND v.project_id=$2 AND v.repository_id=$3 AND v.user_id=$4 AND v.purpose='repository_push'
 AND v.closed_at IS NULL AND k.revoked_at IS NULL AND v.expires_at>clock_timestamp()`, actor.TenantID, in.Project, in.Repository, actor.UserID).Scan(&count, &in.Remote)
	if err != nil {
		return err
	}
	if count == 0 {
		return Forbidden()
	}
	if count != 1 {
		return conflicts("AMBIGUOUS_REMOTE", "Select an approved push remote explicitly.")
	}
	return nil
}

func authorizePush(ctx context.Context, in RepositoryPushInput) func(pgx.Tx, Actor) error {
	return func(tx pgx.Tx, actor Actor) error {
		if err := requireAdmin(tx, actor); err != nil {
			return err
		}
		if err := authorizeProjectWrite(ctx, tx, actor, in.Project); err != nil {
			return err
		}
		if in.Workspace != "" {
			var matched bool
			err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workspaces WHERE tenant_id=$1 AND project_id=$2 AND id=$3)`, actor.TenantID, in.Project, in.Workspace).Scan(&matched)
			if err != nil {
				return err
			}
			if !matched {
				return NotFound()
			}
		}
		_, err := currentActor(ctx, tx, actor)
		return err
	}
}

// Pin the exact checkpoint, physical repository identity and credential
// revision. Unverified cloud identities cannot be silently remapped by URL.
func (s *Service) pushSnapshot(ctx context.Context, tx pgx.Tx, actor Actor, in RepositoryPushInput, version *int) (RepositoryPushPlan, GitRepositoryRevision, error) {
	if err := resolvePushAlias(ctx, tx, actor, &in); err != nil {
		return RepositoryPushPlan{}, GitRepositoryRevision{}, err
	}
	plan := RepositoryPushPlan{RepositoryPushInput: in}
	w, c, revision, err := commitSnapshot(ctx, tx, actor, WorkspaceGitCommitInput{Workspace: in.Workspace, Repository: in.Repository, ExpectedHead: in.Source, Version: version}, "")
	if err != nil {
		return plan, revision, err
	}
	if w.ProjectID != in.Project || c.ProjectID != in.Project || revision.RepositoryID != in.Repository {
		return plan, revision, NotFound()
	}
	if revision.Archive.HeadOID == "" {
		return plan, revision, conflicts("GIT_UNBORN", "Commit the selected workspace branch before planning a push.")
	}
	plan.Version, plan.Checkpoint, plan.Archive, plan.Format, plan.Head = w.Version, c.ID, revision.Digest, revision.Archive.ObjectFormat, revision.Archive.HeadOID
	err = tx.QueryRow(ctx, `SELECT p.version,coalesce(r.provider_instance_id,''),coalesce(r.provider_repo_id,'')
 FROM project_repositories r JOIN projects p ON (r.tenant_id,r.project_id)=(p.tenant_id,p.id)
 WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.id=$3 AND p.state='active' FOR SHARE OF r`, actor.TenantID, in.Project, in.Repository).
		Scan(&plan.ProjectVersion, &plan.Instance, &plan.ProviderID)
	if err != nil {
		return plan, revision, visibleError(err)
	}
	link, err := s.repositoryConnection(ctx, tx, actor, in.Project, in.Repository, in.Remote, pushPurpose)
	if err != nil {
		return plan, revision, err
	}
	remote, err := parseRepositoryHTTPS(link.Remote)
	if err != nil || s.repositoryProbe == nil || !s.repositoryProbe.origins[repositoryOrigin(remote)] || link.Version < 1 || !ValidID(link.Ref) || !ValidID(link.SecretRef) {
		return plan, revision, Unsupported("No approved HTTPS connection is available for this repository.")
	}
	if plan.Instance == "" {
		if strings.EqualFold(remote.Hostname(), githubCloudInstance) {
			return plan, revision, conflicts("BINDING_CONFLICT", "Verify the GitHub repository identity first.")
		}
		plan.Instance = repositoryOrigin(remote)
	}
	plan.Origin, plan.Ref, plan.SecretRef, plan.CredentialVersion = link.Remote, link.Ref, link.SecretRef, link.Version
	if err := verifyManifestReferences(ctx, tx, actor.TenantID, in.Project, []File{revision.pack}); err != nil {
		return plan, revision, gitArchiveError(err)
	}
	return plan, revision, nil
}

func (s *Service) pushEndpoint(ctx context.Context, tx pgx.Tx, actor Actor, p RepositoryPushPlan) (pushEndpoint, error) {
	var endpoint pushEndpoint
	target, err := parseRepositoryHTTPS(p.Origin)
	if err != nil || s.repositoryProbe == nil || !s.repositoryProbe.origins[repositoryOrigin(target)] {
		return endpoint, Forbidden()
	}
	link, err := s.repositoryConnection(ctx, tx, actor, p.Project, p.Repository, p.Remote, pushPurpose)
	if err != nil {
		return endpoint, err
	}
	if link.Remote != p.Origin || link.Version != p.CredentialVersion || link.Ref != p.Ref || link.SecretRef != p.SecretRef {
		return endpoint, StaleVersion()
	}
	var expires time.Time
	if err = tx.QueryRow(ctx, `SELECT expires_at FROM api_keys WHERE tenant_id=$1 AND user_id=$2 AND id=$3 AND revoked_at IS NULL AND expires_at>clock_timestamp()`, actor.TenantID, actor.UserID, actor.KeyID).Scan(&expires); err != nil {
		return endpoint, Forbidden()
	}
	if p.ProviderID != "" {
		name, ok := githubRepositoryPath(p.Origin)
		if !ok || !allowsGitHubCloud(s.repositoryProbe) || p.Instance != githubCloudInstance {
			return endpoint, Forbidden()
		}
		actual := s.repositoryProbe.githubIdentity(ctx, p.Origin)
		if actual == nil {
			// The push credential is never sent to the API origin.
			probe, err := s.repositoryConnection(ctx, tx, actor, p.Project, p.Repository, p.Remote, "repository_probe")
			if err != nil || probe.Remote != p.Origin || probe.Ref == p.Ref {
				return endpoint, Forbidden()
			}
			auth, err := s.repositorySecret(ctx, tx, actor, p.Project, p.Repository, p.Origin, "repository_probe", probe.Ref)
			if err != nil || auth.Version != probe.Version {
				return endpoint, Forbidden()
			}
			if expires.Before(auth.expires) {
				auth.expires = expires
			}
			result, err := s.repositoryProbe.lookupGitHubWithCredential(ctx, name, auth)
			if err != nil {
				return endpoint, err
			}
			actual = &result
		}
		if actual == nil || actual.ProviderInstanceID != p.Instance || actual.ProviderID != p.ProviderID {
			return endpoint, conflicts("BINDING_CONFLICT", "The verified repository identity could not be confirmed.")
		}
	} else if p.Instance != repositoryOrigin(target) {
		return endpoint, Forbidden()
	}
	credential, err := s.repositorySecret(ctx, tx, actor, p.Project, p.Repository, p.Origin, pushPurpose, p.Ref)
	if err != nil {
		return endpoint, err
	}
	if credential.Version != p.CredentialVersion || credential.Username == "" || credential.Token == "" || strings.ContainsAny(credential.Username, ":\x00\r\n") {
		return endpoint, Forbidden()
	}
	if credential.expires.Before(expires) {
		expires = credential.expires
	}
	return pushEndpoint{probe: s.repositoryProbe, remote: target, credential: credential, expires: expires}, nil
}

// Only objects reachable from the reviewed commit are transmitted. In
// particular, index-only blobs in the stored workspace pack are excluded.
func (s *Service) preparePushPack(ctx context.Context, actor Actor, p RepositoryPushPlan, revision GitRepositoryRevision, use func(io.Reader, int64) error) error {
	store, err := s.objectStore()
	if err != nil {
		return err
	}
	stage, err := s.reserveArchiveTransfer(ctx, actor, 2*revision.Archive.PackSize)
	if err != nil {
		return err
	}
	defer stage.release()
	defer stage.file.Close()
	pack, err := loadGitRepack(ctx, revision, store, actor, stage)
	if err != nil {
		return gitArchiveError(err)
	}
	if p.Expected == p.Head {
		return conflicts("ALREADY_CURRENT", "The remote branch already points to this commit.")
	}
	if p.Expected != strings.Repeat("0", 2*pack.width) {
		included, err := pack.reachable(ctx, p.Head, nil)
		if err != nil {
			return gitArchiveError(err)
		}
		if !included[p.Expected] || pack.objects[p.Expected].kind != 1 {
			return conflicts("NON_FAST_FORWARD", "The remote tip is not a verified ancestor. Synchronize and review a new plan.")
		}
	}
	start, size, err := pack.write(ctx, p.Head, nil)
	if err != nil {
		return gitArchiveError(err)
	}
	return use(section(stage, start, size), size)
}

func (s *Service) PlanRepositoryPush(ctx context.Context, actor Actor, in RepositoryPushInput, version *int) (RepositoryPushPlan, error) {
	if err := in.validate(); err != nil {
		return RepositoryPushPlan{}, err
	}
	var plan RepositoryPushPlan
	var revision GitRepositoryRevision
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		live, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if err = authorizePush(ctx, in)(tx, live); err != nil {
			return err
		}
		plan, revision, err = s.pushSnapshot(ctx, tx, live, in, version)
		if err != nil {
			return err
		}
		endpoint, err := s.pushEndpoint(ctx, tx, live, plan)
		if err != nil {
			return err
		}
		if _, err = currentActor(ctx, tx, live); err != nil {
			return err
		}
		plan.Expected, err = endpoint.head(ctx, in.Destination, plan.Format)
		return err
	})
	if err != nil {
		return RepositoryPushPlan{}, err
	}
	err = s.preparePushPack(ctx, actor, plan, revision, func(_ io.Reader, size int64) error { plan.Bytes = size; return nil })
	if err != nil {
		return RepositoryPushPlan{}, err
	}
	policy, err := plan.policy(actor)
	if err != nil {
		return RepositoryPushPlan{}, err
	}
	plan.Digest = policy.digest
	if live, err := s.RevalidateActor(ctx, actor); err != nil || live.Role != "admin" {
		return RepositoryPushPlan{}, Forbidden()
	}
	return plan, nil
}

func (s *Service) ApproveRepositoryPush(ctx context.Context, cmd Command, plan RepositoryPushPlan, version int) (PolicyGrant, error) {
	if err := plan.validate(); err != nil {
		return PolicyGrant{}, err
	}
	if plan.Version != version || !digestPattern.MatchString(plan.Digest) {
		return PolicyGrant{}, Invalid("Review the current push plan before approval.")
	}
	// Rebuild the reviewed plan on the server rather than trusting client claims.
	live, err := s.PlanRepositoryPush(ctx, cmd.Actor, plan.RepositoryPushInput, &version)
	if err != nil {
		return PolicyGrant{}, err
	}
	if live != plan {
		return PolicyGrant{}, conflicts("PREVIEW_CHANGED", "The workspace, connection or remote tip changed. Review a new plan.")
	}
	return mutate(ctx, s, cmd, "repository.push.grant", []any{cmd.Actor.KeyID, plan}, authorizePush(ctx, plan.RepositoryPushInput), func(tx pgx.Tx, actor Actor) (PolicyGrant, error) {
		if err := s.comparePushSnapshot(ctx, tx, actor, plan); err != nil {
			return PolicyGrant{}, err
		}
		binding, err := plan.policy(actor)
		if err != nil {
			return PolicyGrant{}, err
		}
		grant, err := binding.issue(ctx, tx, actor)
		if err != nil {
			return grant, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO repository_push_approvals(tenant_id,grant_id,plan) VALUES($1,$2,$3)`, actor.TenantID, grant.ID, plan)
		if err != nil {
			return grant, err
		}
		return grant, record(ctx, tx, cmd, &plan.Project, nil, "repository.push.grant", grant.ID, "approved")
	})
}

func (s *Service) comparePushSnapshot(ctx context.Context, tx pgx.Tx, actor Actor, plan RepositoryPushPlan) error {
	now, _, err := s.pushSnapshot(ctx, tx, actor, plan.RepositoryPushInput, &plan.Version)
	if err != nil {
		return err
	}
	now.Bytes, now.Expected, now.Digest = plan.Bytes, plan.Expected, plan.Digest
	if now != plan {
		return StaleVersion()
	}
	return nil
}

func (s *Service) RevokeRepositoryPush(ctx context.Context, cmd Command, project, repository, grant string, version int) (PolicyGrant, error) {
	if !ValidID(project) || !ValidID(repository) || !ValidID(grant) {
		return PolicyGrant{}, Invalid("Invalid push grant.")
	}
	return mutate(ctx, s, cmd, "repository.push.revoke", []any{cmd.Actor.KeyID, project, repository, grant, version}, authorizePush(ctx, RepositoryPushInput{Project: project}), func(tx pgx.Tx, actor Actor) (PolicyGrant, error) {
		var result PolicyGrant
		err := tx.QueryRow(ctx, `UPDATE operation_policy_grants g SET revoked_at=clock_timestamp()
   FROM repository_push_approvals a WHERE g.tenant_id=$1 AND g.user_id=$2 AND g.key_id=$3 AND g.project_id=$4 AND g.id=$5 AND g.expected_version=$6
   AND g.action='repository.push' AND g.scope='repository:push' AND g.used_at IS NULL AND g.revoked_at IS NULL
   AND (a.tenant_id,a.grant_id)=(g.tenant_id,g.id) AND a.plan->>'repository_id'=$7 RETURNING g.id,g.expires_at,g.request_digest`,
			actor.TenantID, actor.UserID, actor.KeyID, project, grant, version, repository).Scan(&result.ID, &result.ExpiresAt, &result.Digest)
		if err != nil {
			return result, visibleError(err)
		}
		return result, record(ctx, tx, cmd, &project, nil, "repository.push.revoke", grant, "revoked")
	})
}

func (s *Service) PushRepository(ctx context.Context, cmd Command, in RepositoryPushInput, version *int) (Operation, error) {
	if err := in.validate(); err != nil {
		return Operation{}, err
	}
	return mutate(ctx, s, cmd, repositoryPushAction, []any{cmd.Actor.KeyID, in, version}, authorizePush(ctx, in), func(tx pgx.Tx, actor Actor) (Operation, error) {
		var plan RepositoryPushPlan
		err := tx.QueryRow(ctx, `SELECT a.plan FROM operation_policy_grants g JOIN repository_push_approvals a
   ON (a.tenant_id,a.grant_id)=(g.tenant_id,g.id)
   WHERE g.tenant_id=$1 AND g.user_id=$2 AND g.key_id=$3 AND g.project_id=$4 AND g.action='repository.push'
   AND g.scope='repository:push' AND g.used_at IS NULL AND g.revoked_at IS NULL AND g.expires_at>clock_timestamp() FOR UPDATE OF g`, actor.TenantID, actor.UserID, actor.KeyID, in.Project).Scan(&plan)
		if errors.Is(err, pgx.ErrNoRows) {
			return Operation{}, Forbidden()
		}
		if err != nil {
			return Operation{}, err
		}
		if err := resolvePushAlias(ctx, tx, actor, &in); err != nil {
			return Operation{}, err
		}
		if plan.RepositoryPushInput != in {
			return Operation{}, Forbidden()
		}
		if version != nil && *version != plan.Version {
			return Operation{}, StaleVersion()
		}
		if err := s.comparePushSnapshot(ctx, tx, actor, plan); err != nil {
			return Operation{}, err
		}
		binding, err := plan.policy(actor)
		if err != nil {
			return Operation{}, err
		}
		op, err := enqueueGitOperation(ctx, tx, cmd, actor, in.Project, in.Repository, repositoryPushAction, map[string]string{"request_digest": binding.digest})
		if err != nil {
			return Operation{}, err
		}
		if err = binding.consume(ctx, tx, actor, op.ID); err != nil {
			return Operation{}, err
		}
		target, err := parseRepositoryHTTPS(plan.Origin)
		if err != nil {
			return Operation{}, err
		}
		branchKey := repositoryOrigin(target) + strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(target.Path), "/"), ".git")
		if plan.ProviderID != "" {
			branchKey = plan.Instance + "/" + plan.ProviderID
		}
		remoteHash, err := contentDigest(branchKey)
		if err != nil {
			return Operation{}, err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO repository_pushes(tenant_id,operation_id,project_id,repository_id,workspace_id,checkpoint_id,remote_digest,destination,plan)
   VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT DO NOTHING`, actor.TenantID, op.ID, in.Project, in.Repository, in.Workspace, plan.Checkpoint, remoteHash, in.Destination, plan)
		if err != nil {
			return Operation{}, err
		}
		if tag.RowsAffected() != 1 {
			return Operation{}, conflicts("PUSH_PENDING", "An earlier request for this remote branch needs reconciliation.")
		}
		return op, nil
	})
}
