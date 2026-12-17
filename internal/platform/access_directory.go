package platform

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// APIKeySummary never carries a token or a credential digest.
type APIKeySummary struct {
	APIKey
	UserName  string    `json:"user_name"`
	Role      string    `json:"role"`
	Current   bool      `json:"current"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
}

// Read under the membership and key locks also used by mutations. A cached
// administrator role cannot survive a committed revocation.
func readAccessDirectory[T any](ctx context.Context, s *Service, actor Actor, read func(pgx.Tx) (T, error)) (T, error) {
	var result T
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		live, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if err := requireAdmin(tx, live); err != nil {
			return err
		}
		result, err = read(tx)
		return err
	})
	return result, err
}

const directoryUsers = `SELECT m.user_id,u.name,m.role,m.version,m.revoked_at,m.artifact_quota_bytes,
    COALESCE(w.username,''),COALESCE(w.must_change,false),COALESCE(w.version,0),COALESCE(w.suspended,false)
    FROM tenant_memberships m JOIN users u ON u.id=m.user_id LEFT JOIN web_credentials w ON (w.tenant_id,w.user_id)=(m.tenant_id,m.user_id) WHERE m.tenant_id=$1`

func scanDirectoryUser(row pgx.Row) (User, error) {
	var user User
	err := row.Scan(&user.ID, &user.Name, &user.Role, &user.Version, &user.RevokedAt, &user.ArtifactQuotaBytes, &user.Username, &user.MustChangePassword, &user.PasswordVersion, &user.PasswordSuspended)
	return user, visibleError(err)
}

func (s *Service) GetUser(ctx context.Context, actor Actor, id string) (User, error) {
	if !ValidID(id) {
		return User{}, Invalid("Invalid member ID.")
	}
	return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) (User, error) {
		return scanDirectoryUser(tx.QueryRow(ctx, directoryUsers+` AND m.user_id=$2`, actor.TenantID, id))
	})
}

func (s *Service) ListUsers(ctx context.Context, actor Actor, cursor string, limit int) (environmentPage[User], error) {
	if limit < 1 || limit > 200 || cursor != "" && !ValidID(cursor) {
		return environmentPage[User]{}, Invalid("Invalid member pagination.")
	}
	return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) (environmentPage[User], error) {
		rows, err := tx.Query(ctx, directoryUsers+` AND ($2='' OR (u.created_at,u.id)<(
			SELECT a.created_at,a.id FROM users a JOIN tenant_memberships m2 ON m2.user_id=a.id
				WHERE m2.tenant_id=$1 AND a.id=$2))
			ORDER BY u.created_at DESC,u.id DESC LIMIT $3`, actor.TenantID, cursor, limit+1)
		if err != nil {
			return environmentPage[User]{}, err
		}
		items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (User, error) { return scanDirectoryUser(row) })
		if err != nil {
			return environmentPage[User]{}, err
		}
		return environmentPageOf(items, limit, func(user User) string { return user.ID }), nil
	})
}

func (s *Service) ListAPIKeys(ctx context.Context, actor Actor, user, cursor string, limit int) (environmentPage[APIKeySummary], error) {
	if limit < 1 || limit > 200 || cursor != "" && !ValidID(cursor) || user != "" && !ValidID(user) {
		return environmentPage[APIKeySummary]{}, Invalid("Invalid API key filters.")
	}
	return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) (environmentPage[APIKeySummary], error) {
		rows, err := tx.Query(ctx, `SELECT k.id,k.user_id,k.name,k.prefix,k.expires_at,k.revoked_at,
			u.name,m.role,k.id=$5,CASE WHEN k.revoked_at IS NOT NULL OR m.revoked_at IS NOT NULL THEN 'revoked'
				WHEN k.expires_at<=statement_timestamp() THEN 'expired' ELSE 'active' END,k.created_at
			FROM api_keys k JOIN tenant_memberships m ON (m.tenant_id,m.user_id)=(k.tenant_id,k.user_id)
			JOIN users u ON u.id=k.user_id
			WHERE k.tenant_id=$1 AND k.credential_kind='api_key' AND ($2='' OR k.user_id=$2) AND ($3='' OR (k.created_at,k.id)<(
				SELECT created_at,id FROM api_keys WHERE tenant_id=$1 AND credential_kind='api_key' AND ($2='' OR user_id=$2) AND id=$3))
			ORDER BY k.created_at DESC,k.id DESC LIMIT $4`, actor.TenantID, user, cursor, limit+1, actor.KeyID)
		if err != nil {
			return environmentPage[APIKeySummary]{}, err
		}
		items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (APIKeySummary, error) {
			var item APIKeySummary
			err := row.Scan(&item.ID, &item.UserID, &item.Name, &item.Prefix, &item.ExpiresAt, &item.RevokedAt,
				&item.UserName, &item.Role, &item.Current, &item.State, &item.CreatedAt)
			return item, err
		})
		if err != nil {
			return environmentPage[APIKeySummary]{}, err
		}
		return environmentPageOf(items, limit, func(k APIKeySummary) string { return k.ID }), nil
	})
}
