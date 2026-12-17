package platform

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const webPasswordRounds = 600000

var webUsername = regexp.MustCompile(`^[a-z][a-z0-9_.-]{2,31}$`)

// Bound CPU and transaction work independently of the HTTP connection limit.
var passwordSlots = make(chan struct{}, 2)

type verifier struct {
	salt, hash []byte
	rounds     int
}

func validWebPassword(password string) bool {
	n := utf8.RuneCountInString(password)
	return n >= 12 && n <= 128 && utf8.ValidString(password) && strings.TrimSpace(password) != "" && strings.IndexFunc(password, unicode.IsControl) < 0
}

func derivePassword(password string, salt []byte, rounds int) ([]byte, error) {
	if len(salt) != 32 || rounds < webPasswordRounds || rounds > 2000000 {
		return nil, errors.New("invalid password parameters")
	}
	select {
	case passwordSlots <- struct{}{}:
		defer func() { <-passwordSlots }()
	default:
		return nil, loginLimited()
	}
	return pbkdf2.Key(sha256.New, password, salt, rounds, 32)
}

func newVerifier(password string) (verifier, error) {
	v := verifier{salt: make([]byte, 32), rounds: webPasswordRounds}
	rand.Read(v.salt)
	var err error
	v.hash, err = derivePassword(password, v.salt, v.rounds)
	return v, err
}

func (v verifier) matches(password string) (bool, error) {
	actual, err := derivePassword(password, v.salt, v.rounds)
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(v.hash, actual) == 1, nil
}

func invalidateWeb(ctx context.Context, tx pgx.Tx, tenant, user string) error {
	_, err := tx.Exec(ctx, `UPDATE api_keys SET revoked_at=clock_timestamp() WHERE tenant_id=$1 AND user_id=$2 AND credential_kind='web_session' AND revoked_at IS NULL`, tenant, user)
	return err
}

// InitializeWebAdmin is only used by the local bootstrap CLI. The callback
// persists the one-time password before commit, never in the command receipt.
func (s *Service) InitializeWebAdmin(ctx context.Context, tenant, user string, write func(string) error) error {
	if !ValidID(tenant) || !ValidID(user) || write == nil {
		return Invalid("An exact tenant and bootstrap administrator are required.")
	}
	return s.transaction(ctx, func(tx pgx.Tx) error {
		var initial bool
		err := tx.QueryRow(ctx, `SELECT (m.user_id=(SELECT CASE WHEN count(*)=1 THEN min(a.actor_id) END FROM audit_logs a WHERE a.tenant_id=m.tenant_id AND a.action='tenant.bootstrap' AND a.resource_id=m.tenant_id AND a.outcome='created')) IS TRUE
        FROM tenant_memberships m WHERE m.tenant_id=$1 AND m.user_id=$2 AND m.role='admin' AND m.revoked_at IS NULL FOR UPDATE OF m`, tenant, user).Scan(&initial)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !initial {
			return Forbidden()
		}
		if err != nil {
			return err
		}
		pw := rand.Text() + rand.Text()
		v, err := newVerifier(pw)
		if err != nil {
			return err
		}
		res, err := tx.Exec(ctx, `INSERT INTO web_credentials(tenant_id,user_id,username,salt,derived_key,rounds) VALUES($1,$2,'admin',$3,$4,$5) ON CONFLICT DO NOTHING`, tenant, user, v.salt, v.hash, v.rounds)
		if err != nil {
			return err
		}
		if res.RowsAffected() != 1 {
			return conflicts("LOGIN_EXISTS", "An administrator login already exists.")
		}
		if err = audit(ctx, tx, Command{Actor: Actor{TenantID: tenant, UserID: user}, RequestID: NewID("req")}, "web.bootstrap", user, "created"); err != nil {
			return err
		}
		return write(pw)
	})
}

// SetWebPassword never passes the password (or its digest) through mutate.
// The membership version guards retries and concurrent administrator changes.
func (s *Service) SetWebPassword(ctx context.Context, cmd Command, target, username, password string, version, passwordVersion int) (User, error) {
	if !ValidID(target) || !webUsername.MatchString(username) || !validWebPassword(password) {
		return User{}, Invalid("Invalid login name or password.")
	}
	if target == cmd.Actor.UserID || cmd.Actor.Role != "admin" {
		return User{}, Forbidden()
	}
	v, err := newVerifier(password)
	if err != nil {
		return User{}, err
	}
	var member User
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		// Take locks in a stable order, including when two admins update each other.
		if _, err := tx.Exec(ctx, `SELECT user_id FROM tenant_memberships WHERE tenant_id=$1 AND user_id IN ($2,$3) ORDER BY user_id FOR UPDATE`, cmd.Actor.TenantID, target, cmd.Actor.UserID); err != nil {
			return err
		}
		actor, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		if err = requireAdmin(tx, actor); err != nil {
			return err
		}
		member, err = scanDirectoryUser(tx.QueryRow(ctx, directoryUsers+` AND m.user_id=$2`, actor.TenantID, target))
		if err != nil {
			return err
		}
		if member.Version != version || member.PasswordVersion != passwordVersion {
			return StaleVersion()
		}
		if member.RevokedAt != nil {
			return Forbidden()
		}
		if (username == "admin") != (member.Username == "admin") {
			return conflicts("USERNAME_TAKEN", "The login name is reserved.")
		}
		if member.PasswordVersion > 0 {
			var prior verifier
			if err = tx.QueryRow(ctx, `SELECT salt,derived_key,rounds FROM web_credentials WHERE tenant_id=$1 AND user_id=$2`, actor.TenantID, target).Scan(&prior.salt, &prior.hash, &prior.rounds); err != nil {
				return err
			}
			same, err := prior.matches(password)
			if err != nil {
				return err
			}
			if same {
				return Invalid("A different temporary password is required.")
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO web_credentials(tenant_id,user_id,username,salt,derived_key,rounds) VALUES ($1,$2,$3,$4,$5,$6)
             ON CONFLICT (tenant_id,user_id) DO UPDATE SET username=excluded.username,salt=excluded.salt,derived_key=excluded.derived_key,
               rounds=excluded.rounds,version=web_credentials.version+1,must_change=true,suspended=false,updated_at=clock_timestamp()`, actor.TenantID, target, username, v.salt, v.hash, v.rounds)
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			return conflicts("USERNAME_TAKEN", "The login name is unavailable.")
		}
		if err != nil {
			return err
		}
		if err = invalidateWeb(ctx, tx, actor.TenantID, target); err != nil {
			return err
		}
		member.PasswordVersion++
		member.PasswordSuspended = false
		member.Username = username
		member.MustChangePassword = true
		return audit(ctx, tx, cmd, "web.admin.reset", target, "changed")
	})
	return member, err
}
