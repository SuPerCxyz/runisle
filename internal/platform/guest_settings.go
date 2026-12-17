package platform

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

type ProjectOutbound struct {
	ProjectOutboundInput
	Version   int  `json:"version"`
	CanManage bool `json:"can_manage"`
	Affected  int  `json:"affected_count"`
	Pending   int  `json:"pending_count"`
}
type SandboxSettings struct {
	BlocksSnapshots         bool                   `json:"blocks_snapshots"`
	IsOwner                 bool                   `json:"is_owner"`
	Inherit                 bool                   `json:"inherit_personal"`
	Variables               []VariableInfo         `json:"variables"`
	SkipFiles               []string               `json:"exclude_files"`
	SkipVariables           []string               `json:"exclude_variables"`
	PersonalVersion         int                    `json:"personal_version"`
	AppliedPersonalVersion  int                    `json:"applied_personal_version"`
	Version                 int                    `json:"version"`
	Supported               bool                   `json:"supported"`
	Enabled                 bool                   `json:"enabled"`
	CanManage               bool                   `json:"can_manage"`
	CanEditFiles            bool                   `json:"can_edit_files"`
	CanEditNetwork          bool                   `json:"can_edit_network"`
	NIC                     bool                   `json:"nic_enabled"`
	Applied                 string                 `json:"applied_state"`
	Files                   []HomeFileInfo         `json:"home_files"`
	Outbound                runtime.OutboundPolicy `json:"outbound"`
	OutboundPolicyID        string                 `json:"outbound_policy_id,omitempty"`
	ProjectPolicy           runtime.OutboundPolicy `json:"project_outbound"`
	ProjectOutboundPolicyID string                 `json:"project_outbound_policy_id,omitempty"`
}
type guestSettingsRow struct {
	Version          int
	Generation       int64
	Files            []runtime.HomeFile
	LastFiles        map[string]string
	Policy           runtime.OutboundPolicy
	OutboundPolicyID string
	NIC              bool
	Applied          string
	Lease            *time.Time
	ConfiguredBy     string
}

func readProjectOutbound(ctx context.Context, q queryRow, tenant, project string) (ProjectOutbound, error) {
	now := time.Now().UTC()
	p := ProjectOutbound{ProjectOutboundInput: ProjectOutboundInput{Enabled: true, OutboundPolicyID: OutboundPolicyPublicID}}
	var policyID string
	err := q.QueryRow(ctx, `SELECT version,enabled,policy,COALESCE(outbound_policy_id,'') FROM project_outbound_policies WHERE tenant_id=$1 AND project_id=$2`, tenant, project).
		Scan(&p.Version, &p.Enabled, &p.Outbound, &policyID)
	if errors.Is(err, pgx.ErrNoRows) {
		p.Version, p.Enabled, p.OutboundPolicyID = 0, true, OutboundPolicyPublicID
		cfg, resolveErr := readOutboundPolicyRecord(ctx, q, tenant, OutboundPolicyPublicID, "", now)
		if resolveErr != nil {
			return p, resolveErr
		}
		p.Outbound = cfg.Outbound
		return p, nil
	}
	if err != nil {
		return p, err
	}
	p.OutboundPolicyID = policyID
	if p.OutboundPolicyID != "" {
		cfg, resolveErr := readOutboundPolicyRecord(ctx, q, tenant, p.OutboundPolicyID, "", now)
		if resolveErr != nil {
			return p, resolveErr
		}
		p.Outbound = cfg.Outbound
	}
	return p, nil
}
func (s *Service) ProjectOutbound(ctx context.Context, a Actor, id string) (ProjectOutbound, error) {
	var p ProjectOutbound
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		if err := authorizeProject(ctx, tx, a, id, " FOR SHARE OF p"); err != nil {
			return err
		}
		var err error
		p, err = readProjectOutbound(ctx, tx, a.TenantID, id)
		if err != nil {
			return err
		}
		p.CanManage = a.Role == "admin"
		if !p.CanManage {
			return nil
		}
		return tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE b.state='RUNNING' AND g.nic_enabled AND (g.applied_generation IS DISTINCT FROM g.generation OR g.applied_state='failed' OR g.lease_until<=clock_timestamp())) FROM sandbox_guest_settings g JOIN runtime_sandboxes b ON (b.tenant_id,b.id)=(g.tenant_id,g.sandbox_id)
   WHERE g.tenant_id=$1 AND g.project_id=$2 AND b.state<>'DELETED' AND (g.nic_enabled OR g.policy->>'mode'<>'disabled' OR (g.outbound_policy_id IS NOT NULL AND g.outbound_policy_id<>'outpol_offline'))`, a.TenantID, id).Scan(&p.Affected, &p.Pending)
	})
	return p, err
}
func (s *Service) SetProjectOutbound(ctx context.Context, cmd Command, id string, in ProjectOutboundInput, version int) (ProjectOutbound, error) {
	if in.OutboundPolicyID != "" && in.inlineOutboundProvided() {
		return ProjectOutbound{}, Invalid("Specify either outbound_policy_id or outbound.")
	}
	if in.OutboundPolicyID != "" {
		if !ValidID(in.OutboundPolicyID) {
			return ProjectOutbound{}, Invalid("Invalid outbound policy ID.")
		}
	} else {
		if err := validateOutbound(&in.Outbound); err != nil {
			return ProjectOutbound{}, err
		}
		if in.Enabled && in.Outbound.Mode == "disabled" {
			return ProjectOutbound{}, Invalid("Disabled outbound cannot be enabled.")
		}
	}
	_, err := mutate(ctx, s, cmd, "project.outbound.set", []any{id, version, in}, func(tx pgx.Tx, a Actor) error {
		if err := requireAdmin(tx, a); err != nil {
			return err
		}
		return authorizeProjectWrite(ctx, tx, a, id)
	}, func(tx pgx.Tx, a Actor) (int, error) {
		p, err := readProjectOutbound(ctx, tx, a.TenantID, id)
		if err != nil {
			return 0, err
		}
		if p.Version != version {
			return 0, StaleVersion()
		}
		policy, policyID := in.Outbound, ""
		if in.OutboundPolicyID != "" {
			cfg, err := resolveSharedOutboundPolicy(ctx, tx, a.TenantID, in.OutboundPolicyID, " FOR SHARE", time.Now().UTC())
			if err != nil {
				return 0, err
			}
			policy, policyID = cfg.Outbound, cfg.OutboundPolicyID
			if in.Enabled && policy.Mode == "disabled" {
				return 0, Invalid("Disabled outbound cannot be enabled.")
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO project_outbound_policies(tenant_id,project_id,enabled,version,policy,outbound_policy_id) VALUES($1,$2,$3,$4,$5,NULLIF($6,''))
  ON CONFLICT(tenant_id,project_id) DO UPDATE SET policy=excluded.policy,version=excluded.version,enabled=excluded.enabled,outbound_policy_id=excluded.outbound_policy_id`,
			a.TenantID, id, in.Enabled, version+1, policy, policyID)
		if err != nil {
			return 0, err
		}
		_, err = tx.Exec(ctx, `UPDATE sandbox_guest_settings SET generation=nextval('guest_config_generation'),version=version+1,applied_state='pending'
			WHERE tenant_id=$1 AND project_id=$2 AND (nic_enabled OR policy->>'mode'<>'disabled' OR (outbound_policy_id IS NOT NULL AND outbound_policy_id<>'outpol_offline'))`, a.TenantID, id)
		if err != nil {
			return 0, err
		}
		state := "suspended"
		if in.Enabled {
			state = "enabled"
		} else if policy.Mode == "disabled" {
			state = "revoked"
		}
		return version + 1, record(ctx, tx, cmd, &id, nil, "project.outbound.set", id, state)
	})
	if err != nil {
		return ProjectOutbound{}, err
	}
	s.syncGuestPolicies(ctx, cmd.Actor.TenantID, id, "")
	return s.ProjectOutbound(ctx, cmd.Actor, id)
}
func readGuestSettings(ctx context.Context, q queryRow, tenant, id string) (guestSettingsRow, error) {
	var r guestSettingsRow
	err := q.QueryRow(ctx, `SELECT version,generation,files,last_files,policy,nic_enabled,applied_state,lease_until,configured_by,COALESCE(outbound_policy_id,'')
  FROM sandbox_guest_settings WHERE tenant_id=$1 AND sandbox_id=$2`, tenant, id).Scan(&r.Version, &r.Generation, &r.Files, &r.LastFiles, &r.Policy, &r.NIC, &r.Applied, &r.Lease, &r.ConfiguredBy, &r.OutboundPolicyID)
	if errors.Is(err, pgx.ErrNoRows) {
		r.Policy = offlinePolicy()
		r.Applied = "offline"
		err = nil
	}
	if err == nil && r.OutboundPolicyID != "" {
		cfg, resolveErr := readOutboundPolicyRecord(ctx, q, tenant, r.OutboundPolicyID, "", time.Now().UTC())
		if resolveErr != nil {
			return r, resolveErr
		}
		r.Policy = cfg.Outbound
	}
	return r, err
}
func supportsSettings(b sandboxRecord) bool {
	return b.ProviderKind == runtime.NativeKind && b.Principal != nil && valueOrEmpty(b.Budget.IdleAction) != "pause" && valueOrEmpty(b.Budget.IdleAction) != "hibernate" && b.Volume == nil && b.WorkspaceID == nil && b.NativeSnapshotID == nil && !b.SessionBound && b.ParentTestOperation == nil
}
func guestSettingsStopped(b sandboxRecord) bool {
	return (b.State == "STOPPED" || b.State == "KILLED") && b.Readiness.DesiredState == b.State
}
func manageSettings(ctx context.Context, tx pgx.Tx, a Actor, b sandboxRecord) (bool, error) {
	if !supportsSettings(b) || b.State == "DELETED" || b.Readiness.DesiredState == "DELETED" {
		return false, nil
	}
	var ok bool
	err := tx.QueryRow(ctx, `SELECT p.state='active' AND (sandbox_principal(b)=$2 OR $3='admin') AND `+writeProjectPermission+` FROM runtime_sandboxes b JOIN projects p ON (p.tenant_id,p.id)=(b.tenant_id,b.project_id) WHERE b.tenant_id=$1 AND b.id=$4`, a.TenantID, a.UserID, a.Role, b.ID).Scan(&ok)
	return ok, err
}
func (s *Service) SandboxSettings(ctx context.Context, a Actor, id string) (SandboxSettings, error) {
	v := SandboxSettings{Variables: []VariableInfo{}, SkipFiles: []string{}, SkipVariables: []string{}, Files: []HomeFileInfo{}, Outbound: offlinePolicy(), ProjectPolicy: offlinePolicy(), Applied: "offline"}
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		b, err := readSandbox(ctx, tx, a, id, false)
		if err != nil {
			return err
		}
		v.Supported = supportsSettings(b)
		v.IsOwner = b.IsOwner
		if v.CanManage, err = manageSettings(ctx, tx, a, b); err != nil {
			return err
		}
		if !v.CanManage {
			return nil
		}
		p, err := readProjectOutbound(ctx, tx, a.TenantID, b.ProjectID)
		if err != nil {
			return err
		}
		r, err := readGuestSettings(ctx, tx, a.TenantID, id)
		if err != nil {
			return err
		}
		v.Enabled, v.ProjectPolicy, v.ProjectOutboundPolicyID = p.Enabled, p.Outbound, p.OutboundPolicyID
		v.Version, v.Outbound, v.Applied, v.OutboundPolicyID = r.Version, r.Policy, r.Applied, r.OutboundPolicyID
		v.NIC = r.NIC && b.State == "RUNNING"
		if v.NIC && r.Applied == "applied" && (r.Lease == nil || !r.Lease.After(time.Now())) {
			v.Applied = "expired"
		}
		if guestSettingsStopped(b) && v.Applied == "applied" {
			v.Applied = "offline"
		}
		v.CanEditFiles = b.IsOwner && guestSettingsStopped(b)
		v.CanEditNetwork = guestSettingsStopped(b) || v.NIC && b.Readiness.DesiredState == "RUNNING"
		if !b.IsOwner {
			return nil
		}
		if v.BlocksSnapshots, err = guestBlocksSnapshots(ctx, tx, a.TenantID, id); err != nil {
			return err
		}
		bind, err := binding(ctx, tx, a.TenantID, id)
		if err != nil {
			return err
		}
		profile, err := readProfile(ctx, tx, a.TenantID, a.UserID)
		if err != nil {
			return err
		}
		v.PersonalVersion, v.AppliedPersonalVersion, v.Inherit = profile.Version, bind.Applied, bind.Inherit
		v.SkipFiles = append(v.SkipFiles, bind.SkipFiles...)
		v.SkipVariables = append(v.SkipVariables, bind.SkipVariables...)
		for _, x := range bind.Variables {
			v.Variables = append(v.Variables, x.info())
		}
		for _, f := range r.Files {
			v.Files = append(v.Files, HomeFileInfo{f.Path, len(f.Content), f.SHA256})
		}
		return nil
	})
	return v, err
}
func checkOutboundProject(ctx context.Context, q queryRow, tenant, project string, policy runtime.OutboundPolicy) error {
	if policy.Mode == "disabled" {
		return nil
	}
	p, err := readProjectOutbound(ctx, q, tenant, project)
	if err != nil {
		return err
	}
	if !p.Enabled || policy.Mode == "business" && p.Outbound.Mode != "business" {
		return conflicts("OUTBOUND_DISABLED", "The requested outbound capability is not enabled for this project.")
	}
	return nil
}

func saveGuestSettings(ctx context.Context, tx pgx.Tx, a Actor, id, project string, r guestSettingsRow, in GuestSettingsInput) error {
	if in.Outbound != nil && in.OutboundPolicyID != "" {
		return Invalid("Specify either outbound_policy_id or outbound.")
	}
	if in.HomeFiles == nil && in.Outbound == nil && in.OutboundPolicyID == "" && !in.personal() {
		return Invalid("Specify HOME files or an outbound policy.")
	}
	files := r.Files
	if in.HomeFiles != nil {
		var err error
		files, err = homeFiles(*in.HomeFiles, r.Files)
		if err != nil {
			return err
		}
	}
	if files == nil {
		files = []runtime.HomeFile{}
	}
	if in.personal() || in.HomeFiles != nil {
		if err := saveBinding(ctx, tx, a.TenantID, id, in, files); err != nil {
			return err
		}
	}
	policy, policyID := r.Policy, r.OutboundPolicyID
	if in.OutboundPolicyID != "" {
		cfg, err := resolveSelectableOutboundPolicy(ctx, tx, a, in.OutboundPolicyID, " FOR SHARE", time.Now().UTC())
		if err != nil {
			return err
		}
		policy, policyID = cfg.Outbound, cfg.OutboundPolicyID
		if err := checkOutboundProject(ctx, tx, a.TenantID, project, policy); err != nil {
			return err
		}
	} else if in.Outbound != nil {
		if err := validateOutbound(in.Outbound); err != nil {
			return err
		}
		policy, policyID = *in.Outbound, ""
		if err := checkOutboundProject(ctx, tx, a.TenantID, project, policy); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO sandbox_guest_settings(tenant_id,sandbox_id,project_id,version,files,policy,configured_by,outbound_policy_id) VALUES ($1,$2,$3,1,$4,$5,$6,NULLIF($7,''))
 ON CONFLICT(tenant_id,sandbox_id) DO UPDATE SET files=excluded.files,policy=excluded.policy,configured_by=excluded.configured_by,
  outbound_policy_id=excluded.outbound_policy_id,
  version=sandbox_guest_settings.version+1,generation=nextval('guest_config_generation'),applied_state='pending'`, a.TenantID, id, project, files, policy, a.UserID, policyID)
	return err
}
func (s *Service) ChangeGuestSettings(ctx context.Context, cmd Command, id string, in GuestSettingsInput, version int) (SandboxSettings, error) {
	var project string
	_, err := mutate(ctx, s, cmd, "sandbox.settings.set", []any{id, version, in}, func(tx pgx.Tx, a Actor) error {
		if err := authorizeSandboxWrite(ctx, tx, a, id, nil); err != nil {
			return err
		}
		b, err := readSandbox(ctx, tx, a, id, true)
		if err != nil {
			return err
		}
		ok, err := manageSettings(ctx, tx, a, b)
		if err != nil {
			return err
		}
		if !ok || (!b.IsOwner && (in.HomeFiles != nil || in.personal())) {
			return Forbidden()
		}
		project = b.ProjectID
		return nil
	}, func(tx pgx.Tx, a Actor) (int, error) {
		b, err := readSandbox(ctx, tx, a, id, true)
		if err != nil {
			return 0, err
		}
		r, err := readGuestSettings(ctx, tx, a.TenantID, id)
		if err != nil {
			return 0, err
		}
		if version != r.Version {
			return 0, StaleVersion()
		}
		if !guestSettingsStopped(b) {
			if b.State != "RUNNING" || b.Readiness.DesiredState != "RUNNING" || in.HomeFiles != nil || in.personal() || !r.NIC {
				return 0, conflicts("INVALID_STATE", "Stop the sandbox before changing HOME files or attaching a new network interface.")
			}
		} else if err := runtimeBusy(ctx, tx, a, b); err != nil {
			return 0, err
		}
		if err := saveGuestSettings(ctx, tx, a, id, project, r, in); err != nil {
			return 0, err
		}
		return version + 1, record(ctx, tx, cmd, &project, nil, "sandbox.settings.set", id, "requested")
	})
	if err != nil {
		return SandboxSettings{}, err
	}
	s.syncGuestPolicies(ctx, cmd.Actor.TenantID, project, id)
	return s.SandboxSettings(ctx, cmd.Actor, id)
}
