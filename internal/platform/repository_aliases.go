package platform

import (
	"context"
	"crypto/sha256"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Operator attestations are scoped to an existing repository. They identify
// read sources only and grant neither network credentials nor a push target.
type RepositoryAliasInput struct {
	Previous string    `json:"previous_alias_id,omitempty"`
	Instance string    `json:"provider_instance_id"`
	Provider string    `json:"provider_repo_id"`
	HTTPS    string    `json:"repository_url"`
	SSH      []string  `json:"ssh_aliases"`
	Expires  time.Time `json:"expires_at"`
}

type RepositoryAlias struct {
	ID         string     `json:"alias_id"`
	Project    string     `json:"project_id"`
	Repository string     `json:"repository_id"`
	Source     string     `json:"source"`
	Instance   string     `json:"provider_instance_id"`
	Provider   string     `json:"provider_repo_id"`
	URL        string     `json:"repository_url"`
	Addresses  []string   `json:"addresses"`
	IdentityID *string    `json:"identity_id"`
	Recorded   time.Time  `json:"recorded_at"`
	Expires    *time.Time `json:"expires_at"`
	Replaced   *time.Time `json:"superseded_at"`
	Revoked    *time.Time `json:"revoked_at"`
	Conflict   *time.Time `json:"conflict_at"`
	State      string     `json:"state"`
}

var providerKey = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,126}$`)
var aliasHost = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)

func aliasSSHAddress(raw string) bool {
	if len(raw) > 2048 || strings.ContainsAny(raw, "\\%?#") {
		return false
	}
	var host, location string
	if value, ok := strings.CutPrefix(raw, "git@"); ok {
		var split bool
		host, location, split = strings.Cut(value, ":")
		if !split {
			return false
		}
		location = "/" + location
	} else {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "ssh" || u.User == nil || u.User.String() != "git" || !validRepositoryHost(u) ||
			u.Host != u.Hostname() && (u.Port() == "" || u.Host != net.JoinHostPort(u.Hostname(), u.Port())) || u.String() != raw {
			return false
		}
		host, location = u.Hostname(), u.Path
	}
	return aliasHost.MatchString(host) && !strings.HasSuffix(host, ".") && !strings.Contains(host, "..") &&
		!strings.EqualFold(host, githubCloudInstance) && !strings.EqualFold(host, "ssh.github.com") &&
		path.Clean(location) == location && repositoryPath.MatchString(location)
}

func (s *Service) validateAlias(v RepositoryAliasInput) ([]string, error) {
	u, err := parseRepositoryHTTPS(v.HTTPS)
	if err != nil || u.String() != v.HTTPS || u.Host != strings.ToLower(u.Host) || !aliasHost.MatchString(u.Hostname()) ||
		strings.HasSuffix(u.Host, ":") || strings.Contains(u.Host, "..") || u.Hostname() == githubCloudInstance ||
		u.Hostname() == "api.github.com" || u.Hostname() == "ssh.github.com" || !providerKey.MatchString(v.Instance) ||
		v.Instance == githubCloudInstance || !repositoryName.MatchString(v.Provider) || !repositoryPath.MatchString(u.Path) ||
		len(v.HTTPS) > 2048 || strings.HasSuffix(u.Path, "/") || len(v.SSH) > 16 || v.Expires.IsZero() {
		return nil, Invalid("Choose an exact self-hosted HTTPS repository, instance, stable ID and expiry.")
	}
	if s.repositoryProbe == nil || !s.repositoryProbe.origins[repositoryOrigin(u)] {
		return nil, Forbidden()
	}
	addresses := []string{v.HTTPS}
	for _, alias := range v.SSH {
		if !aliasSSHAddress(alias) || slices.Contains(addresses, alias) {
			return nil, Invalid("An SSH alias must be a distinct, exact Git address.")
		}
		addresses = append(addresses, alias)
	}
	return addresses, nil
}

func identityChanged() *Error {
	return conflicts("REPOSITORY_IDENTITY_CHANGED", "The address or stable repository ID changed. Review the old binding and register a separate repository if needed.")
}

const aliasFields = `SELECT a.id,a.project_id,a.repository_id,a.source,a.instance,a.provider_id,a.canonical_url,a.addresses,
  i.id,a.recorded_at,a.expires_at,a.superseded_at,i.revoked_at,a.conflict_at,
  CASE WHEN a.conflict_at IS NOT NULL THEN 'conflict' WHEN a.superseded_at IS NOT NULL THEN 'superseded'
  WHEN i.revoked_at IS NOT NULL THEN 'revoked' WHEN a.expires_at<=clock_timestamp() OR i.expires_at<=clock_timestamp() THEN 'expired'
  WHEN a.source='provider_api' AND i.id IS NULL THEN 'unbound'
  WHEN a.source='provider_api' THEN 'registered' ELSE 'active' END
  FROM repository_aliases a LEFT JOIN project_identities i ON (i.tenant_id,i.project_id)=(a.tenant_id,a.project_id)
    AND (i.id=a.identity_id OR a.source='provider_api' AND i.kind='git_repository' AND i.issuer_namespace=a.instance
      AND i.issuer_instance='repository_registry' AND i.evidence_ref=a.repository_id)
  WHERE a.tenant_id=$1 AND a.project_id=$2`

func scanAlias(row pgx.Row) (RepositoryAlias, error) {
	var v RepositoryAlias
	err := row.Scan(&v.ID, &v.Project, &v.Repository, &v.Source, &v.Instance, &v.Provider, &v.URL, &v.Addresses, &v.IdentityID,
		&v.Recorded, &v.Expires, &v.Replaced, &v.Revoked, &v.Conflict, &v.State)
	return v, visibleError(err)
}

func (s *Service) ListRepositoryAliases(ctx context.Context, actor Actor, project, cursor string, limit int) (environmentPage[RepositoryAlias], error) {
	return s.ListRepositoryAliasHistory(ctx, actor, project, "", cursor, limit)
}

func (s *Service) ListRepositoryAliasHistory(ctx context.Context, actor Actor, project, repository, cursor string, limit int) (environmentPage[RepositoryAlias], error) {
	var page environmentPage[RepositoryAlias]
	if repository != "" && !ValidID(repository) || !ValidID(project) || cursor != "" && !ValidID(cursor) || limit < 1 || limit > 100 {
		return page, Invalid("Invalid repository history page.")
	}
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		live, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if err = lockProjectRead(ctx, tx, live, project); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, aliasFields+` AND ($3::text='' OR (a.recorded_at,a.id)<(SELECT recorded_at,id FROM repository_aliases
		 WHERE tenant_id=$1 AND project_id=$2 AND id=$3)) AND ($5::text='' OR a.repository_id=$5) ORDER BY a.recorded_at DESC,a.id DESC LIMIT $4`, live.TenantID, project, cursor, limit+1, repository)
		if err != nil {
			return err
		}
		items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RepositoryAlias, error) { return scanAlias(row) })
		if err != nil {
			return err
		}
		for n, item := range items {
			if item.Source == "admin_mapping" && item.State == "active" && !s.aliasEnabled(item.URL) {
				items[n].State = "disabled"
			}
		}
		page = environmentPageOf(items, limit, func(v RepositoryAlias) string { return v.ID })
		return nil
	})
	return page, err
}

func (s *Service) aliasEnabled(raw string) bool {
	u, err := parseRepositoryHTTPS(raw)
	return err == nil && s.repositoryProbe != nil && s.repositoryProbe.origins[repositoryOrigin(u)]
}

func (s *Service) RegisterRepositoryAlias(ctx context.Context, cmd Command, project, repository string, version int, v RepositoryAliasInput) (RepositoryAlias, error) {
	if !ValidID(project) || !ValidID(repository) || version < 1 || v.Previous != "" && !ValidID(v.Previous) {
		return RepositoryAlias{}, Invalid("An existing project repository and project version are required.")
	}
	addresses, err := s.validateAlias(v)
	if err != nil {
		return RepositoryAlias{}, err
	}
	authorize := func(tx pgx.Tx, actor Actor) error {
		if err := requireAdmin(tx, actor); err != nil {
			return err
		}
		return authorizeProjectWrite(ctx, tx, actor, project)
	}
	saved, err := mutate(ctx, s, cmd, "repository.alias.register", []any{project, repository, version, v}, authorize, func(tx pgx.Tx, actor Actor) (string, error) {
		var current int
		var cloud bool
		var previous string
		err := tx.QueryRow(ctx, `SELECT p.version,r.provider_repo_id IS NOT NULL, coalesce((SELECT id FROM repository_aliases a
		  WHERE (a.tenant_id,a.project_id,a.repository_id)=(r.tenant_id,r.project_id,r.id) AND a.superseded_at IS NULL),'') FROM project_repositories r
		  JOIN projects p ON (p.tenant_id,p.id)=(r.tenant_id,r.project_id)
		  WHERE p.tenant_id=$1 AND p.id=$2 AND r.id=$3 AND p.state='active' FOR UPDATE OF r`,
			actor.TenantID, project, repository).Scan(&current, &cloud, &previous)
		if err != nil {
			return "", visibleError(err)
		}
		if current != version || v.Previous != previous {
			return "", StaleVersion()
		}
		if cloud {
			return "", identityChanged()
		}
		if !time.Now().Before(v.Expires) {
			return "", Invalid("Choose a future expiration.")
		}
		// Serialize overlapping tenant assertions. Different projects may share
		// the same verified repository; a reused path must not conflate two IDs.
		if _, err = tx.Exec(ctx, `SELECT 1 FROM tenants WHERE id=$1 FOR NO KEY UPDATE`, actor.TenantID); err != nil {
			return "", err
		}
		var conflict, duplicate bool
		err = tx.QueryRow(ctx, `SELECT
		 EXISTS(SELECT 1 FROM repository_aliases a LEFT JOIN project_identities i ON (i.tenant_id,i.project_id,i.id)=(a.tenant_id,a.project_id,a.identity_id)
		  WHERE a.tenant_id=$1 AND ((a.project_id=$2 AND a.repository_id=$3) OR
		  (a.addresses && $4 AND a.superseded_at IS NULL AND i.revoked_at IS NULL AND a.expires_at>clock_timestamp()))
		  AND (a.instance,a.provider_id)<>($5,$6)),
		 EXISTS(SELECT 1 FROM repository_aliases a JOIN project_identities i ON (i.tenant_id,i.project_id,i.id)=(a.tenant_id,a.project_id,a.identity_id)
		  WHERE a.tenant_id=$1 AND a.project_id=$2 AND a.instance=$5 AND a.provider_id=$6 AND a.repository_id<>$3
		    AND a.superseded_at IS NULL AND i.revoked_at IS NULL)`, actor.TenantID, project, repository, addresses, v.Instance, v.Provider).Scan(&conflict, &duplicate)
		if err != nil {
			return "", err
		}
		if conflict || duplicate {
			return "", identityChanged()
		}
		if _, err = tx.Exec(ctx, `UPDATE project_identities SET revoked_at=clock_timestamp(),version=version+1
		 WHERE tenant_id=$1 AND project_id=$2 AND kind='git_repository' AND issuer_instance='admin_mapping' AND revoked_at IS NULL
		 AND evidence_ref IN (SELECT id FROM repository_aliases WHERE tenant_id=$1 AND project_id=$2 AND repository_id=$3)`, actor.TenantID, project, repository); err != nil {
			return "", err
		}
		if _, err = tx.Exec(ctx, `UPDATE repository_aliases SET superseded_at=clock_timestamp()
		 WHERE tenant_id=$1 AND project_id=$2 AND repository_id=$3 AND superseded_at IS NULL`, actor.TenantID, project, repository); err != nil {
			return "", err
		}
		id, proof := NewID("alias"), NewID("identity")
		key := sha256.Sum256([]byte(v.Instance + ":" + v.Provider))
		tag, err := tx.Exec(ctx, `INSERT INTO project_identities(tenant_id,project_id,id,kind,issuer_namespace,issuer_instance,identity_key_hash,evidence_ref,expires_at)
		  SELECT $1,$2,$3,'git_repository',$4,'admin_mapping',$5,$6,$7 WHERE $7::timestamptz>clock_timestamp()`, actor.TenantID, project, proof, v.Instance, key[:], id, v.Expires)
		if err != nil {
			return "", err
		}
		if tag.RowsAffected() != 1 {
			return "", Invalid("The mapping expired before registration.")
		}
		target, _ := parseRepositoryHTTPS(v.HTTPS)
		_, err = tx.Exec(ctx, `INSERT INTO repository_aliases(tenant_id,project_id,repository_id,id,source,instance,provider_id,canonical_url,addresses,identity_id,expires_at,origin)
		  VALUES($1,$2,$3,$4,'admin_mapping',$5,$6,$7,$8,$9,$10,$11)`, actor.TenantID, project, repository, id, v.Instance, v.Provider, v.HTTPS, addresses, proof, v.Expires, repositoryOrigin(target))
		if err != nil {
			return "", err
		}
		if _, err = tx.Exec(ctx, `UPDATE projects SET version=version+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`, actor.TenantID, project); err != nil {
			return "", err
		}
		return id, record(ctx, tx, cmd, &project, nil, "repository.alias.register", id, "verified")
	})
	if err != nil {
		return RepositoryAlias{}, err
	}
	var value RepositoryAlias
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		live, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		if err = authorize(tx, live); err != nil {
			return err
		}
		value, err = scanAlias(tx.QueryRow(ctx, aliasFields+` AND a.id=$3`, live.TenantID, project, saved))
		return err
	})
	return value, err
}
