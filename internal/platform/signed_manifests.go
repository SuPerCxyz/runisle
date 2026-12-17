package platform

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const manifestSignaturePrefix = "mf1_"

type ManifestIssue struct {
	Revision string    `json:"project_revision_manifest_id"`
	Expires  time.Time `json:"expires_at"`
}

type ManifestProof struct {
	ManifestIssue
	Identity IdentityHint `json:"identity"`
}

type manifestAssertion struct {
	Tenant, Project, Identity, Revision, Digest string
	Version                                     int
	Expires                                     int64
}

func (m manifestAssertion) payload() []byte {
	b, _ := json.Marshal(m)
	return append([]byte("runisle.project-identity/platform_manifest/v1\x00"), b...)
}

func (m manifestAssertion) hint(signature []byte) IdentityHint {
	fingerprint := sha256.Sum256([]byte("runisle.manifest.binding/v1\x00" + m.Tenant + "\x00" + m.Project + "\x00" + m.Revision))
	return IdentityHint{Kind: "platform_manifest", Issuer: "runisle", Fingerprint: "sha256:" + hex.EncodeToString(fingerprint[:]), ProofRef: manifestSignaturePrefix + base64.RawURLEncoding.EncodeToString(signature)}
}

func signedManifest(h IdentityHint) bool {
	return h.Kind == "platform_manifest" && strings.HasPrefix(h.ProofRef, manifestSignaturePrefix)
}

// The proof is public routing metadata, never an access credential. Signing
// keys are single-use. The server record is the only source of verification keys.
func (s *Service) IssueManifest(ctx context.Context, cmd Command, project string, version int, in ManifestIssue) (ManifestProof, error) {
	if !ValidID(project) || version <= 0 || !ValidID(in.Revision) || in.Expires.IsZero() {
		return ManifestProof{}, Invalid("Choose the published revision, project version and expiration.")
	}
	in.Expires = in.Expires.UTC().Truncate(time.Second)
	proof, err := mutate(ctx, s, cmd, "manifest.issue", []any{project, version, in}, func(tx pgx.Tx, a Actor) error {
		return authorizeProjectWrite(ctx, tx, a, project)
	}, func(tx pgx.Tx, a Actor) (ManifestProof, error) {
		var empty ManifestProof
		assertion := manifestAssertion{Tenant: a.TenantID, Project: project, Identity: NewID("identity"), Revision: in.Revision, Version: version, Expires: in.Expires.Unix()}
		var current int
		err := tx.QueryRow(ctx, `SELECT p.version,r.manifest_digest FROM projects p JOIN project_revision_manifests r
    ON (p.tenant_id,p.id,p.current_revision_id)=(r.tenant_id,r.project_id,r.id)
    WHERE p.tenant_id=$1 AND p.id=$2 AND r.id=$3 AND p.state='active'`, a.TenantID, project, in.Revision).Scan(&current, &assertion.Digest)
		if err != nil {
			return empty, visibleError(err)
		}
		if current != version {
			return empty, StaleVersion()
		}
		if !in.Expires.After(time.Now()) {
			return empty, Invalid("Choose a future expiration.")
		}
		public, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return empty, err
		}
		hint := assertion.hint(ed25519.Sign(private, assertion.payload()))
		clear(private)
		digest, _ := hex.DecodeString(strings.TrimPrefix(hint.Fingerprint, "sha256:"))
		if _, err := tx.Exec(ctx, `UPDATE project_identities SET revoked_at=clock_timestamp(),version=version+1 WHERE tenant_id=$1 AND project_id=$2
    AND issuer_instance='signed_manifest' AND kind='platform_manifest' AND revoked_at IS NULL AND expires_at<=clock_timestamp() AND identity_key_hash=$3`, a.TenantID, project, digest); err != nil {
			return empty, err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO project_identities(tenant_id,project_id,id,kind,issuer_namespace,issuer_instance,identity_key_hash,evidence_ref,expires_at)
    SELECT $1,$2,$3,'platform_manifest','runisle','signed_manifest',$4,$5,$6 WHERE $6::timestamptz>clock_timestamp()
    ON CONFLICT DO NOTHING`, a.TenantID, project, assertion.Identity, digest, hint.ProofRef, in.Expires)
		if err != nil {
			return empty, err
		}
		if tag.RowsAffected() != 1 {
			return empty, conflicts("BINDING_CONFLICT", "Revoke the old signature for this revision before reissuing.")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO signed_manifest_bindings(tenant_id,project_id,identity_id,revision_id,project_version,signer,expires_at)
    VALUES($1,$2,$3,$4,$5,$6,$7)`, a.TenantID, project, assertion.Identity, in.Revision, version, public, in.Expires); err != nil {
			return empty, err
		}
		if _, err := tx.Exec(ctx, `UPDATE projects SET version=version+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`, a.TenantID, project); err != nil {
			return empty, err
		}
		return ManifestProof{in, hint}, record(ctx, tx, cmd, &project, nil, "manifest.issue", assertion.Identity, "verified")
	})
	if err != nil {
		return ManifestProof{}, err
	}
	// A successful old receipt must not present a retired binding as current.
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		if err := authorizeProjectWrite(ctx, tx, a, project); err != nil {
			return err
		}
		m, err := verifyManifestBinding(ctx, tx, a, proof.Identity)
		if err != nil {
			return err
		}
		if m.Project != project || m.Revision != proof.Revision {
			return applicationUnverified()
		}
		return nil
	})
	if err != nil {
		return ManifestProof{}, err
	}
	return proof, nil
}

func verifyManifestBinding(ctx context.Context, query queryRow, a Actor, h IdentityHint) (manifestAssertion, error) {
	var m manifestAssertion
	var public []byte
	var expires time.Time
	if !signedManifest(h) || h.Issuer != "runisle" || !ValidID(h.ProofRef) {
		return m, applicationUnverified()
	}
	code := strings.TrimPrefix(h.ProofRef, manifestSignaturePrefix)
	sig, err := base64.RawURLEncoding.Strict().DecodeString(code)
	if err != nil || len(sig) != ed25519.SignatureSize || base64.RawURLEncoding.EncodeToString(sig) != code {
		return m, applicationUnverified()
	}
	err = query.QueryRow(ctx, `SELECT b.tenant_id,b.project_id,b.identity_id,b.revision_id,r.manifest_digest,b.project_version,b.expires_at,b.signer
 FROM signed_manifest_bindings b JOIN project_identities i ON (i.tenant_id,i.project_id,i.id,i.expires_at)=(b.tenant_id,b.project_id,b.identity_id,b.expires_at)
 JOIN project_revision_manifests r ON (r.tenant_id,r.project_id,r.id)=(b.tenant_id,b.project_id,b.revision_id)
 JOIN projects p ON (p.tenant_id,p.id)=(b.tenant_id,b.project_id)
 WHERE p.tenant_id=$1 AND p.state='active' AND `+readProjectPermission+`
 AND i.kind='platform_manifest' AND i.issuer_namespace='runisle' AND i.issuer_instance='signed_manifest'
 AND i.revoked_at IS NULL AND i.expires_at>clock_timestamp() AND i.evidence_ref=$4 AND 'sha256:'||encode(i.identity_key_hash,'hex')=$5`,
		a.TenantID, a.UserID, a.Role, h.ProofRef, h.Fingerprint).Scan(&m.Tenant, &m.Project, &m.Identity, &m.Revision, &m.Digest, &m.Version, &expires, &public)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, applicationUnverified()
	}
	if err != nil {
		return m, err
	}
	m.Expires = expires.Unix()
	if !expires.After(time.Now()) || !acceptableSigningKey(public) || !ed25519.Verify(public, m.payload(), sig) || m.hint(sig) != h {
		return m, applicationUnverified()
	}
	return m, nil
}
