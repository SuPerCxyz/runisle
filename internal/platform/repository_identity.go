package platform

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const githubCloudInstance = "github.com"

var githubRepositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

func githubRepositoryPath(remote string) (string, bool) {
	if strings.ContainsAny(remote, "?#%\\") || len(remote) > 8192 {
		return "", false
	}
	var name string
	if strings.HasPrefix(remote, "git@github.com:") {
		name = strings.TrimPrefix(remote, "git@github.com:")
	} else {
		u, err := url.Parse(remote)
		if err != nil || !strings.EqualFold(u.Hostname(), githubCloudInstance) || strings.HasSuffix(u.Host, ":") || u.RawQuery != "" || u.Fragment != "" ||
			u.ForceQuery || u.RawPath != "" || strings.ContainsAny(remote, "%\\") {
			return "", false
		}
		switch u.Scheme {
		case "https":
			if (u.Port() != "" && u.Port() != "443") || u.User != nil {
				return "", false
			}
		case "ssh":
			if u.User == nil || u.User.Username() != "git" || (u.Port() != "" && u.Port() != "22") {
				return "", false
			}
			if _, hasPassword := u.User.Password(); hasPassword {
				return "", false
			}
		default:
			return "", false
		}
		name = strings.TrimPrefix(u.Path, "/")
	}
	name = strings.TrimSuffix(strings.TrimSuffix(name, "/"), ".git")
	parts := strings.Split(name, "/")
	if len(parts) != 2 {
		return "", false
	}
	for _, item := range parts {
		if !githubRepositoryName.MatchString(item) || item == "." || item == ".." {
			return "", false
		}
	}
	return strings.ToLower(name), true
}

type RepositoryIdentity struct {
	ProviderInstanceID string `json:"provider_instance_id"`
	ProviderID         string `json:"provider_repo_id"`
	CanonicalPath      string `json:"canonical_path"`
}

func (s *Service) VerifyRepositoryIdentity(ctx context.Context, cmd Command, project, repository, remote string) (RepositoryIdentity, error) {
	return s.VerifyRepositoryIdentityWithConnection(ctx, cmd, project, repository, remote, "")
}

func (s *Service) VerifyRepositoryIdentityWithConnection(ctx context.Context, cmd Command, project, repository, remote, connection string) (RepositoryIdentity, error) {
	return s.VerifyRepositoryChange(ctx, cmd, project, repository, remote, connection, "")
}

func (s *Service) VerifyRepositoryChange(ctx context.Context, cmd Command, project, repository, remote, connection, previous string) (RepositoryIdentity, error) {
	return s.VerifyRepositoryEvidence(ctx, cmd, project, repository, remote, connection, previous, "")
}

func (s *Service) VerifyRepositoryEvidence(ctx context.Context, cmd Command, project, repository, remote, connection, previous, expected string) (RepositoryIdentity, error) {
	name, ok := githubRepositoryPath(remote)
	if !ValidID(project) || !ValidID(repository) || !ok {
		return RepositoryIdentity{}, Invalid("An existing repository and recognized GitHub Cloud URL are required.")
	}
	if s.repositoryProbe == nil || !allowsGitHubCloud(s.repositoryProbe) {
		return RepositoryIdentity{}, Unsupported("GitHub Cloud identity verification is not configured.")
	}
	if previous != "" && !ValidID(previous) {
		return RepositoryIdentity{}, Invalid("A valid alias revision is required.")
	}
	payload := []string{project, repository, name}
	if expected != "" {
		if !repositoryName.MatchString(expected) {
			return RepositoryIdentity{}, Invalid("A valid provider ID is required.")
		}
		payload = append(payload, "expected", expected)
	}
	if previous != "" {
		payload = append(payload, "previous", previous)
	}
	var credential repositoryCredential
	if connection != "" {
		payload = append(payload, connection)
	}
	var conflict *RepositoryIdentity
	var started time.Time
	var denied bool
	value, err := mutate(ctx, s, cmd, "repository.identity.verify", payload, func(tx pgx.Tx, actor Actor) error {
		if err := authorizeProjectWrite(ctx, tx, actor, project); err != nil {
			return err
		}
		if connection != "" {
			var err error
			credential, err = s.repositorySecret(ctx, tx, actor, project, repository, remote, "repository_probe", connection)
			return err
		}
		var id string
		err := tx.QueryRow(ctx, `SELECT id FROM project_repositories WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
			actor.TenantID, project, repository).Scan(&id)
		return visibleError(err)
	}, func(tx pgx.Tx, actor Actor) (RepositoryIdentity, error) {
		started = time.Now().UTC()
		var current, instance, stable, oldURL, source string
		var contested bool
		err := tx.QueryRow(ctx, `SELECT coalesce(a.id,''),coalesce(a.instance,''),coalesce(a.provider_id,''),coalesce(a.canonical_url,''),coalesce(a.source,''),a.conflict_at IS NOT NULL
		FROM project_repositories r JOIN projects p ON (p.tenant_id,p.id)=(r.tenant_id,r.project_id)
		 LEFT JOIN repository_aliases a ON (a.tenant_id,a.project_id,a.repository_id)=(r.tenant_id,r.project_id,r.id) AND a.superseded_at IS NULL
		 WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.id=$3 AND p.state='active' FOR UPDATE OF r`,
			actor.TenantID, project, repository).Scan(&current, &instance, &stable, &oldURL, &source, &contested)
		if err != nil {
			return RepositoryIdentity{}, visibleError(err)
		}
		if source == "admin_mapping" {
			return RepositoryIdentity{}, identityChanged()
		}
		if (previous != "" || expected != "" || contested) && previous != current {
			return RepositoryIdentity{}, StaleVersion()
		}
		var resolved RepositoryIdentity
		if connection == "" {
			resolved, err = s.repositoryProbe.lookupGitHub(ctx, name)
		} else {
			resolved, err = s.repositoryProbe.lookupGitHubWithCredential(ctx, name, credential)
			if err == nil {
				_, err = s.repositorySecret(ctx, tx, actor, project, repository, remote, "repository_probe", connection)
			}
			if err == nil {
				err = audit(ctx, tx, cmd, "secret.probe", connection, "verified")
			}
		}
		if err != nil {
			denied = true
			return RepositoryIdentity{}, err
		}
		if expected != "" && expected != resolved.ProviderID || stable != "" && (instance != resolved.ProviderInstanceID || stable != resolved.ProviderID) {
			conflict = &resolved
			return RepositoryIdentity{}, identityChanged()
		}
		if current != "" && oldURL != providerURL(resolved.CanonicalPath) && previous != current {
			return RepositoryIdentity{}, StaleVersion()
		}
		if _, err = currentActor(ctx, tx, actor); err != nil {
			return RepositoryIdentity{}, err
		}
		tag, err := tx.Exec(ctx, `UPDATE project_repositories SET provider_instance_id=$4,provider_repo_id=$5,canonical_path=$6,identity_verified_at=now()
			WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND (provider_repo_id IS NULL OR (provider_instance_id=$4 AND provider_repo_id=$5))`,
			actor.TenantID, project, repository, resolved.ProviderInstanceID, resolved.ProviderID, resolved.CanonicalPath)
		if err != nil {
			return RepositoryIdentity{}, err
		}
		if tag.RowsAffected() != 1 {
			return RepositoryIdentity{}, identityChanged()
		}
		if err = saveProviderAlias(ctx, tx, actor, project, repository, resolved, connection, started); err != nil {
			return RepositoryIdentity{}, err
		}
		return resolved, record(ctx, tx, cmd, &project, nil, "repository.identity.verify", repository, "verified")
	})
	if denied {
		if problem := s.expireObservedURL(ctx, cmd.Actor, providerURL(name), connection, started); problem != nil {
			return RepositoryIdentity{}, problem
		}
	}
	if conflict != nil {
		if _, problem := s.observeProvider(ctx, cmd.Actor, *conflict, connection, started); problem != nil {
			return RepositoryIdentity{}, problem
		}
	}
	return value, err
}

func allowsGitHubCloud(p *repositoryProbeClient) bool {
	return p.origins["https://github.com:443"] && p.origins["https://api.github.com:443"]
}

func (p *repositoryProbeClient) lookupGitHub(ctx context.Context, name string) (RepositoryIdentity, error) {
	if p.exchange != nil {
		if !allowsGitHubCloud(p) {
			return RepositoryIdentity{}, Forbidden()
		}
		observation, err := p.publicExchange(ctx, providerURL(name), false)
		if err != nil || observation.Identity == nil || observation.Status != "verified" || observation.Identity.CanonicalPath != name {
			return RepositoryIdentity{}, Unsupported("GitHub identity could not be verified.")
		}
		return *observation.Identity, nil
	}
	var status string
	return p.lookupGitHubAuthorized(ctx, name, "", &status)
}

func (p *repositoryProbeClient) lookupGitHubAuthorized(ctx context.Context, name, token string, status *string) (RepositoryIdentity, error) {
	*status = "unknown"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/"+name, nil)
	if err != nil {
		return RepositoryIdentity{}, err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Cache-Control", "no-store")
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	request.Header.Set("User-Agent", "RunIsle")
	res, err := p.client.Do(request)
	if err != nil {
		*status = "unreachable"
		return RepositoryIdentity{}, Unsupported("GitHub identity could not be verified.")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		switch {
		case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
			*status = "auth_required_or_not_found"
		case res.StatusCode == http.StatusForbidden:
			*status = "forbidden"
		case res.StatusCode >= 500:
			*status = "unreachable"
		}
		return RepositoryIdentity{}, Unsupported("GitHub identity could not be verified.")
	}
	var body struct {
		ID       json.Number `json:"id"`
		FullName string      `json:"full_name"`
		CloneURL string      `json:"clone_url"`
		SSHURL   string      `json:"ssh_url"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, res.Body, 128<<10)).Decode(&body); err != nil {
		return RepositoryIdentity{}, Unsupported("GitHub identity evidence is invalid.")
	}
	id, err := body.ID.Int64()
	canonical, ok := githubRepositoryPath(body.CloneURL)
	ssh, sshOK := githubRepositoryPath(body.SSHURL)
	if err != nil || id < 1 || !ok || !sshOK || canonical != ssh || canonical != strings.ToLower(body.FullName) || canonical != name {
		return RepositoryIdentity{}, Unsupported("GitHub identity evidence does not match the requested repository.")
	}
	return RepositoryIdentity{ProviderInstanceID: githubCloudInstance, ProviderID: body.ID.String(), CanonicalPath: canonical}, nil
}

func (p *repositoryProbeClient) githubIdentity(ctx context.Context, remote string) *RepositoryIdentity {
	name, ok := githubRepositoryPath(remote)
	if p == nil || !ok || !allowsGitHubCloud(p) {
		return nil
	}
	identity, err := p.lookupGitHub(ctx, name)
	if err != nil {
		return nil
	}
	return &identity
}

func readVerifiedRepository(ctx context.Context, query queryRow, actor Actor, identity RepositoryIdentity) (*string, bool, error) {
	var id *string
	var present bool
	err := query.QueryRow(ctx, `SELECT CASE WHEN count(*)=1 THEN min(r.id) END,count(*)>0 FROM project_repositories r JOIN projects p ON (p.tenant_id,p.id)=(r.tenant_id,r.project_id)
		WHERE r.tenant_id=$1 AND r.provider_instance_id=$4 AND r.provider_repo_id=$5
		AND p.state NOT IN ('deleting','deleted') AND `+readProjectPermission,
		actor.TenantID, actor.UserID, actor.Role, identity.ProviderInstanceID, identity.ProviderID).Scan(&id, &present)
	return id, present, err
}

func (id RepositoryIdentity) canonical() string { return id.ProviderInstanceID + ":" + id.ProviderID }
