package platform

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Service) ListRepositorySecretSources(ctx context.Context, actor Actor) ([]RepositorySecretOption, error) {
	return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) ([]RepositorySecretOption, error) {
		ids := []string{}
		for _, source := range s.repositorySecrets {
			if source.Tenant == actor.TenantID {
				ids = append(ids, source.ID)
			}
		}
		rows, err := tx.Query(ctx, `SELECT source_id FROM repository_secret_versions WHERE tenant_id=$1 AND source_id=ANY($2)`, actor.TenantID, ids)
		if err != nil {
			return nil, err
		}
		used := make(map[string]bool)
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			used[id] = true
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		candidates := []RepositorySecretOption{}
		for _, source := range s.repositorySecrets {
			if source.Tenant == actor.TenantID && !used[source.ID] && time.Now().Before(source.Expires) {
				if _, _, err := repositoryPrincipal(ctx, tx, actor.TenantID, source.option(), source.Provision); err != nil {
					if sessionNotFound(err) {
						continue
					}
					return nil, err
				}
				candidates = append(candidates, source.option())
			}
		}
		slices.SortFunc(candidates, func(a, b RepositorySecretOption) int { return strings.Compare(a.ID, b.ID) })
		return candidates, nil
	})
}

func (s *Service) secretView(ctx context.Context, tx pgx.Tx, tenant string, v repositorySecretVersion) RepositorySecret {
	if v.Closed == nil {
		if !time.Now().Before(v.Expires) {
			v.State = "expired"
		} else if _, err := s.activeSecret(ctx, tx, tenant, v); err != nil {
			v.State = "unavailable"
		}
	}
	return v.RepositorySecret
}

func (s *Service) ListRepositorySecrets(ctx context.Context, actor Actor, ref, cursor string, limit int) (environmentPage[RepositorySecret], error) {
	var empty environmentPage[RepositorySecret]
	if ref != "" && !ValidID(ref) || cursor != "" && !ValidID(cursor) || limit < 1 || limit > 100 {
		return empty, Invalid("Invalid credential page.")
	}
	return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) (environmentPage[RepositorySecret], error) {
		rows, err := tx.Query(ctx, secretVersionFields+` AND (($2::text='' AND
			(v.closed_at IS NULL OR v.ended_by='revoked')) OR v.ref_id=$2)
			AND ($3::text='' OR (v.activated_at,v.connection_id)<(SELECT activated_at,connection_id
				FROM repository_secret_versions WHERE tenant_id=$1 AND connection_id=$3 AND ($2='' OR ref_id=$2)))
			ORDER BY v.activated_at DESC,v.connection_id DESC LIMIT $4`, actor.TenantID, ref, cursor, limit+1)
		if err != nil {
			return empty, err
		}
		versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (repositorySecretVersion, error) { return scanRepositorySecret(row) })
		if err != nil {
			return empty, err
		}
		items := make([]RepositorySecret, 0, len(versions))
		for _, version := range versions {
			items = append(items, s.secretView(ctx, tx, actor.TenantID, version))
		}
		return environmentPageOf(items, limit, func(v RepositorySecret) string { return v.ID }), nil
	})
}

func (s *Service) GetRepositorySecret(ctx context.Context, actor Actor, id string) (RepositorySecret, error) {
	return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) (RepositorySecret, error) {
		value, err := scanRepositorySecret(tx.QueryRow(ctx, secretVersionFields+` AND v.ref_id=$2 ORDER BY v.version DESC LIMIT 1`, actor.TenantID, id))
		if err != nil {
			return RepositorySecret{}, err
		}
		return s.secretView(ctx, tx, actor.TenantID, value), nil
	})
}

func (s *Service) CreateRepositorySecret(ctx context.Context, cmd Command, source string) (RepositorySecret, error) {
	return s.changeRepositorySecret(ctx, cmd, "", 0, source, false)
}

func (s *Service) RotateRepositorySecret(ctx context.Context, cmd Command, ref string, version int, source string) (RepositorySecret, error) {
	if version < 1 || !ValidID(ref) {
		return RepositorySecret{}, Invalid("An active credential version is required.")
	}
	return s.changeRepositorySecret(ctx, cmd, ref, version, source, false)
}

func (s *Service) RevokeRepositorySecret(ctx context.Context, cmd Command, ref string, version int) (RepositorySecret, error) {
	if version < 1 || !ValidID(ref) {
		return RepositorySecret{}, Invalid("An active credential version is required.")
	}
	return s.changeRepositorySecret(ctx, cmd, ref, version, "", true)
}

func (s *Service) changeRepositorySecret(ctx context.Context, cmd Command, ref string, version int, sourceID string, revoke bool) (RepositorySecret, error) {
	action := "secret.create"
	if revoke {
		action = "secret.revoke"
	} else if ref != "" {
		action = "secret.rotate"
	}
	if !revoke && !ValidID(sourceID) {
		return RepositorySecret{}, Invalid("Choose a registered credential source.")
	}
	// Replay stores only an opaque stable ID. Always read current state and
	// privileges again, never return an expired authorization from the cache.
	saved, err := mutate(ctx, s, cmd, action, []any{ref, version, sourceID}, requireAdmin, func(tx pgx.Tx, actor Actor) (string, error) {
		tenant := actor.TenantID
		var old repositorySecretVersion
		if ref != "" {
			var err error
			old, err = scanRepositorySecret(tx.QueryRow(ctx, secretVersionFields+secretCurrent+` AND v.ref_id=$2 FOR UPDATE OF k,v`, tenant, ref))
			if err != nil {
				return "", err
			}
			if version != old.Version {
				return "", StaleVersion()
			}
			end := "rotated"
			if revoke {
				end = "revoked"
			}
			_, err = tx.Exec(ctx, `UPDATE repository_secret_versions SET closed_at=clock_timestamp(),ended_by=$4
				WHERE tenant_id=$1 AND ref_id=$2 AND version=$3 AND closed_at IS NULL`, tenant, ref, version, end)
			if err != nil {
				return "", err
			}
		}
		if revoke {
			_, err := tx.Exec(ctx, `UPDATE secret_refs SET revoked_at=clock_timestamp(),version=version+1 WHERE tenant_id=$1 AND id=$2`, tenant, ref)
			if err != nil {
				return "", err
			}
			return ref, audit(ctx, tx, cmd, action, ref, "revoked")
		}
		source, ok := s.repositorySecrets[tenant+"/"+sourceID]
		if !ok {
			return "", NotFound()
		}
		if ref != "" && (old.Project != source.Project || old.Repository != source.Repository || old.User != source.User ||
			old.Purpose != source.Purpose || old.Remote != source.Remote || old.Name != source.Name) {
			return "", conflicts("BINDING_CONFLICT", "Rotation must preserve the original principal, repository, purpose and destination.")
		}
		if source.Provision {
			if err := reserveRemoteRepository(ctx, tx, cmd, actor, source); err != nil {
				return "", err
			}
		}
		membership, grant, err := projectSecretGrant(ctx, tx, tenant, source.option())
		if err != nil {
			return "", err
		}
		_, hash, err := source.material()
		if err != nil {
			return "", err
		}
		if ref == "" {
			ref = NewID("secret")
			_, err = tx.Exec(ctx, `INSERT INTO secret_refs(tenant_id,id,name,resolver_ref) VALUES($1,$2,$3,$4)`, tenant, ref, source.Name, source.ID)
		} else {
			_, err = tx.Exec(ctx, `UPDATE secret_refs SET resolver_ref=$3,version=version+1 WHERE tenant_id=$1 AND id=$2`, tenant, ref, source.ID)
		}
		if err != nil {
			return "", err
		}
		result, err := tx.Exec(ctx, `INSERT INTO repository_secret_versions(tenant_id,ref_id,connection_id,version,project_id,repository_id,
			user_id,membership_version,project_grant,purpose,remote_name,remote_url,source_id,private_config,private_fingerprint,expires_at)
			SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16 WHERE $16::timestamptz>clock_timestamp()
			ON CONFLICT DO NOTHING`, tenant, ref, NewID("connection"), version+1, source.Project, source.Repository, source.User, membership, grant,
			source.Purpose, source.Name, source.Remote, source.ID, privateSourceHash(source), hash, source.Expires.UTC().Truncate(time.Microsecond))
		if err != nil {
			return "", err
		}
		if result.RowsAffected() != 1 {
			return "", conflicts("CREDENTIAL_CONFLICT", "This source or credential has expired, was used before, or conflicts with an active destination.")
		}
		return ref, audit(ctx, tx, cmd, action, ref, "active")
	})
	if err != nil {
		return RepositorySecret{}, err
	}
	return s.GetRepositorySecret(ctx, cmd.Actor, saved)
}

func (s *Service) ListRepositoryConnections(ctx context.Context, actor Actor, project string) ([]RepositorySecret, error) {
	var items []RepositorySecret
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		live, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if err := lockProjectRead(ctx, tx, live, project); err != nil {
			return err
		}
		if _, err := activeSessionProject(ctx, tx, live, project); err != nil {
			return err
		}
		if live.Role == "viewer" {
			items = []RepositorySecret{}
			return nil
		}
		rows, err := tx.Query(ctx, secretVersionFields+secretCurrent+` AND v.user_id=$2 AND v.project_id=$3
			ORDER BY v.repository_id,v.remote_name,v.purpose`, live.TenantID, live.UserID, project)
		if err != nil {
			return err
		}
		versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (repositorySecretVersion, error) { return scanRepositorySecret(row) })
		if err != nil {
			return err
		}
		items = []RepositorySecret{}
		for _, v := range versions {
			if _, err := s.activeSecret(ctx, tx, live.TenantID, v); err == nil {
				items = append(items, v.RepositorySecret)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}
