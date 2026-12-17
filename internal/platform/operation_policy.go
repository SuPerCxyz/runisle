package platform

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// A policy grant is stored server-side. Its public ID is useful for revocation,
// never for authentication. Each action supplies its own canonical effect.
type PolicyGrant struct {
	ID        string    `json:"grant_id"`
	ExpiresAt time.Time `json:"expires_at"`
	Digest    string    `json:"request_digest"`
}

type policyBinding struct {
	action, scope, project string
	version                int
	digest                 string
}

func bindPolicy(actor Actor, action, scope, project string, version int, effect any) (policyBinding, error) {
	digest, err := contentDigest([]any{actor.TenantID, actor.UserID, actor.KeyID, action, scope, project, version, effect})
	return policyBinding{action, scope, project, version, digest}, err
}

func (b policyBinding) args(actor Actor) []any {
	return []any{actor.TenantID, actor.UserID, actor.KeyID, b.project, b.action, b.scope, b.version, b.digest}
}

const matchingPolicy = `g.tenant_id=$1 AND g.user_id=$2 AND g.key_id=$3 AND g.project_id=$4
 AND g.action=$5 AND g.scope=$6 AND g.expected_version=$7 AND g.request_digest=$8
 AND g.revoked_at IS NULL AND g.expires_at>clock_timestamp()
 AND EXISTS (SELECT 1 FROM tenant_memberships m WHERE m.tenant_id=g.tenant_id
 AND m.user_id=g.user_id AND m.version=g.membership_version AND m.revoked_at IS NULL)
 AND EXISTS (SELECT 1 FROM api_keys k WHERE k.tenant_id=g.tenant_id AND k.id=g.key_id AND k.user_id=g.user_id
 AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp())`

func (b policyBinding) pending(ctx context.Context, tx pgx.Tx, actor Actor) (*PolicyGrant, error) {
	var g PolicyGrant
	err := tx.QueryRow(ctx, `SELECT g.id,g.expires_at,g.request_digest FROM operation_policy_grants g WHERE `+matchingPolicy+
		` AND g.used_at IS NULL`, b.args(actor)...).Scan(&g.ID, &g.ExpiresAt, &g.Digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &g, err
}

// The caller must serialize mutations on the target and verify approval permissions.
func (b policyBinding) issue(ctx context.Context, tx pgx.Tx, actor Actor) (PolicyGrant, error) {
	var g PolicyGrant
	args := b.args(actor)
	_, err := tx.Exec(ctx, `UPDATE operation_policy_grants SET revoked_at=clock_timestamp()
 WHERE tenant_id=$1 AND user_id=$2 AND key_id=$3 AND project_id=$4 AND action=$5 AND scope=$6
 AND used_at IS NULL AND revoked_at IS NULL`, args[:6]...)
	if err != nil {
		return g, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO operation_policy_grants(tenant_id,user_id,key_id,project_id,action,scope,expected_version,request_digest,id,membership_version,expires_at)
 SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,m.version,least(clock_timestamp()+interval '5 minutes',k.expires_at)
 FROM tenant_memberships m JOIN api_keys k USING (tenant_id,user_id)
 WHERE m.tenant_id=$1 AND m.user_id=$2 AND k.id=$3 AND m.revoked_at IS NULL AND k.revoked_at IS NULL
 AND k.expires_at>clock_timestamp() RETURNING id,expires_at,request_digest`, append(args, NewID("grant"))...).Scan(&g.ID, &g.ExpiresAt, &g.Digest)
	if errors.Is(err, pgx.ErrNoRows) {
		err = Unauthorized()
	}
	return g, err
}

func (b policyBinding) consume(ctx context.Context, tx pgx.Tx, actor Actor, operation string) error {
	tag, err := tx.Exec(ctx, `UPDATE operation_policy_grants g SET used_at=clock_timestamp(),operation_id=$9
 WHERE `+matchingPolicy+` AND g.used_at IS NULL`, append(b.args(actor), operation)...)
	if err == nil && tag.RowsAffected() != 1 {
		return Forbidden()
	}
	return err
}

func (b policyBinding) checkDispatch(ctx context.Context, tx pgx.Tx, actor Actor, operation string) error {
	var found bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM operation_policy_grants g WHERE `+matchingPolicy+
		` AND g.used_at IS NOT NULL AND g.operation_id=$9)`, append(b.args(actor), operation)...).Scan(&found)
	if err == nil && !found {
		return Forbidden()
	}
	return err
}
