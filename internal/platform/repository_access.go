package platform

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"runisle/internal/repobroker"
)

type RepositoryAccess struct {
	AccessID string `json:"access_id"`
	Name     string `json:"name"`
	Project  string `json:"project_id"`
	repobroker.Target
	AuthType  string    `json:"auth_type"`
	Enabled   bool      `json:"enabled"`
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
type RepositoryDirectory struct {
	Available bool               `json:"available"`
	Items     []RepositoryAccess `json:"items"`
}
type RepositoryCreate struct {
	Name    string `json:"name"`
	Project string `json:"project_id"`
	repobroker.Target
	RepositoryChange
}
type RepositoryChange struct {
	Enabled  *bool  `json:"enabled,omitempty"`
	AuthType string `json:"auth_type,omitempty"`
	Secret   string `json:"secret,omitempty"`
}

const accessColumns = "id,name,project_id,host,port,username,repository_path,host_key_sha256,auth_type,enabled,version,created_at,updated_at"

func scanAccess(row pgx.Row) (RepositoryAccess, error) {
	var g RepositoryAccess
	err := row.Scan(&g.AccessID, &g.Name, &g.Project, &g.Host, &g.Port, &g.Username, &g.Path, &g.Fingerprint, &g.AuthType, &g.Enabled, &g.Version, &g.CreatedAt, &g.UpdatedAt)
	return g, visibleError(err)
}
func (g RepositoryAccess) identity(a Actor, revision int) repobroker.Identity {
	return repobroker.Identity{Tenant: a.TenantID, User: a.UserID, Project: g.Project, Access: g.AccessID, Target: g.Target, Kind: g.AuthType, Revision: revision}
}
func (s *Service) RepositoryDirectory(ctx context.Context, a Actor) (RepositoryDirectory, error) {
	list := RepositoryDirectory{Available: repobroker.Available(ctx), Items: []RepositoryAccess{}}
	rows, err := s.pool.Query(ctx, "SELECT "+accessColumns+" FROM personal_repository_access WHERE tenant_id=$1 AND user_id=$2 ORDER BY created_at,id", a.TenantID, a.UserID)
	if err != nil {
		return list, err
	}
	defer rows.Close()
	for rows.Next() {
		g, e := scanAccess(rows)
		if e != nil {
			return list, e
		}
		list.Items = append(list.Items, g)
	}
	return list, rows.Err()
}
func brokerProblem(err error) error {
	if errors.Is(err, repobroker.ErrInput) {
		return Invalid("Invalid repository access material.")
	}
	return &Error{Code: "REPOSITORY_UNAVAILABLE", Status: 503, Message: "Repository service unavailable.", Retryable: true}
}
func projectGrantWrite(ctx context.Context, tx pgx.Tx, a Actor, id string) error {
	if err := authorizeProjectWrite(ctx, tx, a, id); err != nil {
		return err
	}
	var active bool
	if err := tx.QueryRow(ctx, "SELECT state='active' FROM projects WHERE tenant_id=$1 AND id=$2", a.TenantID, id).Scan(&active); err != nil {
		return err
	}
	if !active {
		return Forbidden()
	}
	return nil
}
func (s *Service) ChangeRepository(ctx context.Context, c Command, id string, version int, input RepositoryCreate, remove bool) (RepositoryAccess, error) {
	var none RepositoryAccess
	if !c.Console {
		return none, Forbidden()
	}
	action := "repository.access.update"
	create := id == ""
	if create {
		action = "repository.access.create"
		input.Host = strings.ToLower(input.Host)
		if !input.Target.Valid() || !ValidID(input.Project) || input.Name == "" || strings.TrimSpace(input.Name) != input.Name || strings.ContainsFunc(input.Name, unicode.IsControl) || utf8.RuneCountInString(input.Name) > 64 || remove || input.Enabled == nil || version != 0 {
			return none, Invalid("Invalid repository access target.")
		}
	} else if version < 1 || !ValidID(id) {
		return none, Invalid("Invalid repository access ID or version.")
	}
	if remove {
		action = "repository.access.revoke"
	}
	secret := []byte(input.Secret)
	defer clear(secret)
	input.Secret = ""
	rotate := !remove && (create || input.Enabled == nil)
	var proof []byte
	if rotate {
		if !repobroker.ValidInput(input.AuthType, string(secret)) {
			return none, Invalid("Invalid repository credential.")
		}
		var e error
		proof, e = repobroker.Proof(ctx, c.Actor.TenantID+"/"+c.Actor.UserID+"/"+c.Key, secret)
		if e != nil {
			return none, brokerProblem(e)
		}
	} else if len(secret) > 0 || input.AuthType != "" {
		return none, Invalid("Use one action at a time.")
	}
	// A scoped, keyed proof allows safe replay without a password verifier in SQL.
	needsWrite := rotate || !remove && *input.Enabled
	return mutate(ctx, s, c, action, []any{id, version, input, proof}, func(tx pgx.Tx, a Actor) error {
		if !needsWrite {
			return nil
		}
		project := input.Project
		if !create {
			if err := tx.QueryRow(ctx, "SELECT project_id FROM personal_repository_access WHERE tenant_id=$1 AND user_id=$2 AND id=$3", a.TenantID, a.UserID, id).Scan(&project); err != nil {
				return visibleError(err)
			}
		}
		return projectGrantWrite(ctx, tx, a, project)
	}, func(tx pgx.Tx, a Actor) (RepositoryAccess, error) {
		var g RepositoryAccess
		var err error
		if create {
			var count int
			if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "repository:"+a.TenantID+":"+a.UserID); err != nil {
				return none, err
			}
			if err = tx.QueryRow(ctx, "SELECT count(*) FROM personal_repository_access WHERE tenant_id=$1 AND user_id=$2", a.TenantID, a.UserID).Scan(&count); err != nil {
				return none, err
			}
			if count >= 16 {
				return none, conflicts("RESOURCE_LIMIT", "At most 16 repository grants may be retained.")
			}
			g = RepositoryAccess{AccessID: NewID("repoaccess"), Project: input.Project, Name: input.Name, Target: input.Target}
		} else {
			g, err = scanAccess(tx.QueryRow(ctx, "SELECT "+accessColumns+" FROM personal_repository_access WHERE tenant_id=$1 AND user_id=$2 AND id=$3 FOR UPDATE", a.TenantID, a.UserID, id))
			if err != nil {
				return none, err
			}
			if g.Version != version {
				return none, StaleVersion()
			}
		}
		g.Version++
		if input.Enabled != nil {
			g.Enabled = *input.Enabled
		}
		var blob []byte
		if rotate {
			g.AuthType = input.AuthType
			blob, err = repobroker.Seal(ctx, g.identity(a, g.Version), secret)
			if err != nil {
				return none, brokerProblem(err)
			}
		} else if needsWrite && !repobroker.Available(ctx) {
			return none, brokerProblem(repobroker.ErrUnavailable)
		}
		switch {
		case create:
			err = tx.QueryRow(ctx, `INSERT INTO personal_repository_access(tenant_id,user_id,id,project_id,name,host,port,username,repository_path,host_key_sha256,auth_type,enabled,version,credential_version,ciphertext)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,1,1,$13) RETURNING created_at,updated_at`, a.TenantID, a.UserID, g.AccessID, g.Project, g.Name, g.Host, g.Port, g.Username, g.Path, g.Fingerprint, g.AuthType, g.Enabled, blob).Scan(&g.CreatedAt, &g.UpdatedAt)
		case remove:
			g.Enabled = false
			err = tx.QueryRow(ctx, `DELETE FROM personal_repository_access WHERE tenant_id=$1 AND user_id=$2 AND id=$3 RETURNING clock_timestamp()`, a.TenantID, a.UserID, id).Scan(&g.UpdatedAt)
		default:
			err = tx.QueryRow(ctx, `UPDATE personal_repository_access SET auth_type=$4,enabled=$5,version=$6,
 credential_version=CASE WHEN $7::bytea IS NULL THEN credential_version ELSE $6 END,ciphertext=coalesce($7,ciphertext),updated_at=clock_timestamp()
 WHERE tenant_id=$1 AND user_id=$2 AND id=$3 RETURNING updated_at`, a.TenantID, a.UserID, id, g.AuthType, g.Enabled, g.Version, blob).Scan(&g.UpdatedAt)
		}
		if err != nil {
			return none, err
		}
		return g, audit(ctx, tx, c, action, g.AccessID, "succeeded")
	})
}
