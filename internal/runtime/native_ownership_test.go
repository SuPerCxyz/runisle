package runtime

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"runisle/internal/guestarchive"
)

func TestNativeExecutableRejectsUntrustedAncestors(t *testing.T) {
	if err := trustedNativePath("/usr/bin", 0, false); err != nil {
		t.Skip("test host has no root-owned canonical /usr/bin")
	}
	parent := t.TempDir()
	name := filepath.Join(parent, "jailer")
	if err := os.WriteFile(name, []byte("test"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0777); err != nil {
		t.Fatal(err)
	}
	if err := trustedNativePath(name, 0, true); err == nil {
		t.Fatal("a path with an untrusted writer was accepted")
	}
	if err := os.Symlink("/usr/bin", filepath.Join(parent, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := trustedNativePath(filepath.Join(parent, "alias"), 0, false); err == nil {
		t.Fatal("a symlink was accepted as a privileged path")
	}
}

func TestNativeRecoveryRejectsForeignClaimsBeforeCleanup(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "claims"), 0700); err != nil {
		t.Fatal(err)
	}
	n := &Native{cfg: NativeConfig{Root: root}, fingerprint: "expected-host"}
	other := &Native{cfg: NativeConfig{Root: root}, fingerprint: "different-host"}
	const id = "foreign-instance"
	if err := other.writeClaim(nativeClaim{Resource: Instance{ID: id, State: "starting"}, Host: other.fingerprint}); err != nil {
		t.Fatal(err)
	}
	if err := n.recoverClaims(context.Background()); err == nil {
		t.Fatal("foreign claim was accepted for Native recovery")
	}
	if _, err := other.loadClaim(id); err != nil {
		t.Fatalf("recovery changed a foreign claim: %v", err)
	}
}

func TestNativeReapRejectsNonCgroupPath(t *testing.T) {
	dir := t.TempDir()
	kill := filepath.Join(dir, "cgroup.kill")
	if err := os.WriteFile(kill, []byte("sentinel"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := reapNativeCgroup(context.Background(), dir); err == nil {
		t.Fatal("ordinary path accepted as a Native cgroup")
	}
	data, err := os.ReadFile(kill)
	if err != nil || string(data) != "sentinel" {
		t.Fatalf("reaper modified non-cgroup data: %q %v", data, err)
	}
}

func TestNativeRecoveryDiskMovesOnceAndRejectsOtherFileOwners(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"recovery", "jail"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	n := &Native{cfg: NativeConfig{Root: root}}
	workspace := NativeWorkspaceOwner{TenantID: "tenant", ProjectID: "project", SandboxID: "sandbox",
		Binding: guestarchive.Binding{WorkspaceID: "workspace", IncarnationID: "incarnation", Generation: 1, LeaseEpoch: 2}}
	jail := filepath.Join(root, "jail")
	source := filepath.Join(jail, "work.ext4")
	target := filepath.Join(root, "recovery", "creation.ext4")
	foreign := filepath.Join(root, "foreign")
	data := []byte("Only this workspace's bytes can move into recovery.")
	if err := os.WriteFile(foreign, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, addLink := range []func(string, string) error{os.Symlink, os.Link} {
		if err := addLink(foreign, source); err != nil {
			t.Fatal(err)
		}
		if _, err := n.preserveWorkspaceDisk(jail, "creation", workspace); err == nil {
			t.Fatal("an aliased disk was accepted")
		}
		if err := os.Remove(source); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(source, data, 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		asset, err := n.preserveWorkspaceDisk(jail, "creation", workspace)
		if err != nil || asset == nil || asset.NativeWorkspaceOwner != workspace || asset.Size != int64(len(data)) {
			t.Fatalf("invalid recovery receipt: %+v %v", asset, err)
		}
	}
	if contents, err := os.ReadFile(target); err != nil || !bytes.Equal(contents, data) {
		t.Fatalf("recovery changed the disk bytes: %v", err)
	}
	if _, err := os.Lstat(source); !os.IsNotExist(err) {
		t.Fatalf("the original drive path still exists: %v", err)
	}
}

func TestNativeObservationYieldsInstanceLockAtHardDeadline(t *testing.T) {
	jail, err := os.MkdirTemp("/tmp", "rn-observe-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(jail)
	listener, err := net.Listen("unix", filepath.Join(jail, "api.sock"))
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	server := http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		started <- struct{}{}
		<-req.Context().Done()
	})}
	defer server.Close()
	go func() { _ = server.Serve(listener) }()
	ref := Ref{ID: "blocked-vmm", CreationKey: "blocked-vmm"}
	vm := &nativeVM{jail: jail, done: make(chan struct{}), instance: Instance{ID: ref.ID, EndAt: time.Now().Add(500 * time.Millisecond)}}
	n := &Native{vms: map[string]*nativeVM{ref.ID: vm}}
	ctx, stop := context.WithTimeout(t.Context(), 4*time.Second)
	defer stop()
	ended := make(chan error, 1)
	go func() {
		_, err := n.Get(ctx, ref)
		ended <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("observation did not reach the blocked VMM")
	}
	select {
	case err := <-ended:
		if !IsUncertain(err) || time.Now().Before(vm.instance.EndAt) {
			t.Fatalf("observation did not end at the hard deadline: %v", err)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("the observation still held the instance lock after the deadline")
	}
}
