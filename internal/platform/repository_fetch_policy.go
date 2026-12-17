package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Only an operator can opt a specific validated read connection into
// object transport. Retiring the underlying connection also retires fetch.
type repositoryFetchPolicy struct {
	Tenant     string              `json:"tenant_id"`
	User       string              `json:"user_id"`
	Project    string              `json:"project_id"`
	Repository string              `json:"repository_id"`
	Connection string              `json:"credential_connection_id"`
	Version    int                 `json:"credential_version"`
	Alias      string              `json:"alias_id"`
	Remote     string              `json:"repository_url"`
	Refs       []string            `json:"refs"`
	Username   string              `json:"username"`
	File       string              `json:"token_file"`
	Expires    time.Time           `json:"expires_at"`
	Import     *remoteImportPolicy `json:"import,omitempty"`
}

func (s *Service) ConfigureRepositoryFetchFile(file string) error {
	if s.repositoryProbe == nil || len(s.repositorySecrets) == 0 || s.fetchPolicies != "" || !filepath.IsAbs(file) || filepath.Clean(file) != file {
		return unavailableSecret()
	}
	if _, err := s.readFetchPolicies(file); err != nil {
		return err
	}
	s.fetchPolicies = file
	s.fetchExchange = isolateRepositoryFetch
	return nil
}

func (s *Service) readFetchPolicies(file string) ([]repositoryFetchPolicy, error) {
	data, err := readRepositorySecretFile(file, 512<<10)
	if err != nil {
		return nil, unavailableSecret()
	}
	var result []repositoryFetchPolicy
	d := json.NewDecoder(strings.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&result) != nil || !errors.Is(d.Decode(new(any)), io.EOF) || result == nil || len(result) > 512 {
		return nil, unavailableSecret()
	}
	used := map[string]bool{}
	for _, v := range result {
		for _, id := range []string{v.Tenant, v.User, v.Project, v.Repository, v.Connection, v.Alias} {
			if !ValidID(id) {
				return nil, unavailableSecret()
			}
		}
		k := strings.Join([]string{v.Tenant, v.User, v.Project, v.Repository}, "/")
		if used[k] || v.Version < 1 || v.Expires.IsZero() || !repositoryName.MatchString(v.Username) || !filepath.IsAbs(v.File) || filepath.Clean(v.File) != v.File || len(v.Refs) < 1 || len(v.Refs) > 64 {
			return nil, unavailableSecret()
		}
		u, err := parseRepositoryHTTPS(v.Remote)
		if err != nil || u.String() != v.Remote || !s.aliasEnabled(v.Remote) || len(u.Path) > 2048 || !repositoryPath.MatchString(u.Path) || strings.HasSuffix(u.Path, "/") {
			return nil, unavailableSecret()
		}
		if p := v.Import; p != nil && (!p.valid() || !slices.Contains(v.Refs, p.Ref)) {
			return nil, unavailableSecret()
		}
		used[k] = true
		for _, ref := range v.Refs {
			if !validGitBranch(ref) {
				return nil, unavailableSecret()
			}
		}
	}
	return result, nil
}

type remoteReadGrant struct {
	Policy     *remoteImportPolicy
	Connection string
	Scope      string
	Probe      repositoryCredential
	Provider   string
	Request    remoteReadRequest
}

func (s *Service) fetchGrant(ctx context.Context, tx pgx.Tx, a Actor, project, repo, ref string) (remoteReadGrant, error) {
	var out remoteReadGrant
	if s.fetchExchange == nil || s.fetchPolicies == "" {
		return out, unavailableSecret()
	}
	policies, err := s.readFetchPolicies(s.fetchPolicies)
	if err != nil {
		return out, err
	}
	for _, v := range policies {
		if v.Tenant != a.TenantID || v.User != a.UserID || v.Project != project || v.Repository != repo || !slices.Contains(v.Refs, ref) {
			continue
		}
		binding, probe, err := s.authorizeRepositorySecret(ctx, tx, a, project, repo, "", "repository_probe", v.Connection)
		if err != nil || binding.Version != v.Version || binding.Remote != v.Remote {
			return out, unavailableSecret()
		}
		// A historical alias, superseded mapping or expired identity is never a fetch grant.
		var instance, source, provider string
		var until time.Time
		err = tx.QueryRow(ctx, `SELECT m.instance,m.provider_id,m.source,least(m.expires_at,i.expires_at,$6::timestamptz)
   FROM repository_aliases m JOIN project_identities i ON (m.tenant_id,m.project_id)=(i.tenant_id,i.project_id)
   JOIN project_repositories r ON (r.tenant_id,r.project_id,r.id)=(m.tenant_id,m.project_id,m.repository_id)
   WHERE m.tenant_id=$1 AND m.project_id=$2 AND m.repository_id=$3 AND m.id=$4 AND m.canonical_url=$5
   AND m.superseded_at IS NULL AND m.conflict_at IS NULL AND i.revoked_at IS NULL AND i.kind='git_repository'
   AND (m.source='admin_mapping' AND i.id=m.identity_id AND i.issuer_instance='admin_mapping' AND i.evidence_ref=m.id
    OR m.source='provider_api' AND i.issuer_instance='repository_registry' AND i.evidence_ref=r.id
        AND (r.provider_instance_id,r.provider_repo_id)=(m.instance,m.provider_id))
   AND least(m.expires_at,i.expires_at,$6::timestamptz)>clock_timestamp() FOR SHARE OF m,i,r`,
			a.TenantID, project, repo, v.Alias, v.Remote, minDeadline(v.Expires, probe.expires)).Scan(&instance, &provider, &source, &until)
		if errors.Is(err, pgx.ErrNoRows) {
			return out, identityChanged()
		}
		if err != nil {
			return out, err
		}
		secret, err := readRepositoryToken(v.File)
		if err != nil {
			return out, err
		}
		fingerprint := sha256.Sum256([]byte(secret))
		for _, other := range policies {
			if other.Connection == v.Connection && other.Tenant == v.Tenant && other.Project == v.Project && other.User == v.User && other.Repository == v.Repository {
				continue
			}
			if other.File == v.File {
				return out, unavailableSecret()
			}
			if peer, err := readRepositoryToken(other.File); err == nil && sha256.Sum256([]byte(peer)) == fingerprint {
				return out, unavailableSecret()
			}
		}
		var reused bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM repository_secret_versions WHERE private_fingerprint=$1)`, fingerprint[:]).Scan(&reused); err != nil {
			return out, err
		}
		if reused || !time.Now().Before(until) {
			return out, unavailableSecret()
		}
		scope, err := contentDigest([]any{v, fingerprint, instance, provider})
		if err != nil {
			return out, err
		}
		if source == "provider_api" {
			if instance != githubCloudInstance {
				return out, identityChanged()
			}
			out.Provider = provider
			out.Probe = probe
		}
		out.Scope, out.Connection, out.Policy = scope, v.Connection, v.Import
		out.Request = remoteReadRequest{Remote: v.Remote, Username: v.Username, Token: secret, Ref: ref, Expires: until}
		return out, nil
	}
	return out, unavailableSecret()
}

func (s *Service) liveFetchGrant(ctx context.Context, a Actor, target remoteFetchTarget) (remoteReadGrant, error) {
	var grant remoteReadGrant
	revalidate := func(tx pgx.Tx) error {
		current, err := currentActor(ctx, tx, a)
		if err != nil {
			return err
		}
		grant, err = s.fetchGrant(ctx, tx, current, target.Project, target.Item.RepositoryID, target.Ref)
		if err != nil {
			return err
		}
		if grant.Scope != target.Scope {
			return unavailableSecret()
		}
		return nil
	}
	err := s.transaction(ctx, revalidate)
	if err != nil {
		return remoteReadGrant{}, err
	}
	if grant.Provider != "" {
		name, ok := githubRepositoryPath(grant.Request.Remote)
		if !ok {
			return remoteReadGrant{}, identityChanged()
		}
		v, err := s.repositoryProbe.lookupGitHubWithCredential(ctx, name, grant.Probe)
		if err != nil || v.ProviderInstanceID != githubCloudInstance || v.ProviderID != grant.Provider {
			return remoteReadGrant{}, identityChanged()
		}
		if err := s.transaction(ctx, revalidate); err != nil {
			return remoteReadGrant{}, err
		}
	}
	return grant, nil
}
