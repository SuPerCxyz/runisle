package platform

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type Actor struct {
	TenantID string `json:"tenant_id"`
	UserID   string `json:"user_id"`
	Role     string `json:"role"`
	KeyID    string `json:"-"`
}

type APIKey struct {
	ID        string     `json:"api_key_id"`
	UserID    string     `json:"user_id"`
	Name      string     `json:"name"`
	Prefix    string     `json:"prefix"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}

type Tenant struct {
	ID               string `json:"tenant_id"`
	Name             string `json:"name"`
	ProjectLimit     int    `json:"project_limit"`
	ObjectQuotaBytes int64  `json:"object_quota_bytes"`
	Version          int    `json:"version"`
}

type User struct {
	Username           string     `json:"username,omitempty"`
	PasswordVersion    int        `json:"password_version,omitempty"`
	MustChangePassword bool       `json:"must_change_password,omitempty"`
	PasswordSuspended  bool       `json:"password_suspended,omitempty"`
	ID                 string     `json:"user_id"`
	Name               string     `json:"name"`
	Role               string     `json:"role"`
	Version            int        `json:"version"`
	RevokedAt          *time.Time `json:"revoked_at"`
	ArtifactQuotaBytes int64      `json:"artifact_quota_bytes"`
}

type MembershipUpdate struct {
	Role               string
	Revoked            *bool
	ArtifactQuotaBytes *int64
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func ValidID(value string) bool { return idPattern.MatchString(value) }

func validName(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && utf8.RuneCountInString(value) <= limit && !strings.ContainsRune(value, 0)
}

func validRole(role string) bool { return role == "admin" || role == "member" || role == "viewer" }

func newKey() string { return "runisle_" + rand.Text() + rand.Text() }

const authenticateSQL = `SELECT m.tenant_id,m.user_id,m.role,k.id
	FROM api_keys k JOIN tenant_memberships m ON m.tenant_id=k.tenant_id AND m.user_id=k.user_id
	WHERE m.revoked_at IS NULL AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp()`

func scanActor(row pgx.Row) (Actor, error) {
	var actor Actor
	err := row.Scan(&actor.TenantID, &actor.UserID, &actor.Role, &actor.KeyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Actor{}, Unauthorized()
	}
	return actor, err
}

func (s *Service) Authenticate(ctx context.Context, token string) (Actor, error) {
	if !strings.HasPrefix(token, "runisle_") || len(token) < 32 || len(token) > 128 {
		return Actor{}, Unauthorized()
	}
	hash := sha256.Sum256([]byte(token))
	return scanActor(s.pool.QueryRow(ctx, authenticateSQL+` AND k.credential_kind='api_key' AND k.key_hash=$1`, hash[:]))
}

// RevalidateActor refreshes a previously authenticated principal without
// retaining bearer credentials in a long-lived resource subscription.
func (s *Service) RevalidateActor(ctx context.Context, actor Actor) (Actor, error) {
	return scanActor(s.pool.QueryRow(ctx, authenticateSQL+` AND k.tenant_id=$1 AND k.id=$2 AND k.user_id=$3`,
		actor.TenantID, actor.KeyID, actor.UserID))
}

func currentActor(ctx context.Context, tx pgx.Tx, actor Actor) (Actor, error) {
	var memberID string
	err := tx.QueryRow(ctx, `SELECT user_id FROM tenant_memberships WHERE tenant_id=$1 AND user_id=$2
		AND revoked_at IS NULL FOR SHARE`, actor.TenantID, actor.UserID).Scan(&memberID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Actor{}, Unauthorized()
	}
	if err != nil {
		return Actor{}, err
	}
	return scanActor(tx.QueryRow(ctx, authenticateSQL+` AND k.tenant_id=$1 AND k.id=$2 AND k.user_id=$3 FOR SHARE OF k`, actor.TenantID, actor.KeyID, actor.UserID))
}

func insertKey(ctx context.Context, tx pgx.Tx, tenantID, userID, name, token string, expiresAt time.Time) (APIKey, error) {
	metadata := APIKey{ID: NewID("key"), UserID: userID, Name: name, Prefix: token[:16], ExpiresAt: expiresAt.UTC()}
	hash := sha256.Sum256([]byte(token))
	_, err := tx.Exec(ctx, `INSERT INTO api_keys(tenant_id,id,user_id,key_hash,name,prefix,expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, tenantID, metadata.ID, userID, hash[:], name, metadata.Prefix, metadata.ExpiresAt)
	return metadata, err
}

// Bootstrap 从数据库管理边界登记新租户和首个管理员。凭证只在本次调用返回。
func (s *Service) Bootstrap(ctx context.Context, tenantID, tenantName, adminName string) (Actor, string, error) {
	if !ValidID(tenantID) || !validName(tenantName, 256) || !validName(adminName, 256) {
		return Actor{}, "", Invalid("A valid tenant ID, tenant name and administrator name are required.")
	}
	actor := Actor{TenantID: tenantID, UserID: NewID("user"), Role: "admin"}
	token := newKey()
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		result, err := tx.Exec(ctx, `INSERT INTO tenants(id,name) VALUES ($1,$2) ON CONFLICT DO NOTHING`, tenantID, tenantName)
		if err != nil {
			return err
		}
		if result.RowsAffected() == 0 {
			return conflicts("TENANT_EXISTS", "This tenant already has an initialization record.")
		}
		if _, err := insertUser(ctx, tx, tenantID, actor.UserID, adminName, actor.Role); err != nil {
			return err
		}
		key, err := insertKey(ctx, tx, tenantID, actor.UserID, "bootstrap", token, time.Now().UTC().AddDate(0, 0, 1))
		if err != nil {
			return err
		}
		actor.KeyID = key.ID
		return record(ctx, tx, Command{Actor: actor, RequestID: NewID("req")}, nil, nil, "tenant.bootstrap", tenantID, "created")
	})
	if err != nil {
		return Actor{}, "", err
	}
	return actor, token, nil
}

func (s *Service) GetTenant(ctx context.Context, actor Actor) (Tenant, error) {
	var tenant Tenant
	err := s.pool.QueryRow(ctx, `SELECT id,name,project_limit,object_quota_bytes,version FROM tenants WHERE id=$1`, actor.TenantID).
		Scan(&tenant.ID, &tenant.Name, &tenant.ProjectLimit, &tenant.ObjectQuotaBytes, &tenant.Version)
	return tenant, visibleError(err)
}

type TenantQuota struct {
	ProjectLimit     *int   `json:"project_limit,omitempty"`
	ObjectQuotaBytes *int64 `json:"object_quota_bytes,omitempty"`
}

func (s *Service) SetQuota(ctx context.Context, cmd Command, expectedVersion int, limits TenantQuota) (Tenant, error) {
	if (limits.ProjectLimit == nil && limits.ObjectQuotaBytes == nil) ||
		(limits.ProjectLimit != nil && (*limits.ProjectLimit < 0 || *limits.ProjectLimit > 2147483647)) ||
		(limits.ObjectQuotaBytes != nil && *limits.ObjectQuotaBytes < 0) {
		return Tenant{}, Invalid("Invalid tenant quota.")
	}
	var request any = []any{expectedVersion, limits}
	if limits.ObjectQuotaBytes == nil {
		request = [2]int{expectedVersion, *limits.ProjectLimit}
	}
	return mutate(ctx, s, cmd, "tenant.quota", request, requireAdmin, func(tx pgx.Tx, actor Actor) (Tenant, error) {
		var tenant Tenant
		err := tx.QueryRow(ctx, `UPDATE tenants SET project_limit=COALESCE($3,project_limit),object_quota_bytes=COALESCE($4,object_quota_bytes),
			version=version+1 WHERE id=$1 AND version=$2 RETURNING id,name,project_limit,object_quota_bytes,version`,
			actor.TenantID, expectedVersion, limits.ProjectLimit, limits.ObjectQuotaBytes).
			Scan(&tenant.ID, &tenant.Name, &tenant.ProjectLimit, &tenant.ObjectQuotaBytes, &tenant.Version)
		if errors.Is(err, pgx.ErrNoRows) {
			return Tenant{}, StaleVersion()
		}
		if err != nil {
			return Tenant{}, err
		}
		return tenant, record(ctx, tx, cmd, nil, nil, "tenant.quota", tenant.ID, "updated")
	})
}

func insertUser(ctx context.Context, tx pgx.Tx, tenantID, userID, name, role string) (User, error) {
	if _, err := tx.Exec(ctx, `INSERT INTO users(id,name) VALUES ($1,$2)`, userID, name); err != nil {
		return User{}, err
	}
	var user User
	err := tx.QueryRow(ctx, `INSERT INTO tenant_memberships(tenant_id,user_id,role) VALUES ($1,$2,$3)
		RETURNING user_id,$4::text,role,version,revoked_at,artifact_quota_bytes`, tenantID, userID, role, name).
		Scan(&user.ID, &user.Name, &user.Role, &user.Version, &user.RevokedAt, &user.ArtifactQuotaBytes)
	return user, err
}

func (s *Service) CreateUser(ctx context.Context, cmd Command, name, role string) (User, error) {
	if !validName(name, 256) || !validRole(role) {
		return User{}, Invalid("A valid user name and role are required.")
	}
	return mutate(ctx, s, cmd, "user.create", [2]string{name, role}, requireAdmin, func(tx pgx.Tx, actor Actor) (User, error) {
		user, err := insertUser(ctx, tx, actor.TenantID, NewID("user"), name, role)
		if err != nil {
			return User{}, err
		}
		return user, record(ctx, tx, cmd, nil, nil, "user.create", user.ID, "created")
	})
}

func (s *Service) SetRole(ctx context.Context, cmd Command, id string, expectedVersion int, role string, revoke *bool) (User, error) {
	return s.SetMembership(ctx, cmd, id, expectedVersion, MembershipUpdate{Role: role, Revoked: revoke})
}

func (s *Service) SetMembership(ctx context.Context, cmd Command, id string, expectedVersion int, input MembershipUpdate) (User, error) {
	role, revoke := input.Role, input.Revoked
	if !validRole(role) || !ValidID(id) || input.ArtifactQuotaBytes != nil && !validArtifactQuota(*input.ArtifactQuotaBytes) {
		return User{}, Invalid("Invalid user, role or artifact quota.")
	}
	revokeKeys := revoke != nil && *revoke
	if id == cmd.Actor.UserID && (revokeKeys || role != "admin") {
		return User{}, conflicts("SELF_ROLE_CHANGE", "A different administrator must change this membership.")
	}
	var request any = []any{id, expectedVersion, role, revoke}
	quotaArg := input.ArtifactQuotaBytes
	if quotaArg != nil {
		request = []any{id, expectedVersion, role, revoke, *quotaArg}
	}
	return mutate(ctx, s, cmd, "user.role", request, requireAdmin, func(tx pgx.Tx, actor Actor) (User, error) {
		var user User
		err := tx.QueryRow(ctx, `UPDATE tenant_memberships m
			SET role=$4,artifact_quota_bytes=COALESCE($6::bigint,m.artifact_quota_bytes),
				revoked_at=CASE WHEN $5::boolean IS NULL THEN m.revoked_at
				WHEN $5 THEN COALESCE(m.revoked_at,now()) ELSE NULL END,version=m.version+1
			FROM users u WHERE m.tenant_id=$1 AND m.user_id=$2 AND m.version=$3 AND u.id=m.user_id
			RETURNING m.user_id,u.name,m.role,m.version,m.revoked_at,m.artifact_quota_bytes`, actor.TenantID, id, expectedVersion, role, revoke, quotaArg).
			Scan(&user.ID, &user.Name, &user.Role, &user.Version, &user.RevokedAt, &user.ArtifactQuotaBytes)
		if errors.Is(err, pgx.ErrNoRows) {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_memberships WHERE tenant_id=$1 AND user_id=$2)`, actor.TenantID, id).Scan(&exists); err != nil {
				return User{}, err
			}
			if !exists {
				return User{}, NotFound()
			}
			return User{}, StaleVersion()
		}
		if err != nil {
			return User{}, err
		}
		if revokeKeys {
			if _, err := tx.Exec(ctx, `UPDATE web_credentials SET suspended=true,version=version+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND user_id=$2 AND NOT suspended`, actor.TenantID, id); err != nil {
				return User{}, err
			}
			if _, err := tx.Exec(ctx, `UPDATE api_keys SET revoked_at=now() WHERE tenant_id=$1 AND user_id=$2 AND revoked_at IS NULL`, actor.TenantID, id); err != nil {
				return User{}, err
			}
		}
		return user, record(ctx, tx, cmd, nil, nil, "user.role", user.ID, "updated")
	})
}

func (s *Service) IssueKey(ctx context.Context, cmd Command, userID, name string, expiresAt time.Time) (APIKey, string, error) {
	if !ValidID(userID) || !validName(name, 256) || expiresAt.IsZero() {
		return APIKey{}, "", Invalid("A user, key name and expiration are required.")
	}
	expiresAt = expiresAt.UTC()
	var token string
	key, err := mutate(ctx, s, cmd, "key.issue", []any{userID, name, expiresAt}, requireAdmin, func(tx pgx.Tx, actor Actor) (APIKey, error) {
		if !expiresAt.After(time.Now()) {
			return APIKey{}, Invalid("The key expiration must be in the future.")
		}
		var target string
		if err := tx.QueryRow(ctx, `SELECT user_id FROM tenant_memberships WHERE tenant_id=$1 AND user_id=$2 AND revoked_at IS NULL FOR SHARE`,
			actor.TenantID, userID).Scan(&target); err != nil {
			return APIKey{}, visibleError(err)
		}
		token = newKey()
		result, err := insertKey(ctx, tx, actor.TenantID, userID, name, token, expiresAt)
		if err != nil {
			return APIKey{}, err
		}
		return result, record(ctx, tx, cmd, nil, nil, "key.issue", result.ID, "created")
	})
	if err != nil {
		return APIKey{}, "", err
	}
	return key, token, nil
}

func (s *Service) RevokeKey(ctx context.Context, cmd Command, id string) (APIKey, error) {
	if !ValidID(id) {
		return APIKey{}, Invalid("Invalid key ID.")
	}
	return mutate(ctx, s, cmd, "key.revoke", id, requireAdmin, func(tx pgx.Tx, actor Actor) (APIKey, error) {
		var key APIKey
		err := tx.QueryRow(ctx, `UPDATE api_keys SET revoked_at=COALESCE(revoked_at,now()) WHERE tenant_id=$1 AND id=$2 AND credential_kind='api_key'
			RETURNING id,user_id,name,prefix,expires_at,revoked_at`, actor.TenantID, id).
			Scan(&key.ID, &key.UserID, &key.Name, &key.Prefix, &key.ExpiresAt, &key.RevokedAt)
		if err != nil {
			return APIKey{}, visibleError(err)
		}
		return key, record(ctx, tx, cmd, nil, nil, "key.revoke", key.ID, "revoked")
	})
}

func (s *Service) LoseAuthorization(ctx context.Context, actor Actor, requestID, action string) {
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		return audit(ctx, tx, Command{Actor: actor, RequestID: requestID}, action, "", "denied")
	})
	if err != nil {
		s.log.Error("denied request audit failed", "request_id", requestID, "error_type", fmt.Sprintf("%T", err))
	}
}
