package platform

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

const (
	OutboundPolicyPublicID  = "outpol_public"
	OutboundPolicyOfflineID = "outpol_offline"
	OutboundScopeShared     = "shared"
	OutboundScopePersonal   = "personal"
)

type OutboundConfig struct {
	OutboundPolicyID string                 `json:"outbound_policy_id"`
	Name             string                 `json:"name"`
	Description      string                 `json:"description"`
	Outbound         runtime.OutboundPolicy `json:"outbound"`
	Scope            string                 `json:"scope"`
	BuiltIn          bool                   `json:"built_in"`
	OwnerID          string                 `json:"owner_id"`
	Version          int                    `json:"version"`
	ReferenceCount   int                    `json:"reference_count"`
	CreatedAt        time.Time              `json:"created_at"`
	UpdatedAt        time.Time              `json:"updated_at"`
}

type OutboundConfigInput struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Outbound    runtime.OutboundPolicy `json:"outbound"`
}

type OutboundPolicyPage struct {
	Items      []OutboundConfig `json:"items"`
	NextCursor *string          `json:"next_cursor"`
}

type OutboundPolicyDeletion struct {
	OutboundPolicyID string `json:"outbound_policy_id"`
	Deleted          bool   `json:"deleted"`
}

func builtinOutboundPolicy(id string, now time.Time) (OutboundConfig, bool) {
	switch id {
	case OutboundPolicyPublicID:
		return OutboundConfig{
			OutboundPolicyID: id,
			Name:             "公网全放行",
			Description:      "允许访问公网 IPv4，仍受平台安全边界与项目上限约束。",
			Outbound:         defaultOutboundPolicy(),
			Scope:            OutboundScopeShared,
			BuiltIn:          true,
			Version:          1,
			CreatedAt:        now,
			UpdatedAt:        now,
		}, true
	case OutboundPolicyOfflineID:
		return OutboundConfig{
			OutboundPolicyID: id,
			Name:             "断网",
			Description:      "禁止全部业务出站。",
			Outbound:         offlinePolicy(),
			Scope:            OutboundScopeShared,
			BuiltIn:          true,
			Version:          1,
			CreatedAt:        now,
			UpdatedAt:        now,
		}, true
	default:
		return OutboundConfig{}, false
	}
}

func validateOutboundConfigInput(in *OutboundConfigInput) error {
	if !validName(in.Name, 128) {
		return Invalid("A non-empty outbound policy name of at most 128 characters is required.")
	}
	if utf8.RuneCountInString(in.Description) > 1024 || strings.ContainsRune(in.Description, 0) {
		return Invalid("The outbound policy description must be at most 1024 characters.")
	}
	return validateOutbound(&in.Outbound)
}

func DecodeOutboundConfigInput(fields map[string]any) (OutboundConfigInput, error) {
	var in OutboundConfigInput
	data, err := json.Marshal(fields)
	if err != nil || json.Unmarshal(data, &in) != nil {
		return in, Invalid("Invalid outbound policy.")
	}
	return in, nil
}

const outboundPolicyColumns = `id,scope,COALESCE(owner_id,''),built_in,name,description,version,policy,created_at,updated_at`

func scanOutboundPolicy(row pgx.Row) (OutboundConfig, error) {
	var c OutboundConfig
	err := row.Scan(&c.OutboundPolicyID, &c.Scope, &c.OwnerID, &c.BuiltIn, &c.Name, &c.Description,
		&c.Version, &c.Outbound, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

func readOutboundPolicyRecord(ctx context.Context, q queryRow, tenant, id string, lock string, now time.Time) (OutboundConfig, error) {
	if !ValidID(id) {
		return OutboundConfig{}, Invalid("Invalid outbound policy ID.")
	}
	statement := `SELECT ` + outboundPolicyColumns + ` FROM outbound_policies WHERE tenant_id=$1 AND id=$2`
	if lock != "" {
		statement += lock
	}
	c, err := scanOutboundPolicy(q.QueryRow(ctx, statement, tenant, id))
	if errors.Is(err, pgx.ErrNoRows) {
		if builtin, ok := builtinOutboundPolicy(id, now); ok {
			return builtin, nil
		}
		return OutboundConfig{}, NotFound()
	}
	if err != nil {
		return OutboundConfig{}, err
	}
	return c, nil
}

func outboundPolicyVisible(actor Actor, c OutboundConfig) bool {
	switch actor.Role {
	case "admin":
		return true
	case "viewer":
		return c.Scope == OutboundScopeShared
	default:
		return c.Scope == OutboundScopeShared || c.Scope == OutboundScopePersonal && c.OwnerID == actor.UserID
	}
}

func authorizeOutboundPolicyWrite(actor Actor, c OutboundConfig) error {
	if !outboundPolicyVisible(actor, c) {
		return NotFound()
	}
	if actor.Role == "viewer" {
		return Forbidden()
	}
	if c.BuiltIn {
		if actor.Role != "admin" {
			return Forbidden()
		}
		return nil
	}
	if c.Scope == OutboundScopePersonal {
		if c.OwnerID != actor.UserID {
			return Forbidden()
		}
		return nil
	}
	if actor.Role != "admin" {
		return Forbidden()
	}
	return nil
}

func authorizeOutboundPolicyActor(actor Actor) error {
	if actor.Role != "admin" && actor.Role != "member" {
		return Forbidden()
	}
	return nil
}

func resolveSharedOutboundPolicy(ctx context.Context, q queryRow, tenant, id, lock string, now time.Time) (OutboundConfig, error) {
	c, err := readOutboundPolicyRecord(ctx, q, tenant, id, lock, now)
	if err != nil {
		return OutboundConfig{}, err
	}
	if c.Scope != OutboundScopeShared {
		return OutboundConfig{}, Invalid("A project outbound policy must be shared.")
	}
	return c, nil
}

func resolveSelectableOutboundPolicy(ctx context.Context, q queryRow, actor Actor, id, lock string, now time.Time) (OutboundConfig, error) {
	c, err := readOutboundPolicyRecord(ctx, q, actor.TenantID, id, lock, now)
	if err != nil {
		return OutboundConfig{}, err
	}
	if c.Scope == OutboundScopePersonal && c.OwnerID != actor.UserID {
		return OutboundConfig{}, NotFound()
	}
	return c, nil
}

func outboundReferenceCount(ctx context.Context, q queryRow, tenant, id string) (int, error) {
	var count int
	err := q.QueryRow(ctx, `SELECT
 (SELECT count(*) FROM project_outbound_policies WHERE tenant_id=$1 AND outbound_policy_id=$2) +
 (SELECT count(*) FROM sandbox_guest_settings WHERE tenant_id=$1 AND outbound_policy_id=$2)`, tenant, id).Scan(&count)
	return count, err
}

func outboundReferenceCounts(ctx context.Context, q queryRows, tenant string) (map[string]int, error) {
	rows, err := q.Query(ctx, `SELECT outbound_policy_id,count(*) FROM (
		SELECT outbound_policy_id FROM project_outbound_policies WHERE tenant_id=$1 AND outbound_policy_id IS NOT NULL
		UNION ALL
		SELECT outbound_policy_id FROM sandbox_guest_settings WHERE tenant_id=$1 AND outbound_policy_id IS NOT NULL
	) refs GROUP BY outbound_policy_id`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		counts[id] = count
	}
	return counts, rows.Err()
}

func sortOutboundConfigs(configs []OutboundConfig) {
	sort.Slice(configs, func(i, j int) bool {
		a, b := configs[i], configs[j]
		if a.BuiltIn != b.BuiltIn {
			return a.BuiltIn
		}
		if a.Scope != b.Scope {
			return a.Scope == OutboundScopeShared
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.OutboundPolicyID < b.OutboundPolicyID
	})
}

func (s *Service) ListOutboundPolicies(ctx context.Context, actor Actor) (OutboundPolicyPage, error) {
	page := OutboundPolicyPage{Items: []OutboundConfig{}}
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		rows, err := tx.Query(ctx, `SELECT `+outboundPolicyColumns+` FROM outbound_policies
			WHERE tenant_id=$1 AND ($2::text='admin' OR scope='shared' OR ($2='member' AND scope='personal' AND owner_id=$3))`,
			actor.TenantID, actor.Role, actor.UserID)
		if err != nil {
			return err
		}
		configs := []OutboundConfig{}
		present := map[string]bool{}
		for rows.Next() {
			c, err := scanOutboundPolicy(rows)
			if err != nil {
				rows.Close()
				return err
			}
			configs = append(configs, c)
			present[c.OutboundPolicyID] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, id := range []string{OutboundPolicyPublicID, OutboundPolicyOfflineID} {
			if present[id] {
				continue
			}
			if builtin, ok := builtinOutboundPolicy(id, now); ok {
				configs = append(configs, builtin)
			}
		}
		counts, err := outboundReferenceCounts(ctx, tx, actor.TenantID)
		if err != nil {
			return err
		}
		for i := range configs {
			configs[i].ReferenceCount = counts[configs[i].OutboundPolicyID]
		}
		sortOutboundConfigs(configs)
		page.Items = configs
		return nil
	})
	return page, err
}

func (s *Service) GetOutboundPolicy(ctx context.Context, actor Actor, id string) (OutboundConfig, error) {
	var result OutboundConfig
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		now := time.Now().UTC()
		c, err := readOutboundPolicyRecord(ctx, tx, actor.TenantID, id, "", now)
		if err != nil {
			return err
		}
		if !outboundPolicyVisible(actor, c) {
			return NotFound()
		}
		count, err := outboundReferenceCount(ctx, tx, actor.TenantID, c.OutboundPolicyID)
		if err != nil {
			return err
		}
		c.ReferenceCount = count
		result = c
		return nil
	})
	return result, err
}

func (s *Service) CreateOutboundPolicy(ctx context.Context, cmd Command, in OutboundConfigInput) (OutboundConfig, error) {
	if err := validateOutboundConfigInput(&in); err != nil {
		return OutboundConfig{}, err
	}
	return mutate(ctx, s, cmd, "outbound.policy.create", in, func(_ pgx.Tx, a Actor) error {
		return authorizeOutboundPolicyActor(a)
	}, func(tx pgx.Tx, a Actor) (OutboundConfig, error) {
		scope, owner := OutboundScopePersonal, a.UserID
		if a.Role == "admin" {
			scope, owner = OutboundScopeShared, ""
		}
		id := NewID("outpol")
		var c OutboundConfig
		err := tx.QueryRow(ctx, `INSERT INTO outbound_policies(tenant_id,id,scope,owner_id,built_in,name,description,version,policy)
			VALUES($1,$2,$3,NULLIF($4,''),false,$5,$6,1,$7)
			RETURNING id,created_at,updated_at`, a.TenantID, id, scope, owner, in.Name, in.Description, in.Outbound).
			Scan(&c.OutboundPolicyID, &c.CreatedAt, &c.UpdatedAt)
		if err != nil {
			return OutboundConfig{}, err
		}
		c.Name, c.Description, c.Outbound, c.Scope, c.OwnerID, c.BuiltIn, c.Version = in.Name, in.Description, in.Outbound, scope, owner, false, 1
		if err := audit(ctx, tx, cmd, "outbound.policy.create", id, "created"); err != nil {
			return OutboundConfig{}, err
		}
		return c, nil
	})
}

func (s *Service) UpdateOutboundPolicy(ctx context.Context, cmd Command, id string, in OutboundConfigInput, expectedVersion int) (OutboundConfig, error) {
	if !ValidID(id) {
		return OutboundConfig{}, Invalid("Invalid outbound policy ID.")
	}
	if err := validateOutboundConfigInput(&in); err != nil {
		return OutboundConfig{}, err
	}
	result, err := mutate(ctx, s, cmd, "outbound.policy.update", []any{id, expectedVersion, in}, func(_ pgx.Tx, a Actor) error {
		return authorizeOutboundPolicyActor(a)
	}, func(tx pgx.Tx, a Actor) (OutboundConfig, error) {
		now := time.Now().UTC()
		existing, err := readOutboundPolicyRecord(ctx, tx, a.TenantID, id, " FOR UPDATE", now)
		if err != nil {
			return OutboundConfig{}, err
		}
		if err := authorizeOutboundPolicyWrite(a, existing); err != nil {
			return OutboundConfig{}, err
		}
		if existing.BuiltIn && id == OutboundPolicyOfflineID {
			return OutboundConfig{}, conflicts("OUTBOUND_POLICY_BUILT_IN", "The offline built-in policy cannot be modified.")
		}
		if existing.BuiltIn && id == OutboundPolicyPublicID && in.Outbound.Mode == "disabled" {
			return OutboundConfig{}, Invalid("The public built-in policy cannot be disabled.")
		}
		if existing.Version != expectedVersion {
			return OutboundConfig{}, StaleVersion()
		}
		var c OutboundConfig
		err = tx.QueryRow(ctx, `INSERT INTO outbound_policies(tenant_id,id,scope,owner_id,built_in,name,description,version,policy)
			VALUES($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9)
			ON CONFLICT(tenant_id,id) DO UPDATE SET name=excluded.name,description=excluded.description,policy=excluded.policy,
				version=excluded.version,updated_at=clock_timestamp()
			WHERE outbound_policies.version=$10 AND outbound_policies.built_in=excluded.built_in
			RETURNING `+outboundPolicyColumns,
			a.TenantID, id, existing.Scope, existing.OwnerID, existing.BuiltIn, in.Name, in.Description, expectedVersion+1, in.Outbound, expectedVersion).Scan(
			&c.OutboundPolicyID, &c.Scope, &c.OwnerID, &c.BuiltIn, &c.Name, &c.Description,
			&c.Version, &c.Outbound, &c.CreatedAt, &c.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return OutboundConfig{}, StaleVersion()
		}
		if err != nil {
			return OutboundConfig{}, err
		}
		count, err := outboundReferenceCount(ctx, tx, a.TenantID, c.OutboundPolicyID)
		if err != nil {
			return OutboundConfig{}, err
		}
		c.ReferenceCount = count
		if err := audit(ctx, tx, cmd, "outbound.policy.update", id, "updated"); err != nil {
			return OutboundConfig{}, err
		}
		defaultProjectRef := id == OutboundPolicyPublicID
		_, err = tx.Exec(ctx, `UPDATE sandbox_guest_settings g
			SET generation=nextval('guest_config_generation'),version=g.version+1,applied_state='pending'
			WHERE g.tenant_id=$1 AND (
				g.outbound_policy_id=$2
				OR EXISTS (SELECT 1 FROM project_outbound_policies p WHERE p.tenant_id=g.tenant_id AND p.project_id=g.project_id AND p.outbound_policy_id=$2)
				OR ($3 AND NOT EXISTS (SELECT 1 FROM project_outbound_policies p WHERE p.tenant_id=g.tenant_id AND p.project_id=g.project_id))
			) AND (g.nic_enabled OR g.policy->>'mode'<>'disabled' OR (g.outbound_policy_id IS NOT NULL AND g.outbound_policy_id<>'outpol_offline'))`,
			a.TenantID, id, defaultProjectRef)
		if err != nil {
			return OutboundConfig{}, err
		}
		return c, nil
	})
	if err != nil {
		return OutboundConfig{}, err
	}
	s.syncGuestPolicies(ctx, cmd.Actor.TenantID, "", "")
	return result, nil
}

func (s *Service) DeleteOutboundPolicy(ctx context.Context, cmd Command, id string, expectedVersion int) (OutboundPolicyDeletion, error) {
	if !ValidID(id) {
		return OutboundPolicyDeletion{}, Invalid("Invalid outbound policy ID.")
	}
	return mutate(ctx, s, cmd, "outbound.policy.delete", []any{id, expectedVersion}, func(_ pgx.Tx, a Actor) error {
		return authorizeOutboundPolicyActor(a)
	}, func(tx pgx.Tx, a Actor) (OutboundPolicyDeletion, error) {
		now := time.Now().UTC()
		existing, err := readOutboundPolicyRecord(ctx, tx, a.TenantID, id, " FOR UPDATE", now)
		if err != nil {
			return OutboundPolicyDeletion{}, err
		}
		if err := authorizeOutboundPolicyWrite(a, existing); err != nil {
			return OutboundPolicyDeletion{}, err
		}
		if existing.BuiltIn {
			return OutboundPolicyDeletion{}, conflicts("OUTBOUND_POLICY_BUILT_IN", "Built-in outbound policies cannot be deleted.")
		}
		if existing.Version != expectedVersion {
			return OutboundPolicyDeletion{}, StaleVersion()
		}
		count, err := outboundReferenceCount(ctx, tx, a.TenantID, id)
		if err != nil {
			return OutboundPolicyDeletion{}, err
		}
		if count > 0 {
			return OutboundPolicyDeletion{}, conflicts("OUTBOUND_POLICY_IN_USE", "The outbound policy is still referenced.")
		}
		tag, err := tx.Exec(ctx, `DELETE FROM outbound_policies WHERE tenant_id=$1 AND id=$2 AND NOT built_in`, a.TenantID, id)
		if err != nil {
			return OutboundPolicyDeletion{}, err
		}
		if tag.RowsAffected() != 1 {
			return OutboundPolicyDeletion{}, StaleVersion()
		}
		if err := audit(ctx, tx, cmd, "outbound.policy.delete", id, "deleted"); err != nil {
			return OutboundPolicyDeletion{}, err
		}
		return OutboundPolicyDeletion{OutboundPolicyID: id, Deleted: true}, nil
	})
}
