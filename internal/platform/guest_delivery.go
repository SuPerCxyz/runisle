package platform

import (
	"context"
	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
	"sort"
	"time"
)

// A configured Guest may still attach storage or fork only after every managed
// setting (including outbound network) is cleared.
func rejectConfiguredGuest(ctx context.Context, q queryRow, tenant, id string) error {
	busy, err := guestBlocksAnySettings(ctx, q, tenant, id)
	if busy {
		return Unsupported("Clear managed files and outbound settings and restart before attaching storage or cloning.")
	}
	return err
}

// Outbound-only network policy and NIC do not block memory snapshot/hibernation.
func rejectSnapshotGuest(ctx context.Context, q queryRow, tenant, id string) error {
	busy, err := guestBlocksSnapshots(ctx, q, tenant, id)
	if busy {
		return Unsupported("Clear managed HOME files and personal environment settings and restart before using snapshots, hibernation or restore.")
	}
	return err
}

func guestBlocksAnySettings(ctx context.Context, q queryRow, tenant, id string) (bool, error) {
	var busy bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sandbox_guest_settings WHERE tenant_id=$1 AND sandbox_id=$2 AND
(files <> '[]'::jsonb OR last_files <> '{}'::jsonb OR policy->>'mode'<>'disabled' OR nic_enabled OR (outbound_policy_id IS NOT NULL AND outbound_policy_id<>'outpol_offline')) UNION ALL SELECT FROM sandbox_personal_settings WHERE tenant_id=$1 AND sandbox_id=$2 AND (applied_env<>'{}'::jsonb OR jsonb_array_length(variables)>0))`, tenant, id).Scan(&busy)
	return busy, err
}

func guestBlocksSnapshots(ctx context.Context, q queryRow, tenant, id string) (bool, error) {
	var busy bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT FROM sandbox_guest_settings WHERE tenant_id=$1 AND sandbox_id=$2 AND
(files <> '[]'::jsonb OR last_files <> '{}'::jsonb) UNION ALL SELECT FROM sandbox_personal_settings WHERE tenant_id=$1 AND sandbox_id=$2 AND (applied_env<>'{}'::jsonb OR jsonb_array_length(variables)>0))`, tenant, id).Scan(&busy)
	return busy, err
}
func managedFiles(r guestSettingsRow) []runtime.HomeFile {
	wanted := append([]runtime.HomeFile(nil), r.Files...)
	before := r.LastFiles
	for i := range wanted {
		wanted[i].PreviousSHA256 = before[wanted[i].Path]
		delete(before, wanted[i].Path)
	}
	for path, hash := range before {
		wanted = append(wanted, runtime.HomeFile{Path: path, PreviousSHA256: hash})
	}
	sort.Slice(wanted, func(i, j int) bool { return wanted[i].Path < wanted[j].Path })
	return wanted
}

const guestAuthority = `SELECT g.authorized,p.state='active' AND EXISTS(
 SELECT 1 FROM tenant_memberships own WHERE own.tenant_id=g.tenant_id AND own.user_id=sandbox_principal(b) AND own.revoked_at IS NULL
 AND (own.role='admin' OR (own.role='member' AND (p.owner_id=own.user_id OR EXISTS(SELECT FROM project_members pm WHERE (pm.tenant_id,pm.project_id,pm.user_id)=(g.tenant_id,g.project_id,own.user_id) AND pm.role='editor')))))
 AND EXISTS(
 SELECT 1 FROM tenant_memberships m WHERE m.tenant_id=g.tenant_id AND m.user_id=g.configured_by AND m.revoked_at IS NULL
 AND (m.role='admin' OR (m.role='member' AND sandbox_principal(b)=m.user_id AND (p.owner_id=m.user_id OR EXISTS(SELECT FROM project_members pm WHERE (pm.tenant_id,pm.project_id,pm.user_id)=(m.tenant_id,p.id,m.user_id) AND pm.role='editor')))))
 FROM sandbox_guest_settings g JOIN projects p ON (p.tenant_id,p.id)=(g.tenant_id,g.project_id)
 JOIN runtime_sandboxes b ON (b.tenant_id,b.id)=(g.tenant_id,g.sandbox_id) WHERE g.tenant_id=$1 AND g.sandbox_id=$2 AND g.generation=$3 FOR UPDATE OF g`

// Re-evaluate the principal, not the credential that submitted the configuration.
// A change in authority fences every outstanding lease for the older generation.
func (s *Service) deliveryConfig(ctx context.Context, tenant string, b sandboxRecord, boot bool) (*guestDelivery, error) {
	var cfg *guestDelivery
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		r, err := readGuestSettings(ctx, tx, tenant, b.ID)
		if err != nil {
			return err
		}
		bootData := guestDelivery{}
		if boot {
			if err := bootProfile(ctx, tx, tenant, b, &r, &bootData); err != nil {
				return err
			}
		}
		if r.Version == 0 {
			return err
		}
		var authorized, old bool
		err = tx.QueryRow(ctx, guestAuthority, tenant, b.ID, r.Generation).Scan(&old, &authorized)
		if err != nil {
			return err
		}
		if authorized != old {
			err = tx.QueryRow(ctx, `UPDATE sandbox_guest_settings SET authorized=$3,generation=nextval('guest_config_generation'),applied_state='pending' WHERE tenant_id=$1 AND sandbox_id=$2 RETURNING generation`, tenant, b.ID, authorized).Scan(&r.Generation)
			if err != nil {
				return err
			}
		}
		p, err := readProjectOutbound(ctx, tx, tenant, b.ProjectID)
		if err != nil {
			return err
		}
		if !authorized || !p.Enabled {
			p.Outbound = offlinePolicy()
		}
		cfg = &bootData
		cfg.GuestConfig = runtime.GuestConfig{TenantID: tenant, ProjectID: b.ProjectID, SandboxID: b.ID, Generation: r.Generation, Project: p.Outbound, User: r.Policy, NetworkEnabled: r.NIC, LeaseUntil: time.Now().Add(time.Minute)}
		if boot {
			if !authorized {
				return Forbidden()
			}
			cfg.NetworkEnabled = r.Policy.Mode != "disabled" && p.Enabled
			cfg.HomeFiles = managedFiles(r)
			if !cfg.NetworkEnabled && len(cfg.HomeFiles) == 0 && r.Policy.Mode == "disabled" {
				if err = cfg.checkVersion(ctx, tx); err != nil {
					return err
				}
				if err = cfg.confirm(ctx, tx); err != nil {
					return err
				}
				cfg = nil
				_, err = tx.Exec(ctx, `UPDATE sandbox_guest_settings SET nic_enabled=false,applied_state='offline',lease_until=NULL WHERE tenant_id=$1 AND sandbox_id=$2`, tenant, b.ID)
			}
		}
		return err
	})
	return cfg, err
}

// A networked snapshot restores the Host gateway first. Only current outbound
// policies, generation and a fresh lease are delivered after Guest readiness;
// managed HOME content is ineligible for snapshot and is never replayed here.
func restoreGuestDelivery(ctx context.Context, tx pgx.Tx, tenant string, b sandboxRecord) (*guestDelivery, error) {
	r, err := readGuestSettings(ctx, tx, tenant, b.ID)
	if err != nil {
		return nil, err
	}
	if r.Version == 0 {
		return nil, conflicts("INVALID_STATE", "The sandbox has no network settings to restore.")
	}
	var authorized, old bool
	err = tx.QueryRow(ctx, guestAuthority, tenant, b.ID, r.Generation).Scan(&old, &authorized)
	if err != nil {
		return nil, err
	}
	if authorized != old {
		err = tx.QueryRow(ctx, `UPDATE sandbox_guest_settings SET authorized=$3,generation=nextval('guest_config_generation'),applied_state='pending' WHERE tenant_id=$1 AND sandbox_id=$2 RETURNING generation`, tenant, b.ID, authorized).Scan(&r.Generation)
		if err != nil {
			return nil, err
		}
	}
	if !authorized {
		return nil, Forbidden()
	}
	p, err := readProjectOutbound(ctx, tx, tenant, b.ProjectID)
	if err != nil {
		return nil, err
	}
	if !p.Enabled {
		p.Outbound = offlinePolicy()
	}
	return &guestDelivery{GuestConfig: runtime.GuestConfig{TenantID: tenant, ProjectID: b.ProjectID, SandboxID: b.ID,
		Generation: r.Generation, Project: p.Outbound, User: r.Policy, NetworkEnabled: true, LeaseUntil: time.Now().Add(time.Minute)}}, nil
}
func (s *Service) deliverGuest(ctx context.Context, p runtime.Provider, ref runtime.Ref, c guestDelivery, boot bool) error {
	host, ok := p.(runtime.GuestConfigurator)
	if !ok {
		return Unsupported("Guest configuration is not supported.")
	}
	// Recheck after disk staging. Serialize the bounded Host acknowledgement
	// against the policy row so an older generation cannot start after revocation.
	var result error
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		var old, authorized bool
		err := tx.QueryRow(ctx, guestAuthority, c.TenantID, c.SandboxID, c.Generation).Scan(&old, &authorized)
		if err == pgx.ErrNoRows {
			return StaleVersion()
		}
		if err != nil {
			return err
		}
		if authorized != old || boot && !authorized {
			return Forbidden()
		}
		if boot {
			if err := c.checkVersion(ctx, tx); err != nil {
				return err
			}
		}
		c.LeaseUntil = time.Now().Add(time.Minute)
		applyCtx, stop := context.WithTimeout(ctx, 8*time.Second)
		defer stop()
		result = host.ApplyGuestConfig(applyCtx, ref, c.GuestConfig)
		delivered := map[string]string{}
		for _, f := range c.HomeFiles {
			if f.SHA256 != "" {
				delivered[f.Path] = f.SHA256
			}
		}
		if result != nil {
			_, err = tx.Exec(ctx, `UPDATE sandbox_guest_settings SET attempted_at=clock_timestamp(),applied_state='failed' WHERE tenant_id=$1 AND sandbox_id=$2 AND generation=$3`, c.TenantID, c.SandboxID, c.Generation)
			return err
		}
		if boot {
			if err := c.confirm(ctx, tx); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE sandbox_guest_settings SET applied_generation=generation,attempted_at=clock_timestamp(),lease_until=$4,
 applied_state=CASE WHEN NOT authorized THEN 'failed' WHEN ($5 OR policy->>'mode'<>'disabled') AND $8 THEN 'offline' ELSE 'applied' END,
 nic_enabled=$5,last_files=CASE WHEN $6 THEN $7::jsonb ELSE last_files END
 WHERE tenant_id=$1 AND sandbox_id=$2 AND generation=$3`, c.TenantID, c.SandboxID, c.Generation, c.LeaseUntil, c.NetworkEnabled, boot, delivered, c.Project.Mode == "disabled" || c.User.Mode == "disabled")
		if err == nil && tag.RowsAffected() != 1 {
			return StaleVersion()
		}
		return err
	})
	if err != nil {
		return err
	}
	return result
}

func (s *Service) syncGuestPolicies(ctx context.Context, tenant, project, id string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT g.tenant_id,g.sandbox_id FROM sandbox_guest_settings g JOIN runtime_sandboxes b ON (b.tenant_id,b.id)=(g.tenant_id,g.sandbox_id)
 WHERE g.nic_enabled AND b.state='RUNNING' AND b.desired_state='RUNNING' AND
 (($1='' OR g.tenant_id=$1) AND (
   ($2='' AND $3='' AND (g.applied_generation IS DISTINCT FROM g.generation OR g.applied_state='failed' OR g.lease_until IS NULL OR g.lease_until<clock_timestamp()+interval '40 seconds'))
   OR ($2<>'' AND g.tenant_id=$1 AND g.project_id=$2 AND ($3='' OR g.sandbox_id=$3))
 ))
 ORDER BY g.attempted_at NULLS FIRST,g.sandbox_id LIMIT 64`, tenant, project, id)
	if err != nil {
		return
	}
	type target struct{ Tenant, ID string }
	targets, err := pgx.CollectRows(rows, pgx.RowToStructByPos[target])
	if err != nil {
		return
	}
	for _, t := range targets {
		a := Actor{TenantID: t.Tenant, Role: "admin"}
		b, e := readSandbox(ctx, s.pool, a, t.ID, false)
		if e != nil || b.State != "RUNNING" {
			continue
		}
		p, e := s.providerFor(a, b)
		if e != nil {
			continue
		}
		c, e := s.deliveryConfig(ctx, t.Tenant, b, false)
		if e != nil || c == nil || !c.NetworkEnabled {
			continue
		}
		_ = s.deliverGuest(ctx, p, b.ref(), *c, false)
	}
}
func (s *Service) runGuestPolicies(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.syncGuestPolicies(ctx, "", "", "")
		}
	}
}
