package platform

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type WebSession struct {
	Actor
	Username   string    `json:"username"`
	MustChange bool      `json:"must_change_password"`
	ExpiresAt  time.Time `json:"expires_at"`
	CSRF       string    `json:"csrf_token"`
}

func loginLimited() error {
	return &Error{"LOGIN_RATE_LIMITED", "Too many attempts. Try again later.", 429, true}
}

// Commit counters independently so failed transactions cannot refund attempts.
func (s *Service) webAttempt(ctx context.Context, tenant, name string) error {
	digest := sha256.Sum256([]byte(name))
	limited := false
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		for _, item := range []struct {
			bucket string
			limit  int
		}{{"tenant", 120}, {hex.EncodeToString(digest[:2])[:3], 10}} {
			var attempts int
			err := tx.QueryRow(ctx, `INSERT INTO web_login_limits AS l(tenant_id,bucket,window_start,attempts)
 VALUES($1,$2,now(),1) ON CONFLICT (tenant_id,bucket) DO UPDATE SET
 attempts=CASE WHEN l.window_start<=now()-interval '1 minute' THEN 1 ELSE LEAST(l.attempts+1,121) END,
 window_start=CASE WHEN l.window_start<=now()-interval '1 minute' THEN now() ELSE l.window_start END
 RETURNING attempts`, tenant, item.bucket).Scan(&attempts)
			if err != nil {
				return err
			}
			if attempts > item.limit {
				limited = true
				break
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if limited {
		return loginLimited()
	}
	return nil
}

func webProof(token string) string {
	digest := sha256.Sum256([]byte("runisle-console-csrf:" + token))
	return hex.EncodeToString(digest[:])
}

func (s *Service) WebLogin(ctx context.Context, tenant, origin, name, password, id string) (WebSession, string, error) {
	var sess WebSession
	if err := s.webAttempt(ctx, tenant, name); err != nil {
		return sess, "", err
	}
	if !webUsername.MatchString(name) {
		name = ""
	}
	denied := &Error{"UNAUTHORIZED", "Invalid login name or password.", 401, false}
	token := rand.Text() + rand.Text()
	digest := sha256.Sum256([]byte(token))
	var rejected bool
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		var v verifier
		sess.TenantID = tenant
		sess.Username = name
		err := tx.QueryRow(ctx, `SELECT m.user_id,m.role,w.must_change,w.salt,w.derived_key,w.rounds
 FROM tenant_memberships m JOIN web_credentials w USING(tenant_id,user_id)
 WHERE m.tenant_id=$1 AND w.username=$2 AND m.revoked_at IS NULL AND NOT w.suspended FOR SHARE OF m,w`, tenant, name).Scan(&sess.UserID, &sess.Role, &sess.MustChange, &v.salt, &v.hash, &v.rounds)
		missing := errors.Is(err, pgx.ErrNoRows)
		if missing {
			v = verifier{make([]byte, 32), make([]byte, 32), webPasswordRounds}
		} else if err != nil {
			return err
		}
		ok, err := v.matches(password)
		if err != nil {
			return err
		}
		if !ok || missing || !validWebPassword(password) {
			rejected = true
			return audit(ctx, tx, Command{Actor: Actor{TenantID: tenant, UserID: "anonymous"}, RequestID: id}, "web.login", tenant, "denied")
		}
		sess.KeyID = NewID("web")
		sess.CSRF = webProof(token)
		if err = tx.QueryRow(ctx, `INSERT INTO api_keys(tenant_id,id,user_id,key_hash,name,prefix,expires_at,credential_kind,web_origin)
 VALUES($1,$2,$3,$4,'web','',clock_timestamp()+interval '8 hours','web_session',$5) RETURNING expires_at`, tenant, sess.KeyID, sess.UserID, digest[:], origin).Scan(&sess.ExpiresAt); err != nil {
			return err
		}
		return audit(ctx, tx, Command{Actor: sess.Actor, RequestID: id}, "web.login", sess.UserID, "accepted")
	})
	if err != nil {
		return WebSession{}, "", err
	}
	if rejected {
		return WebSession{}, "", denied
	}
	return sess, token, nil
}

func (s *Service) WebAuthenticate(ctx context.Context, tenant, origin, token string) (WebSession, error) {
	var sess WebSession
	if len(token) < 32 || len(token) > 128 {
		return sess, Unauthorized()
	}
	digest := sha256.Sum256([]byte(token))
	err := s.pool.QueryRow(ctx, `SELECT m.tenant_id,m.user_id,m.role,k.id,w.username,w.must_change,k.expires_at
 FROM api_keys k JOIN tenant_memberships m USING(tenant_id,user_id) JOIN web_credentials w USING(tenant_id,user_id)
 WHERE k.tenant_id=$1 AND k.web_origin=$2 AND k.key_hash=$3 AND k.credential_kind='web_session'
 AND m.revoked_at IS NULL AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp() AND NOT w.suspended`, tenant, origin, digest[:]).Scan(&sess.TenantID, &sess.UserID, &sess.Role, &sess.KeyID, &sess.Username, &sess.MustChange, &sess.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return WebSession{}, Unauthorized()
	}
	if err != nil {
		return WebSession{}, err
	}
	sess.CSRF = webProof(token)
	return sess, nil
}

func (s *Service) WebLogout(ctx context.Context, cmd Command) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		a := cmd.Actor
		res, err := tx.Exec(ctx, `UPDATE api_keys SET revoked_at=clock_timestamp() WHERE tenant_id=$1 AND user_id=$2 AND id=$3 AND credential_kind='web_session' AND revoked_at IS NULL`, a.TenantID, a.UserID, a.KeyID)
		if err != nil {
			return err
		}
		if res.RowsAffected() != 1 {
			return Unauthorized()
		}
		return audit(ctx, tx, cmd, "web.logout", a.UserID, "revoked")
	})
}

func (s *Service) ChangeWebPassword(ctx context.Context, cmd Command, old, password string) error {
	a := cmd.Actor
	if !validWebPassword(password) || password == old {
		return Invalid("A different valid password is required.")
	}
	if err := s.webAttempt(ctx, a.TenantID, a.UserID); err != nil {
		return err
	}
	var mismatch bool
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		var v verifier
		err := tx.QueryRow(ctx, `SELECT w.salt,w.derived_key,w.rounds FROM tenant_memberships m JOIN web_credentials w USING(tenant_id,user_id)
 WHERE m.tenant_id=$1 AND m.user_id=$2 AND NOT w.suspended AND m.revoked_at IS NULL FOR UPDATE OF m,w`, a.TenantID, a.UserID).Scan(&v.salt, &v.hash, &v.rounds)
		if errors.Is(err, pgx.ErrNoRows) {
			return Unauthorized()
		}
		if err != nil {
			return err
		}
		if _, err = currentActor(ctx, tx, a); err != nil {
			return err
		}
		ok, err := v.matches(old)
		if err != nil {
			return err
		}
		if !ok {
			mismatch = true
			return audit(ctx, tx, cmd, "web.password", a.UserID, "denied")
		}
		updated, err := newVerifier(password)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE web_credentials SET salt=$3,derived_key=$4,rounds=$5,version=version+1,must_change=false,updated_at=clock_timestamp() WHERE tenant_id=$1 AND user_id=$2`, a.TenantID, a.UserID, updated.salt, updated.hash, updated.rounds); err != nil {
			return err
		}
		if err = invalidateWeb(ctx, tx, a.TenantID, a.UserID); err != nil {
			return err
		}
		return audit(ctx, tx, cmd, "web.password", a.UserID, "changed")
	})
	if err != nil {
		return err
	}
	if mismatch {
		return &Error{"PASSWORD_MISMATCH", "The current password is incorrect.", 403, false}
	}
	return nil
}
