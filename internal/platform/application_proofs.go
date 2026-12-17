package platform

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// These fields, in this order, form an unambiguous signing input. Only
// restricted ASCII identifiers and Unix timestamps are allowed.
type ApplicationStatement struct {
	Audience   string `json:"audience"`
	Purpose    string `json:"purpose"`
	Tenant     string `json:"tenant_id"`
	User       string `json:"user_id"`
	Project    string `json:"project_id"`
	Version    int    `json:"project_version"`
	Namespace  string `json:"namespace"`
	Issuer     string `json:"issuer_id"`
	App        string `json:"application_id,omitempty"`
	Suite      string `json:"suite_id,omitempty"`
	Replaces   string `json:"replaces_identity_id,omitempty"`
	Nonce      string `json:"nonce"`
	Issued     int64  `json:"issued_at"`
	BindBefore int64  `json:"bind_before"`
	Expires    int64  `json:"expires_at"`
}
type ApplicationAttestation struct {
	Statement ApplicationStatement `json:"statement"`
	Signature string               `json:"signature"`
}
type ApplicationProof struct {
	Identity   IdentityHint `json:"identity"`
	Version    int          `json:"project_version"`
	BindBefore time.Time    `json:"bind_before"`
	Expires    time.Time    `json:"expires_at"`
}

func (v ApplicationStatement) SigningPayload() []byte {
	data, _ := json.Marshal(v)
	return data
}
func applicationUnverified() *Error {
	return conflicts("IDENTITY_UNVERIFIED", "Obtain a current identity proof for this tenant, user and project.")
}

func (s *Service) RegisterIssuedProof(ctx context.Context, cmd Command, purpose IssuerPurpose, project string, version int, input ApplicationAttestation) (ApplicationProof, error) {
	v := input.Statement
	sig, err := base64.RawURLEncoding.Strict().DecodeString(input.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize || base64.RawURLEncoding.EncodeToString(sig) != input.Signature ||
		v.Purpose != "bind_"+string(purpose) || v.Audience != "runisle.project-identity/v1" || !ValidID(project) || version < 1 || v.Tenant != cmd.Actor.TenantID ||
		v.User != cmd.Actor.UserID || v.Project != project || v.Version != version || !validIssuer(v.Namespace) || !ValidID(v.Issuer) || !ValidID(v.Nonce) || len(v.Nonce) < 16 {
		return ApplicationProof{}, applicationUnverified()
	}
	digest := applicationDigest(v.Namespace, v.App)
	prefix := "application"
	switch purpose {
	case SuiteIssuerPurpose:
		if !ValidID(v.Suite) || v.App != "" || v.Replaces != "" && !ValidID(v.Replaces) {
			return ApplicationProof{}, applicationUnverified()
		}
		digest = sha256.Sum256([]byte("runisle.test_suite/v1\x00" + v.Namespace + "\x00" + v.Suite))
		prefix = "suite-proof"
	case ApplicationIssuerPurpose:
		if !ValidID(v.App) || v.Suite != "" || v.Replaces != "" {
			return ApplicationProof{}, applicationUnverified()
		}
	default:
		return ApplicationProof{}, applicationUnverified()
	}
	nonce := sha256.Sum256([]byte(v.Nonce))
	request := sha256.Sum256(append(v.SigningPayload(), sig...))
	auth := func(tx pgx.Tx, a Actor) error {
		key, expiration, err := lockTrustedIssuer(ctx, tx, a.TenantID, v.Issuer, v.Namespace, purpose)
		if err != nil {
			return err
		}
		if err = authorizeProjectWrite(ctx, tx, a, project); err != nil {
			return err
		}
		now := time.Now().Unix()
		if v.Issued > now || v.Issued < now-300 || v.BindBefore <= now || v.BindBefore > v.Issued+300 ||
			v.Expires < v.BindBefore || v.Expires > expiration.Unix() || !ed25519.Verify(key, v.SigningPayload(), sig) {
			return applicationUnverified()
		}
		// The same statement may recover a lost receipt. A stale unbound
		// proof or a retired identity must never look like an active proof.
		var invalidated bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM application_proofs p
   JOIN projects pr ON (pr.tenant_id,pr.id)=(p.tenant_id,p.project_id)
   WHERE p.tenant_id=$1 AND p.issuer_id=$2 AND p.nonce_hash=$3
   AND (p.expires_at<=clock_timestamp() OR p.bind_before<=clock_timestamp()
     OR p.identity_id IS NULL AND pr.version<>p.project_version
     OR p.identity_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM active_issued_identities i
       WHERE (i.tenant_id,i.project_id,i.id,i.evidence_ref)=(p.tenant_id,p.project_id,p.identity_id,p.id))))`,
			a.TenantID, v.Issuer, nonce[:]).Scan(&invalidated)
		if err != nil {
			return err
		}
		if invalidated {
			return applicationUnverified()
		}
		return nil
	}
	return mutate(ctx, s, cmd, purpose.action("proof.register"), []any{cmd.Actor.KeyID, request}, auth, func(tx pgx.Tx, a Actor) (ApplicationProof, error) {
		result := ApplicationProof{Identity: issuedHint(purpose, v.Namespace, NewID(prefix), digest[:]), Version: version, BindBefore: time.Unix(v.BindBefore, 0).UTC(), Expires: time.Unix(v.Expires, 0).UTC()}
		var current int
		err := tx.QueryRow(ctx, `SELECT version FROM projects WHERE tenant_id=$1 AND id=$2 AND state='active' AND ($3<>'test_suite' OR kind='target_only')`, a.TenantID, project, purpose).Scan(&current)
		if err != nil {
			return ApplicationProof{}, visibleError(err)
		}
		if current != version {
			return ApplicationProof{}, StaleVersion()
		}
		if purpose == SuiteIssuerPurpose && v.Replaces != "" {
			var valid bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM suite_identity_owners m JOIN project_identities i
			 ON (m.tenant_id,m.project_id,m.identity_id)=(i.tenant_id,i.project_id,i.id)
			 WHERE m.tenant_id=$1 AND m.namespace=$2 AND m.identity_hash=$3 AND m.identity_id=$4
			 AND least(i.expires_at,i.revoked_at)<=clock_timestamp()
			 AND least(i.expires_at,i.revoked_at)<=to_timestamp($5::bigint))`, a.TenantID, v.Namespace, digest[:], v.Replaces, v.Issued).Scan(&valid); err != nil {
				return ApplicationProof{}, err
			}
			if !valid {
				return ApplicationProof{}, applicationUnverified()
			}
		}
		tag, err := tx.Exec(ctx, `INSERT INTO application_proofs(tenant_id,project_id,id,issuer_id,user_id,key_id,project_version,nonce_hash,identity_hash,bind_before,expires_at,replaces_identity_id)
   VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,nullif($12,'')) ON CONFLICT DO NOTHING`, a.TenantID, project, result.Identity.ProofRef, v.Issuer, a.UserID, a.KeyID, version, nonce[:], digest[:], result.BindBefore, result.Expires, v.Replaces)
		if err != nil {
			return ApplicationProof{}, err
		}
		if tag.RowsAffected() != 1 {
			return ApplicationProof{}, applicationUnverified()
		}
		return result, record(ctx, tx, cmd, &project, nil, purpose.action("proof.register"), result.Identity.ProofRef, "verified")
	})
}

func (s *Service) bindIssuedIdentity(ctx context.Context, cmd Command, project string, version int, hint IdentityHint) (projectIdentity, error) {
	purpose, method := IssuerPurpose(hint.Kind), "application_registry"
	if purpose == SuiteIssuerPurpose {
		method = "signed_suite_registry"
	}
	if !validIssuer(hint.Issuer) {
		return projectIdentity{}, Unsupported("This identity kind requires a configured trusted issuer.")
	}
	var expires time.Time
	var digest []byte
	var issuerID, previous string
	// Recheck the issuer and the project membership before accepting an
	// idempotent receipt. A retired proof must not report a verified identity.
	authorize := func(tx pgx.Tx, a Actor) error {
		err := tx.QueryRow(ctx, `SELECT p.issuer_id FROM application_proofs p WHERE p.tenant_id=$1 AND p.project_id=$2 AND p.id=$3
    AND p.user_id=$4 AND p.key_id=$5 AND p.project_version=$6`, a.TenantID, project, hint.ProofRef, a.UserID, a.KeyID, version).Scan(&issuerID)
		if errors.Is(err, pgx.ErrNoRows) {
			return applicationUnverified()
		}
		if err != nil {
			return err
		}
		if _, _, err = lockTrustedIssuer(ctx, tx, a.TenantID, issuerID, hint.Issuer, purpose); err != nil {
			return err
		}
		if err = authorizeProjectWrite(ctx, tx, a, project); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT p.identity_hash,p.expires_at,coalesce(p.replaces_identity_id,'') FROM application_proofs p
   JOIN projects x ON (x.tenant_id,x.id)=(p.tenant_id,p.project_id)
   LEFT JOIN project_identities i ON (i.tenant_id,i.project_id,i.id)=(p.tenant_id,p.project_id,p.identity_id)
   WHERE p.tenant_id=$1 AND p.project_id=$2 AND p.id=$3 AND p.expires_at>clock_timestamp() AND x.state='active' AND ($4<>'test_suite' OR x.kind='target_only')
   AND (p.identity_id IS NULL AND p.bind_before>clock_timestamp() OR i.id IS NOT NULL AND i.revoked_at IS NULL AND i.expires_at>clock_timestamp())
   FOR UPDATE OF p`, a.TenantID, project, hint.ProofRef, purpose).Scan(&digest, &expires, &previous)
		if errors.Is(err, pgx.ErrNoRows) {
			return applicationUnverified()
		}
		if err != nil {
			return err
		}
		if issuedHint(purpose, hint.Issuer, hint.ProofRef, digest) != hint {
			return applicationUnverified()
		}
		return nil
	}
	return mutate(ctx, s, cmd, "project.identity.bind", []any{project, version, hint}, authorize, func(tx pgx.Tx, a Actor) (projectIdentity, error) {
		var identity projectIdentity
		var current int
		if err := tx.QueryRow(ctx, `SELECT version FROM projects WHERE tenant_id=$1 AND id=$2`, a.TenantID, project).Scan(&current); err != nil {
			return identity, err
		}
		if current != version {
			return identity, StaleVersion()
		}
		// Expired records remain in the history but must not prevent re-binding.
		if _, err := tx.Exec(ctx, `UPDATE project_identities SET revoked_at=clock_timestamp(),version=version+1 WHERE tenant_id=$1 AND project_id=$2
   AND kind=$5 AND issuer_instance=$6 AND issuer_namespace=$3 AND identity_key_hash=$4 AND revoked_at IS NULL AND expires_at<=clock_timestamp()`,
			a.TenantID, project, hint.Issuer, digest, purpose, method); err != nil {
			return identity, err
		}
		err := tx.QueryRow(ctx, `INSERT INTO project_identities AS i(tenant_id,project_id,id,kind,issuer_namespace,issuer_instance,identity_key_hash,evidence_ref,expires_at)
   VALUES($1,$2,$3,$8,$4,$9,$5,$6,$7) ON CONFLICT DO NOTHING RETURNING `+projectIdentityJSON,
			a.TenantID, project, NewID("identity"), hint.Issuer, digest, hint.ProofRef, expires, purpose, method).Scan(&identity)
		if errors.Is(err, pgx.ErrNoRows) {
			return identity, conflicts("BINDING_CONFLICT", "Revoke the current identity before replacing it.")
		}
		if err != nil {
			return identity, err
		}
		if purpose == SuiteIssuerPurpose {
			if err := claimSuiteIdentity(ctx, tx, a, identity, digest, previous); err != nil {
				return identity, err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE application_proofs SET identity_id=$4 WHERE tenant_id=$1 AND project_id=$2 AND id=$3
   AND identity_id IS NULL AND bind_before>clock_timestamp() AND expires_at>clock_timestamp()`, a.TenantID, project, hint.ProofRef, identity.ID)
		if err != nil {
			return identity, err
		}
		if tag.RowsAffected() != 1 {
			return identity, applicationUnverified()
		}
		if _, err = tx.Exec(ctx, `UPDATE projects SET version=version+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`, a.TenantID, project); err != nil {
			return identity, err
		}
		return identity, record(ctx, tx, cmd, &project, nil, "project.identity.bind", identity.ID, "verified")
	})
}

// A proof issued before a revocation cannot silently claim a new owner.
// Rebinding requires an explicit predecessor signed by the registry.
func claimSuiteIdentity(ctx context.Context, tx pgx.Tx, a Actor, i projectIdentity, digest []byte, previous string) error {
	var tag string
	err := tx.QueryRow(ctx, `INSERT INTO suite_identity_owners AS m(tenant_id,namespace,identity_hash,project_id,identity_id)
 SELECT $1,$2,$3,$4,$5 WHERE $6::text='' OR EXISTS(SELECT 1 FROM suite_identity_owners o
  WHERE o.tenant_id=$1 AND o.namespace=$2 AND o.identity_hash=$3 AND o.identity_id=$6)
 ON CONFLICT (tenant_id,namespace,identity_hash) DO UPDATE SET project_id=excluded.project_id,identity_id=excluded.identity_id
 WHERE m.identity_id=$6 AND EXISTS(SELECT 1 FROM project_identities old
 WHERE (old.tenant_id,old.project_id,old.id)=(m.tenant_id,m.project_id,m.identity_id)
 AND (old.revoked_at IS NOT NULL OR old.expires_at<=clock_timestamp()))
 RETURNING identity_id`, a.TenantID, i.Issuer, digest, i.ProjectID, i.ID, previous).Scan(&tag)
	if errors.Is(err, pgx.ErrNoRows) {
		return applicationUnverified()
	}
	return err
}
