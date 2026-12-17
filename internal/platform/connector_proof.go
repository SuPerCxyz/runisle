package platform

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// A short proof covers exactly one signed action. The private registration
// token and directory fingerprint never travel with a normal API request.
type ConnectorAction struct {
	Purpose string
	Project string
	Version int
	Key     string
	Session string
	Hints   *ResolveHints
	Opening *SessionOpen
	Sync    *SyncSource
}

func (a ConnectorAction) digest() ([32]byte, error) {
	// Canonicalize raw JSON fields and permit REST and MCP field ordering.
	raw, err := json.Marshal(a)
	if err != nil {
		return [32]byte{}, err
	}
	var normalized any
	if err = json.Unmarshal(raw, &normalized); err != nil {
		return [32]byte{}, err
	}
	raw, err = json.Marshal(normalized)
	return sha256.Sum256(raw), err
}

func (a ConnectorAction) message(id string, seconds int64, directory, token []byte) ([]byte, error) {
	digest, err := a.digest()
	if err != nil {
		return nil, err
	}
	b := []byte("runisle.connector.action/v1\x00" + id + "\x00")
	b = binary.BigEndian.AppendUint64(b, uint64(seconds))
	b = append(b, directory...)
	b = append(b, token...)
	return append(b, digest[:]...), nil
}

func (a ConnectorAction) Sign(id string, seed, directory []byte, token string) (string, error) {
	if !ValidID(id) || len(seed) != ed25519.SeedSize || len(directory) != 32 || token == "" {
		return "", LocalSourceUnavailable()
	}
	hash := sha256.Sum256([]byte(token))
	stamp := time.Now().Unix()
	message, err := a.message(id, stamp, directory, hash[:])
	if err != nil {
		return "", err
	}
	raw := binary.BigEndian.AppendUint64(nil, uint64(stamp))
	raw = append(raw, ed25519.Sign(ed25519.NewKeyFromSeed(seed), message)...)
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func checkedConnector(ctx context.Context, tx pgx.Tx, a Actor, id, proof string, action ConnectorAction) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(proof)
	if !ValidID(id) || len(proof) > 128 || err != nil || len(raw) != 8+ed25519.SignatureSize {
		return "", LocalSourceUnavailable()
	}
	stamp := int64(binary.BigEndian.Uint64(raw[:8]))
	var project, input, kind string
	var pub, dir, token []byte
	var expires time.Time
	// Do not treat a caller-provided Git repository_ref as an identity grant.
	err = tx.QueryRow(ctx, `SELECT p.id,c.input_id,c.input_kind,c.public_key,c.directory_hash,c.token_hash,least(i.expires_at,k.expires_at)
 FROM connector_identities c JOIN projects p ON (p.tenant_id,p.id)=(c.tenant_id,c.project_id)
 JOIN project_identities i ON (i.tenant_id,i.project_id,i.id)=(c.tenant_id,c.project_id,c.identity_id)
 JOIN tenant_memberships m ON (m.tenant_id,m.user_id,m.version)=(c.tenant_id,c.user_id,c.membership_version)
 JOIN api_keys k ON (k.tenant_id,k.user_id,k.id)=(c.tenant_id,c.user_id,c.key_id)
 JOIN project_revision_manifests r ON (r.tenant_id,r.project_id,r.id)=(p.tenant_id,p.id,p.current_revision_id)
 WHERE c.tenant_id=$1 AND c.user_id=$2 AND c.key_id=$3 AND c.connector_id=$4
 AND p.state='active' AND i.kind='local_connector' AND i.revoked_at IS NULL AND i.expires_at>clock_timestamp()
 AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp() AND m.revoked_at IS NULL AND m.role IN ('member','admin')
 AND (c.project_grant='admin' AND m.role='admin' OR c.project_grant='owner' AND p.owner_id=$2
 OR EXISTS(SELECT 1 FROM project_members x WHERE x.tenant_id=$1 AND x.project_id=p.id AND x.user_id=$2 AND x.role='editor' AND x.secret_grant_id::text=c.project_grant))
 AND EXISTS(SELECT 1 FROM jsonb_array_elements(r.items) f WHERE f->>'source_type'=c.input_kind AND coalesce(f->>'project_source_id',f->>'project_repository_id')=c.input_id)
 FOR SHARE OF i`, a.TenantID, a.UserID, a.KeyID, id).Scan(&project, &input, &kind, &pub, &dir, &token, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", LocalSourceUnavailable()
	}
	if err != nil {
		return "", err
	}
	now := time.Now()
	message, err := action.message(id, stamp, dir, token)
	if err != nil || stamp < now.Unix()-60 || stamp > now.Unix()+5 || !expires.After(now) || !acceptableSigningKey(pub) || !ed25519.Verify(pub, message, raw[8:]) {
		return "", LocalSourceUnavailable()
	}
	if action.Project != "" && project != action.Project || action.Sync != nil && (kind != "directory" || action.Sync.SourceID != input || action.Sync.SourceType != kind) {
		return "", LocalSourceUnavailable()
	}
	return project, nil
}
