package platform

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"runisle/internal/runtime"
)

type restartSnapshotFixture struct {
	runtime.Provider
	current        runtime.Instance
	oldRef         runtime.Ref
	restored       runtime.Instance
	snapshot       runtime.NativeSnapshot
	captureEffects int
	restoreEffects int
	lostCapture    bool
	lostRestore    bool
	networked      bool
	restoreRequest *runtime.CreateRequest
}

type networkedSnapshotFixture struct {
	*restartSnapshotFixture
	applied     []runtime.GuestConfig
	deliverErr  error
	killEffects int
}

func (f *networkedSnapshotFixture) ApplyGuestConfig(_ context.Context, _ runtime.Ref, cfg runtime.GuestConfig) error {
	if f.deliverErr != nil {
		return f.deliverErr
	}
	f.applied = append(f.applied, cfg)
	return nil
}

func (f *networkedSnapshotFixture) Kill(_ context.Context, ref runtime.Ref) error {
	if ref.ID == f.restored.ID && ref.CreationKey == ref.ID {
		f.killEffects++
		f.restored.State = "stopped"
		return nil
	}
	return &runtime.Error{Code: "PROVIDER_NOT_FOUND"}
}

func (*restartSnapshotFixture) Kind() string                      { return runtime.NativeKind }
func (*restartSnapshotFixture) Fingerprint() string               { return "snapshot-host-fixture" }
func (*restartSnapshotFixture) VerifyScope(context.Context) error { return nil }
func (*restartSnapshotFixture) AllowsFullSnapshot() bool          { return true }
func (f *restartSnapshotFixture) Create(_ context.Context, req runtime.CreateRequest) (runtime.Instance, error) {
	f.oldRef = runtime.Ref{ID: req.CreationKey, CreationKey: req.CreationKey}
	f.current = runtime.Instance{ID: req.CreationKey, State: "running", CPUCount: 1, MemoryMB: 192, EndAt: time.Now().Add(req.Timeout)}
	return f.current, nil
}
func (f *restartSnapshotFixture) Get(_ context.Context, ref runtime.Ref) (runtime.Instance, error) {
	if ref == f.oldRef {
		return f.current, nil
	}
	if ref.ID == f.restored.ID && ref.CreationKey == ref.ID {
		return f.restored, nil
	}
	return runtime.Instance{}, &runtime.Error{Code: "PROVIDER_NOT_FOUND"}
}
func (*restartSnapshotFixture) Probe(context.Context, runtime.Ref, string) (runtime.Readiness, error) {
	return runtime.Readiness{GuestAgentReady: true, BuildVerified: true}, nil
}
func (f *restartSnapshotFixture) Hibernate(ctx context.Context, ref runtime.Ref, id string) (runtime.NativeSnapshot, error) {
	if f.captureEffects != 0 {
		return f.GetSnapshot(ctx, ref, id)
	}
	f.captureEffects++
	f.current.State = "stopped"
	asset := runtime.SnapshotArtifact{Size: 1024, SHA256: strings.Repeat("c", 64)}
	f.snapshot = runtime.NativeSnapshot{ID: id, Source: ref, Host: f.Fingerprint(), Release: runtime.NativeFirecrackerVersion, Format: "11.0.0",
		BuildRef: "sha256:" + strings.Repeat("b", 64), Memory: asset, State: asset, WorkDisk: asset, Networked: f.networked}
	if f.lostCapture {
		return runtime.NativeSnapshot{}, &runtime.Error{Code: "PROVIDER_TRANSITION_UNVERIFIED", Uncertain: true}
	}
	return f.snapshot, nil
}
func (f *restartSnapshotFixture) GetSnapshot(_ context.Context, ref runtime.Ref, id string) (runtime.NativeSnapshot, error) {
	if f.snapshot.ID != id || f.snapshot.Source != ref {
		return runtime.NativeSnapshot{}, &runtime.Error{Code: "PROVIDER_NOT_FOUND"}
	}
	return f.snapshot, nil
}
func (f *restartSnapshotFixture) RestoreSnapshot(_ context.Context, id string, req runtime.CreateRequest) (runtime.Instance, error) {
	if id != f.snapshot.ID {
		return runtime.Instance{}, errors.New("unexpected snapshot")
	}
	copied := req
	if req.Config != nil {
		cfg := *req.Config
		copied.Config = &cfg
	}
	f.restoreRequest = &copied
	if f.restoreEffects == 0 {
		f.restoreEffects++
		f.restored = runtime.Instance{ID: req.CreationKey, State: "running", CPUCount: 1, MemoryMB: 192, EndAt: f.current.EndAt.Add(-time.Second)}
		if f.lostRestore {
			return runtime.Instance{}, &runtime.Error{Code: "PROVIDER_TRANSITION_UNVERIFIED", Uncertain: true}
		}
	}
	if f.restored.ID != req.CreationKey {
		return runtime.Instance{}, errors.New("restore key drift")
	}
	return f.restored, nil
}

func TestNativeLifecycleReclaimAndIncarnationFence(t *testing.T) {
	s, ctx, cmd, p, _ := storageFixture(t)
	provider := &restartSnapshotFixture{lostCapture: true, lostRestore: true}
	if err := s.ConfigureRuntime(ctx, RuntimeBinding{TenantID: cmd.Actor.TenantID, InstanceID: "native-snapshot-fixture",
		TemplateRevisionID: "native-template", BuildRef: "sha256:" + strings.Repeat("b", 64), BuildMarkerSHA256: strings.Repeat("a", 64), Provider: provider}); err != nil {
		t.Fatal(err)
	}
	cmd.Key = "create"
	create, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: p.ID, TemplateID: "native-template"})
	if err != nil {
		t.Fatal(err)
	}
	claimJob := func(id, worker string) *claim {
		t.Helper()
		job, err := s.claimOperation(ctx, worker, time.Minute)
		if err != nil || job == nil || job.ID != id {
			t.Fatalf("claim %s: %+v %v", id, job, err)
		}
		return job
	}
	run := func(id, worker string) *claim {
		t.Helper()
		job := claimJob(id, worker)
		if err := s.processOperation(ctx, job); err != nil {
			t.Fatal(err)
		}
		return job
	}
	run(create.ID, "create")
	id := *create.ResourceID
	before, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Key = "hibernate"
	hibernate, err := s.SandboxLifecycle(ctx, cmd, id, "hibernate", "", "", &before.Version)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := s.SandboxLifecycle(ctx, cmd, id, "hibernate", "", "", &before.Version); err != nil || replay.ID != hibernate.ID {
		t.Fatalf("hibernate deduplication: %+v %v", replay, err)
	}
	first := run(hibernate.ID, "capture-worker")
	unknown, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
	if err != nil || unknown.State != "HIBERNATING" || unknown.Sandbox.GuestAgentReady || unknown.NativeSnapshotID != nil {
		t.Fatalf("unconfirmed capture was made visible as ready: %+v %v", unknown, err)
	}
	reclaim := func(opID string, expired *claim) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE operations SET available_at=clock_timestamp()-interval '1 second'
			WHERE tenant_id=$1 AND id=$2`, cmd.Actor.TenantID, opID); err != nil {
			t.Fatal(err)
		}
		replacement := claimJob(opID, "replacement-worker")
		if replacement.Epoch <= expired.Epoch {
			t.Fatal("replacement did not advance operation epoch")
		}
		if err := s.processOperation(ctx, expired); !errors.Is(err, errLeaseLost) {
			t.Fatalf("old worker could act after reclaim: %v", err)
		}
		if err := s.processOperation(ctx, replacement); err != nil {
			t.Fatal(err)
		}
	}
	reclaim(hibernate.ID, first)
	saved, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
	if err != nil || saved.State != "HIBERNATED" || saved.NativeSnapshotID == nil || *saved.NativeSnapshotID != provider.snapshot.ID || provider.captureEffects != 1 {
		t.Fatalf("capture recovery: %+v %v", saved, err)
	}
	cmd.Key = "restore"
	op, err := s.SandboxLifecycle(ctx, cmd, id, "unhibernate", "", "", &saved.Version)
	if err != nil {
		t.Fatal(err)
	}
	first = run(op.ID, "restore-worker")
	inFlight, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
	if err != nil || inFlight.State != "RESUMING" || inFlight.Readiness.IncarnationID != before.Readiness.IncarnationID {
		t.Fatalf("restore was published early: %+v %v", inFlight, err)
	}
	reclaim(op.ID, first)
	after, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
	if err != nil || after.State != "RUNNING" || after.Ownership != before.Ownership+1 || after.Readiness.IncarnationID == before.Readiness.IncarnationID ||
		after.ref().ID != provider.restored.ID || after.ref().CreationKey != provider.restored.ID || after.NativeSnapshotID != nil || provider.restoreEffects != 1 {
		t.Fatalf("restore recovery: %+v %v", after, err)
	}
	page, err := s.ListSandboxSnapshots(ctx, cmd.Actor, id, "", 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].State != "consumed" {
		t.Fatalf("snapshot ledger: %+v %v", page, err)
	}
}

func TestNativeNetworkedSnapshotRestore(t *testing.T) {
	for _, tc := range []struct {
		name    string
		disable bool
	}{
		{"current project policy", false},
		{"disabled project", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ctx, cmd, p, _ := storageFixture(t)
			provider := &networkedSnapshotFixture{restartSnapshotFixture: &restartSnapshotFixture{networked: true}}
			if err := s.ConfigureRuntime(ctx, RuntimeBinding{TenantID: cmd.Actor.TenantID, InstanceID: "native-network-snapshot",
				TemplateRevisionID: "native-template", BuildRef: "sha256:" + strings.Repeat("b", 64), BuildMarkerSHA256: strings.Repeat("a", 64), Provider: provider}); err != nil {
				t.Fatal(err)
			}
			run := func(id, worker string) {
				t.Helper()
				job, err := s.claimOperation(ctx, worker, time.Minute)
				if err != nil || job == nil || job.ID != id {
					t.Fatalf("claim %s: %+v %v", id, job, err)
				}
				if err := s.processOperation(ctx, job); err != nil {
					t.Fatal(err)
				}
			}
			cmd.Key = "create"
			create, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: p.ID, TemplateID: "native-template"})
			if err != nil {
				t.Fatal(err)
			}
			run(create.ID, "create-worker")
			id := *create.ResourceID
			before, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
			if err != nil {
				t.Fatal(err)
			}
			cmd.Key = "hibernate"
			hibernate, err := s.SandboxLifecycle(ctx, cmd, id, "hibernate", "", "", &before.Version)
			if err != nil {
				t.Fatal(err)
			}
			run(hibernate.ID, "capture-worker")
			saved, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
			if err != nil || saved.State != "HIBERNATED" || saved.NativeSnapshotID == nil {
				t.Fatalf("networked snapshot capture failed: %+v %v", saved, err)
			}
			cmd.Key = "project-policy"
			projectInput := ProjectOutboundInput{Enabled: true, Outbound: runtime.OutboundPolicy{Mode: "allowlist",
				Allow: []runtime.OutboundRule{{Protocol: "tcp", Target: "198.51.100.10", Port: 443}}, Deny: []runtime.OutboundRule{}}}
			if tc.disable {
				projectInput = ProjectOutboundInput{Enabled: false, Outbound: runtime.OutboundPolicy{Mode: "disabled", Allow: []runtime.OutboundRule{}, Deny: []runtime.OutboundRule{}}}
			}
			if _, err := s.SetProjectOutbound(ctx, cmd, p.ID, projectInput, 0); err != nil {
				t.Fatal(err)
			}
			provider.applied = nil
			provider.restoreRequest = nil
			cmd.Key = "restore"
			restore, err := s.SandboxLifecycle(ctx, cmd, id, "unhibernate", "", "", &saved.Version)
			if err != nil {
				t.Fatal(err)
			}
			run(restore.ID, "restore-worker")
			after, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
			if err != nil || after.State != "RUNNING" || after.NativeSnapshotID != nil {
				t.Fatalf("networked restore did not settle: %+v %v", after, err)
			}
			if provider.restoreRequest == nil || provider.restoreRequest.Config == nil {
				t.Fatal("networked restore omitted the new network identity")
			}
			config := provider.restoreRequest.Config
			if config.TenantID != cmd.Actor.TenantID || config.ProjectID != p.ID || config.SandboxID != id || config.Generation < 1 || !config.NetworkEnabled ||
				config.Project.Mode != "" || config.User.Mode != "" || len(config.HomeFiles) != 0 || !config.LeaseUntil.IsZero() {
				t.Fatalf("networked restore config mismatch: %+v", config)
			}
			if len(provider.applied) == 0 {
				t.Fatal("restored Guest did not receive current settings")
			}
			applied := provider.applied[len(provider.applied)-1]
			if applied.Generation != config.Generation || !applied.NetworkEnabled || !applied.LeaseUntil.After(time.Now()) {
				t.Fatalf("current policy delivery mismatch: %+v", applied)
			}
			row, err := readGuestSettings(ctx, s.pool, cmd.Actor.TenantID, id)
			if err != nil {
				t.Fatal(err)
			}
			var synced bool
			if err := s.pool.QueryRow(ctx, `SELECT applied_generation=generation FROM sandbox_guest_settings WHERE tenant_id=$1 AND sandbox_id=$2`, cmd.Actor.TenantID, id).Scan(&synced); err != nil || !synced {
				t.Fatalf("restored settings generation was not acknowledged: %v", err)
			}
			if tc.disable {
				if applied.Project.Mode != "disabled" || row.Applied != "offline" || !row.NIC {
					t.Fatalf("disabled project restore was not offline: %+v %+v", applied, row)
				}
			} else {
				if applied.Project.Mode != "allowlist" || len(applied.Project.Allow) != 1 || applied.Project.Allow[0].Target != "198.51.100.10" ||
					applied.User.Mode != "business" || row.Applied != "applied" || !row.NIC || row.Lease == nil || !row.Lease.After(time.Now()) {
					t.Fatalf("current project policy was not applied after restore: %+v %+v", applied, row)
				}
			}
		})
	}
}

func TestNativeNetworkedRestoreDeliveryFailureReclaimsInstance(t *testing.T) {
	s, ctx, cmd, p, _ := storageFixture(t)
	provider := &networkedSnapshotFixture{restartSnapshotFixture: &restartSnapshotFixture{networked: true}}
	if err := s.ConfigureRuntime(ctx, RuntimeBinding{TenantID: cmd.Actor.TenantID, InstanceID: "native-network-restore-failure",
		TemplateRevisionID: "native-template", BuildRef: "sha256:" + strings.Repeat("b", 64), BuildMarkerSHA256: strings.Repeat("a", 64), Provider: provider}); err != nil {
		t.Fatal(err)
	}
	run := func(id, worker string) {
		t.Helper()
		job, err := s.claimOperation(ctx, worker, time.Minute)
		if err != nil || job == nil || job.ID != id {
			t.Fatalf("claim %s: %+v %v", id, job, err)
		}
		if err := s.processOperation(ctx, job); err != nil {
			t.Fatal(err)
		}
	}
	cmd.Key = "create"
	create, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: p.ID, TemplateID: "native-template"})
	if err != nil {
		t.Fatal(err)
	}
	run(create.ID, "create-worker")
	id := *create.ResourceID
	before, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Key = "hibernate"
	hibernate, err := s.SandboxLifecycle(ctx, cmd, id, "hibernate", "", "", &before.Version)
	if err != nil {
		t.Fatal(err)
	}
	run(hibernate.ID, "capture-worker")
	saved, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
	if err != nil || saved.State != "HIBERNATED" || saved.NativeSnapshotID == nil {
		t.Fatalf("networked snapshot capture failed: %+v %v", saved, err)
	}
	provider.deliverErr = &runtime.Error{Code: "GUEST_CONFIG_CONFLICT", Message: "Settings were not applied.", Status: 409}
	cmd.Key = "restore-fail"
	restore, err := s.SandboxLifecycle(ctx, cmd, id, "unhibernate", "", "", &saved.Version)
	if err != nil {
		t.Fatal(err)
	}
	run(restore.ID, "restore-worker")
	after, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
	if err != nil || after.State != "KILLED" || after.Readiness.DesiredState != "KILLED" || after.NativeSnapshotID == nil {
		t.Fatalf("failed delivery did not reclaim the restored instance: %+v %v", after, err)
	}
	if provider.killEffects != 1 || provider.restored.State != "stopped" {
		t.Fatalf("restored instance was not killed: %+v", provider.restored)
	}
	var restoredIncarnation *string
	if err := s.pool.QueryRow(ctx, `SELECT restored_incarnation_id FROM runtime_native_snapshots WHERE tenant_id=$1 AND sandbox_id=$2 AND id=$3`,
		cmd.Actor.TenantID, id, *saved.NativeSnapshotID).Scan(&restoredIncarnation); err != nil || restoredIncarnation != nil {
		t.Fatalf("failed restore published snapshot consumption: %v %v", restoredIncarnation, err)
	}
	var status string
	if err := s.pool.QueryRow(ctx, `SELECT status FROM operations WHERE tenant_id=$1 AND id=$2`, cmd.Actor.TenantID, restore.ID).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("failed restore operation status: %q %v", status, err)
	}
}

func TestNativeRestoreEnvironmentRef(t *testing.T) {
	b := sandboxRecord{CreationKey: "original"}
	b.ProviderID = &b.CreationKey
	b.ProviderKind = runtime.NativeKind
	job := &claim{ID: "op_recheck", Kind: nativeRestoreOperation}
	key := nativeOperationKey("restore", job.ID)
	host := &restartSnapshotFixture{oldRef: b.ref(), restored: runtime.Instance{ID: key, State: "running"}}
	out := runtimeResult{Observed: host.restored, RestoreKey: key, State: "RUNNING", Readiness: runtime.Readiness{BuildVerified: true, GuestAgentReady: true}}
	for _, kind := range []string{nativeRestoreOperation, nativeExplicitRestoreOperation} {
		job.Kind = kind
		ref, ok := environmentProbeRef(b, job, out)
		if got, err := host.Get(t.Context(), ref); !ok || err != nil || got.ID != key {
			t.Errorf("%s did not probe the restored instance", kind)
		}
	}
	for _, tc := range []struct{ kind, provider, restore, id string }{
		{nativeRestoreOperation, runtime.NativeKind, "", key},
		{nativeRestoreOperation, runtime.NativeKind, key, "other"},
		{nativeRestoreOperation, runtime.NativeKind, "other", "other"},
		{nativeRestoreOperation, runtime.E2BKind, key, key},
		{"sandbox.create", runtime.NativeKind, key, key},
	} {
		b.ProviderKind = tc.provider
		job.Kind = tc.kind
		out.RestoreKey, out.Observed.ID = tc.restore, tc.id
		if _, ok := environmentProbeRef(b, job, out); ok {
			t.Errorf("accepted mismatched restore %+v", tc)
		}
	}
	job.Kind = "sandbox.create"
	for _, provider := range []string{runtime.NativeKind, runtime.E2BKind} {
		b.ProviderKind = provider
		out.RestoreKey, out.Observed.ID = "", "original"
		if ref, ok := environmentProbeRef(b, job, out); !ok || ref != b.ref() {
			t.Error("ordinary start changed")
		}
	}
}
