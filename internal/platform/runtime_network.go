package platform

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const isolated = "isolated"

type NetworkPolicy struct {
	ID         string    `json:"network_policy_id"`
	Mode       string    `json:"mode"`
	Generation int       `json:"applied_generation"`
	Observed   time.Time `json:"observed_at"`
}

type ExposePort struct {
	Port     int    `json:"guest_port"`
	Protocol string `json:"protocol"`
	Access   string `json:"access"`
	TTL      int    `json:"ttl_seconds,omitempty"`
	Version  *int   `json:"expected_version,omitempty"`
}

type PortMapping struct {
	ID       string    `json:"mapping_id"`
	Port     int       `json:"guest_port"`
	Protocol string    `json:"protocol"`
	Access   string    `json:"access"`
	URI      string    `json:"preview_uri"`
	Expires  time.Time `json:"expires_at"`
}

type PortPage struct {
	Items  []PortMapping `json:"items"`
	Cursor *string       `json:"next_cursor"`
}

func (*Service) ConfigurePreview(string, string) error { return GuestIngressDisabled() }

func (s *Service) HasNetwork(actor Actor, preview bool) bool {
	if preview {
		return false
	}
	return slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(binding RuntimeBinding) bool {
		_, ok := binding.Provider.(runtime.GuestNetwork)
		return ok
	})
}

func (s *Service) networkProvider(actor Actor, b sandboxRecord) (runtime.GuestNetwork, error) {
	if b.ParentTestOperation != nil {
		return nil, conflicts("TEST_RUN_MANAGED", "Use the owning TestRun for this Guest.")
	}
	if err := b.canExecute(); err != nil {
		return nil, err
	}
	provider, err := s.providerFor(actor, b)
	if err != nil {
		return nil, err
	}
	network, ok := provider.(runtime.GuestNetwork)
	if !ok {
		return nil, Unsupported("The runtime cannot verify Guest network isolation.")
	}
	return network, nil
}

func (s *Service) verifyIsolation(ctx context.Context, actor Actor, b sandboxRecord) error {
	provider, err := s.networkProvider(actor, b)
	if err != nil {
		return err
	}
	check, cancel := context.WithDeadline(ctx, minDeadline(b.activityDeadline(), time.Now().Add(4*time.Second)))
	defer cancel()
	if err = provider.VerifyIsolation(check, b.ref()); err != nil {
		return runtimeProblem(err)
	}
	return nil
}

func (s *Service) GetNetwork(ctx context.Context, actor Actor, id string) (NetworkPolicy, error) {
	var policy NetworkPolicy
	b, err := readSandbox(ctx, s.pool, actor, id, false)
	if err != nil {
		return policy, err
	}
	if b.ProviderKind == runtime.NativeKind && b.State == "RUNNING" {
		err = s.pool.QueryRow(ctx, `SELECT CASE WHEN g.applied_state='offline' THEN 'disabled' WHEN g.applied_state='applied' THEN 'restricted' ELSE '' END,
 g.generation,g.attempted_at FROM sandbox_guest_settings g JOIN runtime_sandboxes b ON (b.tenant_id,b.id)=(g.tenant_id,g.sandbox_id)
 WHERE g.tenant_id=$1 AND g.sandbox_id=$2 AND g.nic_enabled AND b.incarnation_id=$3 AND b.desired_state='RUNNING' AND b.state='RUNNING'
 AND g.applied_generation=g.generation AND g.lease_until>clock_timestamp()`, actor.TenantID, id, b.Readiness.IncarnationID).Scan(&policy.Mode, &policy.Generation, &policy.Observed)
		if err == nil && policy.Mode != "" {
			policy.ID = "project-egress"
			return policy, nil
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return NetworkPolicy{}, err
		}
		r, err := readGuestSettings(ctx, s.pool, actor.TenantID, id)
		if err != nil {
			return NetworkPolicy{}, err
		}
		if r.NIC {
			return NetworkPolicy{}, conflicts("GUEST_NETWORK_UNVERIFIED", "Consult the sandbox settings for pending or expired outbound authorization.")
		}
	}
	if err = s.verifyIsolation(ctx, actor, b); err != nil {
		return policy, err
	}
	err = s.pool.QueryRow(ctx, `SELECT network_policy_id,network_generation,clock_timestamp() FROM runtime_sandboxes
        WHERE tenant_id=$1 AND id=$2 AND version=$3 AND incarnation_id=$4 AND ownership_generation=$5
        AND state='RUNNING' AND desired_state='RUNNING' AND guest_agent_ready AND build_verified`,
		actor.TenantID, id, b.Version, b.Readiness.IncarnationID, b.Ownership).Scan(&policy.ID, &policy.Generation, &policy.Observed)
	if errors.Is(err, pgx.ErrNoRows) {
		return policy, StaleVersion()
	}
	policy.Mode = "disabled"
	return policy, err
}

func networkCommand(ctx context.Context, tx pgx.Tx, actor Actor, id string, version *int) (sandboxRecord, error) {
	b, err := readSandbox(ctx, tx, actor, id, true)
	if err == nil && version != nil && b.Version != *version {
		return sandboxRecord{}, StaleVersion()
	}
	return b, err
}

func completedSandboxOperation(ctx context.Context, tx pgx.Tx, cmd Command, b sandboxRecord, kind string) (Operation, error) {
	actor := cmd.Actor
	op, err := scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o(tenant_id,id,user_id,key_id,project_id,resource_id,kind,request_id,payload,status,completed_at)
    VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'succeeded',clock_timestamp()) RETURNING `+operationFields,
		actor.TenantID, NewID("op"), actor.UserID, actor.KeyID, b.ProjectID, b.ID, kind, cmd.RequestID, runtimeOperation{SandboxID: b.ID}))
	if err != nil {
		return Operation{}, err
	}
	return op, record(ctx, tx, cmd, &b.ProjectID, &op.ID, kind, b.ID, "succeeded")
}

// V4 still permits an administrator to re-verify the isolated policy.
func (s *Service) SetNetwork(ctx context.Context, cmd Command, id, policy string, version *int) (Operation, error) {
	if policy == "isolated-preview" {
		return Operation{}, GuestIngressDisabled()
	}
	if policy != isolated {
		return Operation{}, Unsupported("The requested outbound policy is unavailable.")
	}
	return mutate(ctx, s, cmd, "sandbox.network.set", []any{id, policy, version}, func(tx pgx.Tx, actor Actor) error {
		if err := requireAdmin(tx, actor); err != nil {
			return err
		}
		return authorizeSandboxWrite(ctx, tx, actor, id, nil)
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		b, err := networkCommand(ctx, tx, actor, id, version)
		if err != nil {
			return Operation{}, err
		}
		cfg, err := readGuestSettings(ctx, tx, actor.TenantID, id)
		if err != nil {
			return Operation{}, err
		}
		if cfg.NIC {
			return Operation{}, Unsupported("Use sandbox settings to disable managed networking.")
		}
		if err = s.verifyIsolation(ctx, actor, b); err != nil {
			return Operation{}, err
		}
		if _, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET network_policy_id=$3,network_generation=network_generation+1,version=version+1
            WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id, policy); err != nil {
			return Operation{}, err
		}
		return completedSandboxOperation(ctx, tx, cmd, b, "sandbox.network.set")
	})
}

// Reject old calls before consulting an idempotency receipt. A V3 replay
// must never return a live-looking URI or issue a replacement ticket.
func (*Service) ExposePort(context.Context, Command, string, ExposePort) (PortMapping, error) {
	return PortMapping{}, GuestIngressDisabled()
}
func (*Service) ListPorts(context.Context, Actor, string, string, int) (PortPage, error) {
	return PortPage{}, GuestIngressDisabled()
}
func (*Service) RevokePort(context.Context, Command, string, string, *int) (Operation, error) {
	return Operation{}, GuestIngressDisabled()
}
