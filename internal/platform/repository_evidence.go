package platform

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

func providerURL(name string) string { return "https://github.com/" + name + ".git" }

// No call to the provider is made while resolving a project. Only explicit,
// successful authenticated-user probes of registered paths can refresh a match.
func retainProviderEvidence(ctx context.Context, tx pgx.Tx, actor Actor, identity RepositoryIdentity, connection string, started time.Time) (bool, error) {
	raw := providerURL(identity.CanonicalPath)
	var registered, changed bool
	err := tx.QueryRow(ctx, `SELECT coalesce(bool_or(a.provider_id=$5 AND a.superseded_at IS NULL),false),
		coalesce(bool_or(a.provider_id<>$5),false)
		FROM repository_aliases a JOIN projects p ON (p.tenant_id,p.id)=(a.tenant_id,a.project_id)
		WHERE a.tenant_id=$1 AND p.state='active' AND a.source='provider_api' AND a.canonical_url=$4 AND `+readProjectPermission,
		actor.TenantID, actor.UserID, actor.Role, raw, identity.ProviderID).Scan(&registered, &changed)
	if err != nil {
		return false, err
	}
	if !registered && !changed {
		return false, nil
	}
	// A different provider ID on the old path retires earlier evidence for
	// every principal. This is not a grant or an automatic reassignment.
	if _, err = tx.Exec(ctx, `UPDATE repository_aliases SET conflict_at=clock_timestamp()
	  WHERE tenant_id=$1 AND source='provider_api' AND canonical_url=$4 AND provider_id<>$5 AND conflict_at IS NULL AND recorded_at<=$6
		 AND project_id IN (SELECT p.id FROM projects p WHERE p.tenant_id=$1 AND p.state='active' AND `+readProjectPermission+`)`,
		actor.TenantID, actor.UserID, actor.Role, raw, identity.ProviderID, started); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM repository_probe_evidence WHERE tenant_id=$1 AND started_at<=$4 AND user_id=$5 AND key_id=$6
	 AND ((canonical_url=$2 AND provider_id<>$3) OR (provider_id=$3 AND canonical_url<>$2))`,
		actor.TenantID, raw, identity.ProviderID, started, actor.UserID, actor.KeyID); err != nil {
		return false, err
	}
	if !registered {
		return changed, nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO repository_probe_evidence AS e(tenant_id,user_id,key_id,canonical_url,provider_id,connection_id,started_at,valid_until)
	 VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),$7,$7::timestamptz+interval '5 minutes')
	 ON CONFLICT(tenant_id,user_id,key_id,canonical_url) DO UPDATE SET provider_id=EXCLUDED.provider_id,
	   connection_id=EXCLUDED.connection_id,started_at=EXCLUDED.started_at,valid_until=EXCLUDED.valid_until
	 WHERE e.started_at<=EXCLUDED.started_at`, actor.TenantID, actor.UserID, actor.KeyID, raw, identity.ProviderID, connection, started)
	return false, err
}

func saveProviderAlias(ctx context.Context, tx pgx.Tx, actor Actor, project, repository string, id RepositoryIdentity, connection string, started time.Time) error {
	raw := providerURL(id.CanonicalPath)
	var previous string
	err := tx.QueryRow(ctx, `SELECT canonical_url FROM repository_aliases WHERE tenant_id=$1 AND project_id=$2
	 AND repository_id=$3 AND source='provider_api' AND superseded_at IS NULL AND conflict_at IS NULL`, actor.TenantID, project, repository).Scan(&previous)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if previous != raw {
		if _, err = tx.Exec(ctx, `UPDATE repository_aliases SET superseded_at=clock_timestamp()
		 WHERE tenant_id=$1 AND project_id=$2 AND repository_id=$3 AND superseded_at IS NULL`,
			actor.TenantID, project, repository); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO repository_aliases(tenant_id,project_id,repository_id,id,source,instance,provider_id,canonical_url,addresses)
		  VALUES($1,$2,$3,$4,'provider_api',$5,$6,$7,ARRAY[$7]::text[])`, actor.TenantID, project, repository,
			NewID("alias"), id.ProviderInstanceID, id.ProviderID, raw); err != nil {
			return err
		}
	}
	_, err = retainProviderEvidence(ctx, tx, actor, id, connection, started)
	return err
}

func (s *Service) observeProvider(ctx context.Context, actor Actor, identity RepositoryIdentity, connection string, started time.Time) (bool, error) {
	var changed bool
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		live, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		changed, err = retainProviderEvidence(ctx, tx, live, identity, connection, started)
		return err
	})
	return changed, err
}

func (s *Service) findAliasCandidates(ctx context.Context, query sessionQuery, actor Actor, raw string) ([]ProjectCandidate, error) {
	if raw == "" || s.repositoryProbe == nil {
		return nil, nil
	}
	if name, ok := githubRepositoryPath(raw); ok {
		if !allowsGitHubCloud(s.repositoryProbe) {
			return nil, nil
		}
		raw = providerURL(name)
		var connection *string
		var provider string
		err := query.QueryRow(ctx, `SELECT provider_id,connection_id FROM repository_probe_evidence
		 WHERE tenant_id=$1 AND user_id=$2 AND key_id=$3 AND canonical_url=$4 AND valid_until>clock_timestamp()`,
			actor.TenantID, actor.UserID, actor.KeyID, raw).Scan(&provider, &connection)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if connection != nil {
			tx, ok := query.(pgx.Tx)
			if !ok {
				return nil, nil
			}
			entry, err := scanRepositorySecret(tx.QueryRow(ctx, secretVersionFields+secretCurrent+` AND v.connection_id=$2 AND v.user_id=$3
			 AND v.purpose='repository_probe' AND v.remote_url=$4 FOR SHARE OF k,v`,
				actor.TenantID, *connection, actor.UserID, raw))
			if err != nil {
				return nil, nil
			}
			if _, err = s.activeSecret(ctx, tx, actor.TenantID, entry); err != nil {
				return nil, nil
			}
		}
		return queryProjectCandidates(ctx, query, actor, `EXISTS (
			SELECT 1 FROM repository_aliases a JOIN project_identities i ON (i.tenant_id,i.project_id)=(a.tenant_id,a.project_id)
			WHERE a.tenant_id=p.tenant_id AND a.project_id=p.id AND a.source='provider_api'
			  AND a.conflict_at IS NULL AND a.superseded_at IS NULL AND a.canonical_url=$4 AND a.provider_id=$5
			  AND i.evidence_ref=a.repository_id AND i.issuer_instance='repository_registry'
			  AND i.issuer_namespace=a.instance AND i.kind='git_repository'
			  AND i.revoked_at IS NULL AND (i.expires_at IS NULL OR i.expires_at>clock_timestamp()))`,
			"strong", "provider_api", raw, provider)
	}
	// No string rewriting is permitted for self-hosted paths, ports or SSH aliases.
	rows, err := query.Query(ctx, `SELECT p.id,p.name,a.canonical_url FROM repository_aliases a
	  JOIN projects p ON (a.tenant_id,a.project_id)=(p.tenant_id,p.id)
	  JOIN project_identities i ON (i.tenant_id,i.project_id,i.id)=(a.tenant_id,a.project_id,a.identity_id)
	  WHERE a.tenant_id=$1 AND p.state='active' AND `+readProjectPermission+` AND a.source='admin_mapping'
	  AND a.superseded_at IS NULL AND a.conflict_at IS NULL AND i.revoked_at IS NULL AND a.expires_at>clock_timestamp() AND i.expires_at>clock_timestamp()
	  AND a.addresses @> ARRAY[$4]::text[] ORDER BY p.id LIMIT 100`, actor.TenantID, actor.UserID, actor.Role, raw)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var candidates []ProjectCandidate
	for rows.Next() {
		var item ProjectCandidate
		var target string
		if err = rows.Scan(&item.ID, &item.Name, &target); err != nil {
			return nil, err
		}
		if s.aliasEnabled(target) {
			item.Evidence = []string{"admin_mapping"}
			item.Strength = "strong"
			candidates = append(candidates, item)
		}
	}
	return candidates, rows.Err()
}

func (h ResolveHints) fetchRemote() (string, bool) {
	if h.RepositoryURL != "" {
		return h.RepositoryURL, false
	}
	var choices []string
	for _, remote := range h.Remotes {
		for _, raw := range remote.FetchURLs {
			if raw != "" && !slices.Contains(choices, raw) {
				choices = append(choices, raw)
			}
			if len(choices) > 1 {
				return "", true
			}
		}
	}
	if len(choices) == 1 {
		return choices[0], false
	}
	return "", false
}

type aliasTarget struct {
	canonical, target string
	repo              *string
}

func (s *Service) lookupAdminAlias(ctx context.Context, actor Actor, raw, id string) (*aliasTarget, error) {
	if s.repositoryProbe == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT a.instance,a.provider_id,a.repository_id,a.canonical_url FROM repository_aliases a
	  JOIN projects p ON (a.tenant_id,a.project_id)=(p.tenant_id,p.id)
	  JOIN project_identities i ON (i.tenant_id,i.project_id,i.id)=(a.tenant_id,a.project_id,a.identity_id)
	  WHERE a.tenant_id=$1 AND p.state='active' AND `+readProjectPermission+` AND a.source='admin_mapping'
	  AND a.superseded_at IS NULL AND a.conflict_at IS NULL AND i.revoked_at IS NULL AND i.expires_at>clock_timestamp()
	  AND a.addresses @> ARRAY[$4]::text[] AND ($5='' OR a.repository_id=$5) ORDER BY p.id LIMIT 101`,
		actor.TenantID, actor.UserID, actor.Role, raw, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out *aliasTarget
	for rows.Next() {
		var instance, provider, repo, target string
		if err = rows.Scan(&instance, &provider, &repo, &target); err != nil {
			return nil, err
		}
		if !s.aliasEnabled(target) {
			continue
		}
		if out == nil {
			out = &aliasTarget{instance + ":" + provider, target, &repo}
			continue
		}
		if out.canonical != instance+":"+provider {
			return nil, identityChanged()
		}
		out.repo = nil
		if out.target != target {
			out.target = ""
		}
	}
	return out, rows.Err()
}

func expireProviderEvidence(ctx context.Context, tx pgx.Tx, actor Actor, raw, connection string, started time.Time) error {
	// Keep a negative observation even when an older successful request has
	// not returned yet. Persist only already registered, visible locations.
	_, err := tx.Exec(ctx, `INSERT INTO repository_probe_evidence AS e(tenant_id,user_id,key_id,canonical_url,provider_id,connection_id,started_at,valid_until)
	  SELECT $1,$2,$4,$5,a.provider_id,NULLIF($6,''),$7,$7
	  FROM repository_aliases a JOIN projects p ON (p.tenant_id,p.id)=(a.tenant_id,a.project_id)
	  WHERE a.tenant_id=$1 AND a.canonical_url=$5 AND a.source='provider_api' AND p.state='active' AND `+readProjectPermission+`
	  ORDER BY a.recorded_at DESC LIMIT 1
	  ON CONFLICT(tenant_id,user_id,key_id,canonical_url) DO UPDATE SET valid_until=EXCLUDED.valid_until,
	    started_at=EXCLUDED.started_at,connection_id=EXCLUDED.connection_id
	  WHERE e.started_at<=EXCLUDED.started_at`, actor.TenantID, actor.UserID, actor.Role, actor.KeyID, raw, connection, started)
	return err
}

func (s *Service) expireObservedURL(ctx context.Context, actor Actor, raw, connection string, started time.Time) error {
	return s.transaction(ctx, func(tx pgx.Tx) error { return expireProviderEvidence(ctx, tx, actor, raw, connection, started) })
}
