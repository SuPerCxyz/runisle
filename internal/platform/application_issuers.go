package platform

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type IssuerPurpose string

const (
	ApplicationIssuerPurpose IssuerPurpose = "external_application"
	SuiteIssuerPurpose       IssuerPurpose = "test_suite"
)

func (p IssuerPurpose) action(suffix string) string {
	if p == SuiteIssuerPurpose {
		return "suite." + suffix
	}
	return "application." + suffix
}

type ApplicationIssuer struct {
	ID          string    `json:"issuer_id"`
	Namespace   string    `json:"namespace"`
	Fingerprint string    `json:"key_fingerprint"`
	Version     int       `json:"version"`
	Expires     time.Time `json:"expires_at"`
	State       string    `json:"state"`
}
type ApplicationIssuerInput struct {
	Namespace string    `json:"namespace"`
	Key       string    `json:"public_key"`
	Expires   time.Time `json:"expires_at"`
	Previous  string    `json:"previous_issuer_id,omitempty"`
}

const issuerFields = `SELECT id,namespace,'sha256:'||encode(sha256(public_key),'hex'),version,expires_at,
 CASE WHEN revoked_at IS NOT NULL THEN 'revoked' WHEN expires_at<=clock_timestamp() THEN 'expired' ELSE 'active' END FROM application_issuers a`

func scanApplicationIssuer(row pgx.Row) (ApplicationIssuer, error) {
	var v ApplicationIssuer
	err := row.Scan(&v.ID, &v.Namespace, &v.Fingerprint, &v.Version, &v.Expires, &v.State)
	return v, visibleError(err)
}

func (s *Service) TrustedIssuers(ctx context.Context, a Actor, purpose IssuerPurpose, cursor string, limit int) (environmentPage[ApplicationIssuer], error) {
	var result environmentPage[ApplicationIssuer]
	if cursor != "" && !ValidID(cursor) || limit < 1 || limit > 200 {
		return result, Invalid("Invalid cursor or page size.")
	}
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, a)
		if err != nil {
			return err
		}
		if err = requireAdmin(tx, actor); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, issuerFields+` WHERE tenant_id=$1 AND id>$2 AND purpose=$4
   AND NOT EXISTS (SELECT 1 FROM application_issuers n WHERE n.tenant_id=a.tenant_id AND n.predecessor_id=a.id)
   ORDER BY id LIMIT $3`, actor.TenantID, cursor, limit+1, purpose)
		if err != nil {
			return err
		}
		defer rows.Close()
		list := []ApplicationIssuer{}
		for rows.Next() {
			v, err := scanApplicationIssuer(rows)
			if err != nil {
				return err
			}
			list = append(list, v)
		}
		result = environmentPageOf(list, limit, func(v ApplicationIssuer) string { return v.ID })
		return rows.Err()
	})
	return result, err
}

func validIssuer(name string) bool {
	return providerKey.MatchString(name) && !strings.HasSuffix(name, ".") && !strings.Contains(name, "..") && name != "runisle"
}

func (s *Service) RegisterTrustedIssuer(ctx context.Context, cmd Command, purpose IssuerPurpose, version int, input ApplicationIssuerInput) (ApplicationIssuer, error) {
	pub, err := base64.RawURLEncoding.Strict().DecodeString(input.Key)
	if !validIssuer(input.Namespace) || err != nil || !acceptableSigningKey(pub) || base64.RawURLEncoding.EncodeToString(pub) != input.Key || input.Expires.IsZero() ||
		(input.Previous != "" && (!ValidID(input.Previous) || version < 1)) || (input.Previous == "" && version != 0) {
		return ApplicationIssuer{}, Invalid("Use a dedicated lowercase issuer namespace, Ed25519 public key and expiration.")
	}
	id, err := mutate(ctx, s, cmd, purpose.action("issuer.register"), []any{version, input}, requireAdmin, func(tx pgx.Tx, a Actor) (string, error) {
		if !input.Expires.After(time.Now()) {
			return "", Invalid("Choose a future issuer expiration.")
		}
		if input.Previous != "" {
			prior, err := scanApplicationIssuer(tx.QueryRow(ctx, issuerFields+` WHERE tenant_id=$1 AND id=$2 AND purpose=$3 FOR UPDATE`, a.TenantID, input.Previous, purpose))
			if err != nil {
				return "", err
			}
			if prior.Version != version || prior.State != "revoked" || prior.Namespace != input.Namespace {
				return "", StaleVersion()
			}
		}
		id := NewID("issuer")
		tag, err := tx.Exec(ctx, `INSERT INTO application_issuers (tenant_id,id,namespace,public_key,expires_at,predecessor_id,purpose)
   VALUES($1,$2,$3,$4,$5,nullif($6,''),$7) ON CONFLICT DO NOTHING`, a.TenantID, id, input.Namespace, pub, input.Expires, input.Previous, purpose)
		if err != nil {
			return "", err
		}
		if tag.RowsAffected() != 1 {
			return "", conflicts("BINDING_CONFLICT", "Check the current namespace registration and use a fresh public key.")
		}
		return id, audit(ctx, tx, cmd, purpose.action("issuer.register"), id, "registered")
	})
	if err != nil {
		return ApplicationIssuer{}, err
	}
	return scanApplicationIssuer(s.pool.QueryRow(ctx, issuerFields+` WHERE tenant_id=$1 AND id=$2 AND purpose=$3`, cmd.Actor.TenantID, id, purpose))
}

func (s *Service) RevokeTrustedIssuer(ctx context.Context, cmd Command, purpose IssuerPurpose, id string, version int) (ApplicationIssuer, error) {
	if !ValidID(id) || version < 1 {
		return ApplicationIssuer{}, Invalid("Choose a registered issuer and its version.")
	}
	return mutate(ctx, s, cmd, purpose.action("issuer.revoke"), []any{id, version}, requireAdmin, func(tx pgx.Tx, a Actor) (ApplicationIssuer, error) {
		v, err := scanApplicationIssuer(tx.QueryRow(ctx, issuerFields+` WHERE tenant_id=$1 AND id=$2 AND purpose=$3 FOR UPDATE`, a.TenantID, id, purpose))
		if err != nil {
			return v, err
		}
		if v.Version != version || v.State == "revoked" {
			return v, StaleVersion()
		}
		if _, err = tx.Exec(ctx, `UPDATE application_issuers SET revoked_at=clock_timestamp(),version=version+1 WHERE tenant_id=$1 AND id=$2`, a.TenantID, id); err != nil {
			return v, err
		}
		// Order locks as issuer, project, identity, just like a signed bind.
		if _, err = tx.Exec(ctx, `SELECT id FROM projects WHERE tenant_id=$1 AND state<>'deleted' AND id IN
    (SELECT project_id FROM application_proofs WHERE tenant_id=$1 AND issuer_id=$2 AND identity_id IS NOT NULL) ORDER BY id FOR NO KEY UPDATE`, a.TenantID, id); err != nil {
			return v, err
		}
		_, err = tx.Exec(ctx, `WITH retired AS (
   UPDATE project_identities i SET revoked_at=clock_timestamp(),version=version+1 FROM application_proofs p
   WHERE (i.tenant_id,i.project_id,i.id)=(p.tenant_id,p.project_id,p.identity_id) AND i.revoked_at IS NULL AND i.kind=$5
    AND p.tenant_id=$1 AND p.issuer_id=$2 AND EXISTS (SELECT 1 FROM projects q WHERE q.tenant_id=p.tenant_id AND q.id=p.project_id AND q.state<>'deleted') RETURNING i.id,i.project_id
  ), logged AS (
   INSERT INTO audit_logs(tenant_id,id,actor_id,action,resource_id,request_id,outcome)
   SELECT $1,'audit_'||gen_random_uuid()::text,$3,'project.identity.revoke',id,$4,'issuer_revoked' FROM retired
  ) UPDATE projects SET version=version+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND id IN (SELECT project_id FROM retired)`, a.TenantID, id, a.UserID, cmd.RequestID, purpose)
		if err != nil {
			return v, err
		}
		v.Version++
		v.State = "revoked"
		return v, audit(ctx, tx, cmd, purpose.action("issuer.revoke"), id, "revoked")
	})
}

func lockTrustedIssuer(ctx context.Context, tx pgx.Tx, tenant, id, namespace string, purpose IssuerPurpose) (ed25519.PublicKey, time.Time, error) {
	var key []byte
	var expiry time.Time
	err := tx.QueryRow(ctx, `SELECT public_key,expires_at FROM application_issuers WHERE tenant_id=$1 AND id=$2 AND namespace=$3 AND purpose=$4
   AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, tenant, id, namespace, purpose).Scan(&key, &expiry)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !acceptableSigningKey(key) {
		return nil, expiry, applicationUnverified()
	}
	return key, expiry, err
}

func applicationDigest(issuer, app string) [32]byte {
	return sha256.Sum256([]byte("runisle.external_application/v1\x00" + issuer + "\x00" + app))
}

func issuedHint(purpose IssuerPurpose, issuer, ref string, digest []byte) IdentityHint {
	return IdentityHint{Kind: string(purpose), Issuer: issuer, ProofRef: ref, Fingerprint: "sha256:" + hex.EncodeToString(digest)}
}
