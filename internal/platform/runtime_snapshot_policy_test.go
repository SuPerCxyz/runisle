package platform

import (
	"testing"
	"time"

	"runisle/internal/runtime"
)

func TestNativeRestoreNetworkConfig(t *testing.T) {
	if cfg := nativeRestoreNetworkConfig(runtimeWork{SnapshotNetworked: true}); cfg != nil {
		t.Fatal("missing Guest settings received a network config")
	}
	if cfg := nativeRestoreNetworkConfig(runtimeWork{SnapshotNetworked: false, Guest: &guestDelivery{GuestConfig: runtime.GuestConfig{
		TenantID: "tenant_1", ProjectID: "project_1", SandboxID: "sandbox_1", Generation: 7, NetworkEnabled: true,
	}}}); cfg != nil {
		t.Fatal("non-networked snapshot received a network config")
	}
	work := runtimeWork{
		SnapshotNetworked: true,
		Guest: &guestDelivery{GuestConfig: runtime.GuestConfig{
			TenantID: "tenant_1", ProjectID: "project_1", SandboxID: "sandbox_1", Generation: 7,
			NetworkEnabled: false, Project: runtime.OutboundPolicy{Mode: "allowlist"}, User: runtime.OutboundPolicy{Mode: "business"},
			HomeFiles: []runtime.HomeFile{{Path: ".gitconfig"}}, LeaseUntil: time.Now().Add(time.Minute),
		}},
	}
	cfg := nativeRestoreNetworkConfig(work)
	if cfg == nil || cfg.TenantID != "tenant_1" || cfg.ProjectID != "project_1" || cfg.SandboxID != "sandbox_1" || cfg.Generation != 7 || !cfg.NetworkEnabled {
		t.Fatalf("restored network identity mismatch: %+v", cfg)
	}
	if cfg.Project.Mode != "" || cfg.User.Mode != "" || len(cfg.HomeFiles) != 0 || !cfg.LeaseUntil.IsZero() {
		t.Fatalf("restore request embedded stale policy, files or lease: %+v", cfg)
	}
}
