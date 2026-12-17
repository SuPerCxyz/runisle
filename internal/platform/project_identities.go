package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type projectIdentity struct {
	ID           string               `json:"identity_id"`
	ProjectID    string               `json:"project_id"`
	Kind         string               `json:"kind"`
	Issuer       string               `json:"issuer"`
	Fingerprint  string               `json:"credential_free_fingerprint"`
	Verification identityVerification `json:"verification"`
	Version      int                  `json:"version"`
}

type identityVerification struct {
	State      string    `json:"state"`
	Method     string    `json:"method"`
	VerifiedAt time.Time `json:"verified_at"`
	ProofRef   string    `json:"proof_ref"`
}

const projectIdentityJSON = `jsonb_build_object(
	'identity_id',i.id,'project_id',i.project_id,'kind',i.kind,'issuer',i.issuer_namespace,
	'credential_free_fingerprint','sha256:'||encode(i.identity_key_hash,'hex'),'version',i.version,
	'verification',jsonb_build_object('state',CASE WHEN i.revoked_at IS NOT NULL THEN 'revoked'
		WHEN i.expires_at<=now() THEN 'unverified' ELSE 'verified' END,'method',i.issuer_instance,
		'verified_at',i.verified_at,'proof_ref',i.evidence_ref))`

func (s *Service) ProjectIdentityAction(ctx context.Context, cmd Command, _ string, fields map[string]any) (any, error) {
	input := environmentArgs(fields)
	hint, err := environmentDecode[IdentityHint](input, "identity")
	if err != nil {
		return nil, err
	}
	return s.bindProjectIdentity(ctx, cmd, input.text("project_id"), input.num("expected_version", -1), hint)
}

func (s *Service) bindProjectIdentity(ctx context.Context, cmd Command, project string, version int, hint IdentityHint) (projectIdentity, error) {
	fingerprint, hashOK := strings.CutPrefix(hint.Fingerprint, "sha256:")
	if !ValidID(project) || version < 1 || !ValidID(hint.ProofRef) || !validName(hint.Issuer, 256) ||
		!hashOK || !digestPattern.MatchString(fingerprint) {
		return projectIdentity{}, Invalid("A project version and an identity backed by a registered proof are required.")
	}
	if hint.Kind == "external_application" || hint.Kind == "test_suite" && hint.Issuer != "runisle" {
		return s.bindIssuedIdentity(ctx, cmd, project, version, hint)
	}
	return mutate(ctx, s, cmd, "project.identity.bind", []any{project, version, hint}, func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (projectIdentity, error) {
		var current int
		var state string
		if err := tx.QueryRow(ctx, `SELECT version,state FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, project).
			Scan(&current, &state); err != nil {
			return projectIdentity{}, visibleError(err)
		}
		if version != current {
			return projectIdentity{}, StaleVersion()
		}
		if state != "active" {
			return projectIdentity{}, conflicts("INVALID_STATE", "An identity can only be bound to an active project.")
		}
		method, digest, err := verifiedProjectIdentity(ctx, tx, actor, project, hint)
		if err != nil {
			return projectIdentity{}, err
		}
		if hex.EncodeToString(digest[:]) != fingerprint {
			return projectIdentity{}, conflicts("IDENTITY_UNVERIFIED", "The fingerprint does not match the registered proof.")
		}
		var identity projectIdentity
		err = tx.QueryRow(ctx, `SELECT `+projectIdentityJSON+` FROM project_identities i
			WHERE i.tenant_id=$1 AND i.project_id=$2 AND i.kind=$3 AND i.issuer_namespace=$4 AND i.issuer_instance=$5
			AND i.identity_key_hash=$6 AND (i.revoked_at IS NULL OR i.evidence_ref=$7)
			ORDER BY (i.revoked_at IS NULL) DESC,i.verified_at DESC LIMIT 1`, actor.TenantID, project, hint.Kind, hint.Issuer,
			method, digest[:], hint.ProofRef).Scan(&identity)
		if err == nil {
			if identity.Verification.State != "verified" {
				return projectIdentity{}, conflicts("IDENTITY_REVOKED", "This proof is no longer active. Provide a newly verified proof.")
			}
			if identity.Verification.ProofRef != hint.ProofRef {
				return projectIdentity{}, conflicts("BINDING_CONFLICT", "This identity is already bound using another proof.")
			}
			return identity, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return projectIdentity{}, err
		}
		err = tx.QueryRow(ctx, `INSERT INTO project_identities AS i(tenant_id,project_id,id,kind,issuer_namespace,issuer_instance,identity_key_hash,evidence_ref)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+projectIdentityJSON, actor.TenantID, project, NewID("identity"), hint.Kind,
			hint.Issuer, method, digest[:], hint.ProofRef).Scan(&identity)
		if err != nil {
			return projectIdentity{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE projects SET version=version+1,updated_at=now() WHERE tenant_id=$1 AND id=$2`, actor.TenantID, project); err != nil {
			return projectIdentity{}, err
		}
		return identity, record(ctx, tx, cmd, &project, nil, "project.identity.bind", identity.ID, "verified")
	})
}

func verifiedProjectIdentity(ctx context.Context, query queryRow, actor Actor, project string, hint IdentityHint) (string, [32]byte, error) {
	var method, key string
	var err error
	switch hint.Kind {
	case "platform_manifest", "test_suite":
		if hint.Issuer != "runisle" {
			return "", [32]byte{}, NotFound()
		}
		if hint.Kind == "platform_manifest" {
			method = "registry"
			err = query.QueryRow(ctx, `SELECT id FROM project_revision_manifests WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
				actor.TenantID, project, hint.ProofRef).Scan(&key)
		} else {
			method = "suite_registry"
			err = query.QueryRow(ctx, `SELECT suite_id FROM test_suite_revisions WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
				actor.TenantID, project, hint.ProofRef).Scan(&key)
		}
	case "git_repository":
		method = "repository_registry"
		var identity RepositoryIdentity
		err = query.QueryRow(ctx, `SELECT provider_instance_id,provider_repo_id FROM project_repositories
			WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND provider_instance_id=$4 AND identity_verified_at IS NOT NULL
			AND provider_repo_id IS NOT NULL`, actor.TenantID, project, hint.ProofRef, hint.Issuer).
			Scan(&identity.ProviderInstanceID, &identity.ProviderID)
		key = identity.canonical()
	case "local_connector":
		return "", [32]byte{}, Unsupported("This identity kind requires a configured trusted issuer.")
	default:
		return "", [32]byte{}, Invalid("Unknown project identity kind.")
	}
	if err != nil {
		return "", [32]byte{}, visibleError(err)
	}
	return method, sha256.Sum256([]byte(key)), nil
}
