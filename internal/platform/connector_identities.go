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
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type ConnectorEnrollment struct {
	PublicKey string `json:"public_key"`
	Directory string `json:"directory_fingerprint"`
	Snapshot  string `json:"source_sha256"`
	Input     string `json:"source_id"`
	Revision  string `json:"project_revision_manifest_id"`
	Signature string `json:"signature"`
}

type ConnectorBinding struct {
	ID       string    `json:"connector_instance_id"`
	Project  string    `json:"project_id"`
	Identity string    `json:"identity_id"`
	Input    string    `json:"source_id"`
	Kind     string    `json:"source_type"`
	Expires  time.Time `json:"expires_at"`
}

type ConnectorReceipt struct {
	ConnectorBinding
	// Never serialize this field into a mutation receipt.
	Token string `json:"-"`
}

func (v ConnectorEnrollment) SigningPayload(project string, version int, key string) []byte {
	v.Signature = ""
	body, _ := json.Marshal([]any{"runisle.connector.register/v1", project, version, key, v})
	return body
}

func (s *Service) RegisterConnector(ctx context.Context, cmd Command, project string, version int, input ConnectorEnrollment) (ConnectorReceipt, error) {
	pub, err := base64.RawURLEncoding.DecodeString(input.PublicKey)
	signature, signatureErr := base64.RawURLEncoding.DecodeString(input.Signature)
	if err != nil || signatureErr != nil || !acceptableSigningKey(pub) || !ValidID(project) || !ValidID(input.Input) || !ValidID(input.Revision) || version < 1 || !digestPattern.MatchString(input.Directory) || !digestPattern.MatchString(input.Snapshot) ||
		!ed25519.Verify(pub, input.SigningPayload(project, version, cmd.Key), signature) {
		return ConnectorReceipt{}, Invalid("A signed registration for one project source is required.")
	}
	var token string
	value, err := mutate(ctx, s, cmd, "connector.register", []any{project, version, input}, func(tx pgx.Tx, a Actor) error {
		return authorizeProjectWrite(ctx, tx, a, project)
	}, func(tx pgx.Tx, a Actor) (ConnectorBinding, error) {
		var expires time.Time
		var membership int
		var grant string
		err := tx.QueryRow(ctx, `SELECT k.expires_at,m.version,CASE WHEN m.role='admin' THEN 'admin' WHEN p.owner_id=$2 THEN 'owner' ELSE x.secret_grant_id::text END
 FROM projects p JOIN tenant_memberships m ON m.tenant_id=p.tenant_id AND m.user_id=$2
 JOIN api_keys k ON (k.tenant_id,k.user_id,k.id)=(m.tenant_id,m.user_id,$3)
 LEFT JOIN project_members x ON (x.tenant_id,x.project_id,x.user_id)=(p.tenant_id,p.id,m.user_id)
 WHERE p.tenant_id=$1 AND p.id=$4 AND p.version=$5 AND p.state='active' AND p.current_revision_id=$6
 AND k.expires_at>clock_timestamp()`, a.TenantID, a.UserID, a.KeyID, project, version, input.Revision).Scan(&expires, &membership, &grant)
		if errors.Is(err, pgx.ErrNoRows) {
			return ConnectorBinding{}, StaleVersion()
		}
		if err != nil {
			return ConnectorBinding{}, err
		}
		rev, err := readRevision(ctx, tx, a.TenantID, project, input.Revision)
		if err != nil {
			return ConnectorBinding{}, err
		}
		v := ConnectorBinding{ID: NewID("connector"), Identity: NewID("identity"), Project: project, Input: input.Input, Expires: expires}
		var source RevisionItem
		for _, item := range rev.Items {
			if item.InputID() == input.Input {
				v.Kind = item.SourceType
				source = item
				break
			}
		}
		if v.Kind != "directory" && v.Kind != "git" {
			return ConnectorBinding{}, Invalid("Choose a current directory or Git repository source.")
		}
		if v.Kind == "git" {
			var id string
			if err := tx.QueryRow(ctx, `SELECT id FROM project_repositories WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND creator_id=$4`, a.TenantID, project, v.Input, a.UserID).Scan(&id); err != nil {
				return ConnectorBinding{}, visibleError(err)
			}
		}
		var digest string
		if source.SourceType == "git" {
			revision, err := readGitRepositoryRevision(ctx, tx, a.TenantID, project, source)
			if err != nil {
				return ConnectorBinding{}, err
			}
			digest, err = ConnectorSourceDigest(revision.Archive)
			if err != nil {
				return ConnectorBinding{}, err
			}
		} else {
			files, err := loadSourceFiles(ctx, tx, a.TenantID, project, source.SourceID, source.RevisionID)
			if err != nil {
				return ConnectorBinding{}, err
			}
			digest, err = ConnectorSourceDigest(GitArchiveManifest{Files: files})
			if err != nil {
				return ConnectorBinding{}, err
			}
		}
		if input.Snapshot != digest {
			return ConnectorBinding{}, conflicts("SYNC_CONFLICT", "Synchronize and inspect the exact source before registering it.")
		}
		// The public fingerprint identifies the key. It can never authenticate a request.
		fingerprint := sha256.Sum256(pub)
		dir, _ := hex.DecodeString(input.Directory)
		token = rand.Text() + rand.Text()
		hash := sha256.Sum256([]byte(token))
		registered, err := tx.Exec(ctx, `INSERT INTO project_identities(tenant_id,project_id,id,kind,issuer_namespace,issuer_instance,identity_key_hash,evidence_ref,expires_at)
 VALUES ($1,$2,$3,'local_connector','runisle','connector_signature',$4,$5,$6) ON CONFLICT DO NOTHING`, a.TenantID, project, v.Identity, fingerprint[:], v.ID, v.Expires)
		if err != nil {
			return ConnectorBinding{}, err
		}
		if registered.RowsAffected() != 1 {
			return ConnectorBinding{}, conflicts("BINDING_CONFLICT", "This registration key has already been used.")
		}
		tag, err := tx.Exec(ctx, `INSERT INTO connector_identities(tenant_id,project_id,identity_id,connector_id,user_id,key_id,membership_version,project_grant,input_id,input_kind,directory_hash,public_key,token_hash)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) ON CONFLICT DO NOTHING`, a.TenantID, project, v.Identity, v.ID, a.UserID, a.KeyID, membership, grant, v.Input, v.Kind, dir, pub, hash[:])
		if err != nil {
			return ConnectorBinding{}, err
		}
		if tag.RowsAffected() != 1 {
			return ConnectorBinding{}, conflicts("IDENTITY_REVOKED", "Generate a fresh key for a new Connector registration.")
		}
		if _, err = tx.Exec(ctx, `UPDATE projects SET version=version+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`, a.TenantID, project); err != nil {
			return ConnectorBinding{}, err
		}
		return v, record(ctx, tx, cmd, &project, nil, "connector.register", v.ID, "verified")
	})
	if err != nil {
		return ConnectorReceipt{}, err
	}
	if token == "" {
		return ConnectorReceipt{}, conflicts("CREDENTIAL_ALREADY_ISSUED", "The credential cannot be read again. Revoke the old binding and register a new Connector.")
	}
	return ConnectorReceipt{ConnectorBinding: value, Token: token}, nil
}

func LocalSourceUnavailable() *Error {
	return &Error{Code: "LOCAL_SOURCE_UNAVAILABLE", Message: "A registered local Connector and current authorization are required. A server cannot read a client path.", Status: http.StatusUnprocessableEntity}
}

// Remote clients sometimes supply a workstation path in place of a
// registered identity. Refuse this before returning a generic schema error.
func ClientPathSubmitted(operation string, data any) bool {
	switch operation {
	case "project_resolve", "session_open", "repository_probe":
	default:
		return false
	}
	fields, _ := data.(map[string]any)
	hints, _ := fields["hints"].(map[string]any)
	for _, fields := range []map[string]any{fields, hints} {
		for _, name := range []string{"path", "local_path"} {
			if value, ok := fields[name].(string); ok && isLocalSource(value) {
				return true
			}
		}
	}
	return false
}

func isLocalSource(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	return filepath.IsAbs(s) || strings.HasPrefix(s, "file:") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") || strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "\\") || len(s) > 2 && s[1] == ':' && (s[2] == '/' || s[2] == '\\')
}

// Match source bytes, Git HEAD, branch and staging state independently of
// transport-specific pack order, compression and chunk boundaries.
func ConnectorSourceDigest(v GitArchiveManifest) (string, error) {
	v.PackDigest, v.PackSize = "", 0
	if len(v.Index) == 0 {
		v.Index = nil
	}
	if len(v.Files) == 0 {
		v.Files = nil
	}
	v.Files = append([]File(nil), v.Files...)
	for i := range v.Files {
		v.Files[i].Chunks = nil
	}
	return contentDigest(v)
}
