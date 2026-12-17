package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestNativeSnapshotNetworkedManifestCompatibility(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	legacy := NativeSnapshot{ID: "snapshot-legacy", Source: Ref{ID: "sandbox-legacy"}, Host: "host", BuildRef: "sha256:build", CreatedAt: now}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a manifest written before the Networked field existed.
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "Networked")
	delete(fields, "networked")
	oldRaw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var old NativeSnapshot
	if err := json.Unmarshal(oldRaw, &old); err != nil || old.Networked || old.ID != legacy.ID {
		t.Fatalf("legacy manifest changed: %+v %v", old, err)
	}

	networked := legacy
	networked.Networked = true
	raw, err = json.Marshal(networked)
	if err != nil {
		t.Fatal(err)
	}
	var decoded NativeSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil || !decoded.Networked || !sameSnapshot(decoded, networked) {
		t.Fatalf("networked manifest did not round trip: %+v %v", decoded, err)
	}
	if sameSnapshot(decoded, legacy) {
		t.Fatal("networked and non-networked manifests compared equal")
	}
}

func TestSnapshotGuestStateAndRestoreConfig(t *testing.T) {
	if managed, networked := snapshotGuestState(nil); managed || networked {
		t.Fatal("unconfigured Guest reported managed state")
	}
	if networked, err := snapshotCaptureState(nil); err != nil || networked {
		t.Fatalf("unconfigured capture state mismatch: %v %v", networked, err)
	}

	managedSettings := &guestSettings{files: "managed-file-hash"}
	if managed, networked := snapshotGuestState(managedSettings); !managed || networked {
		t.Fatal("managed HOME files were not detected")
	}
	if _, err := snapshotCaptureState(managedSettings); err == nil {
		t.Fatal("capture accepted managed HOME files")
	} else {
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "UNSUPPORTED_CAPABILITY" || problem.Status != 422 {
			t.Fatalf("managed file capture error mismatch: %v", err)
		}
	}

	networkSettings := &guestSettings{gateway: &nativeGateway{}}
	if managed, networked := snapshotGuestState(networkSettings); managed || !networked {
		t.Fatal("outbound-only Guest was not detected as networked")
	}
	if networked, err := snapshotCaptureState(networkSettings); err != nil || !networked {
		t.Fatalf("outbound-only capture state rejected: %v %v", networked, err)
	}

	identity := GuestConfig{TenantID: "tenant-1", ProjectID: "project-1", SandboxID: "sandbox-1", Generation: 2, NetworkEnabled: true}
	networkedSnapshot := NativeSnapshot{Networked: true}
	legacySnapshot := NativeSnapshot{}
	if err := validateSnapshotRestoreConfig(legacySnapshot, CreateRequest{}); err != nil {
		t.Fatal("legacy restore without config rejected", err)
	}
	for _, invalid := range []CreateRequest{
		{Config: &identity},
		{Config: &GuestConfig{TenantID: "tenant-1", ProjectID: "project-1", SandboxID: "sandbox-1", Generation: 1}},
		{Config: &GuestConfig{TenantID: "tenant-1", ProjectID: "project-1", SandboxID: "sandbox-1", Generation: 0, NetworkEnabled: true}},
		{Config: &GuestConfig{TenantID: "tenant-1", ProjectID: "project-1", SandboxID: "sandbox-1", Generation: 1, NetworkEnabled: true, HomeFiles: []HomeFile{{Path: ".gitconfig"}}}},
	} {
		if err := validateSnapshotRestoreConfig(legacySnapshot, invalid); err == nil {
			t.Fatalf("legacy snapshot accepted request config: %+v", invalid)
		}
	}
	if err := validateSnapshotRestoreConfig(networkedSnapshot, CreateRequest{}); err == nil {
		t.Fatal("networked snapshot accepted missing config")
	}
	for _, invalid := range []CreateRequest{
		{Config: &GuestConfig{TenantID: "tenant-1", ProjectID: "project-1", SandboxID: "sandbox-1", Generation: 1}},
		{Config: &GuestConfig{TenantID: "bad/id", ProjectID: "project-1", SandboxID: "sandbox-1", Generation: 1, NetworkEnabled: true}},
		{Config: &GuestConfig{TenantID: "tenant-1", ProjectID: "project-1", SandboxID: "sandbox-1", Generation: 1, NetworkEnabled: true, HomeFiles: []HomeFile{{Path: ".gitconfig"}}}},
	} {
		if err := validateSnapshotRestoreConfig(networkedSnapshot, invalid); err == nil {
			t.Fatalf("networked snapshot accepted invalid request config: %+v", invalid)
		}
	}
	if err := validateSnapshotRestoreConfig(networkedSnapshot, CreateRequest{Config: &identity}); err != nil {
		t.Fatal("valid networked restore config rejected", err)
	}
}

func TestSnapshotLoadBodyNetworkOverrides(t *testing.T) {
	legacy := snapshotLoadBody(false)
	if _, exists := legacy["network_overrides"]; exists {
		t.Fatal("legacy snapshot load injected network overrides")
	}
	networked := snapshotLoadBody(true)
	overrides, ok := networked["network_overrides"].([]map[string]string)
	if !ok || len(overrides) != 1 || overrides[0]["iface_id"] != "eth0" || overrides[0]["host_dev_name"] != tapDevice {
		t.Fatalf("networked snapshot load overrides mismatch: %+v", networked["network_overrides"])
	}
}

func TestPrepareRestoreNetworkRequiresManagedEgress(t *testing.T) {
	n := &Native{direct: true, cfg: NativeConfig{Root: t.TempDir()}}
	vm := &nativeVM{slot: 0}
	cfg := GuestConfig{TenantID: "tenant-1", ProjectID: "project-1", SandboxID: "sandbox-1", Generation: 1, NetworkEnabled: true}
	if err := n.prepareRestoreNetwork(context.Background(), vm, cfg); err == nil || vm.settings != nil {
		t.Fatalf("direct host accepted managed egress restore: %v", err)
	}
}
