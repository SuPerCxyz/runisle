package runtime

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"runisle/internal/nativeguest"
)

func TestNativeFullSnapshotKVM(t *testing.T) {
	assets := os.Getenv("RUNISLE_NATIVE_SMOKE_ASSETS")
	if assets == "" {
		t.Skip("use scripts/test-native-kvm.sh with RUNISLE_NATIVE_SMOKE_SNAPSHOT=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 46*time.Second)
	defer cancel()
	root, err := os.MkdirTemp("/tmp", "rs-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	asset := func(name string) NativeAsset { return snapshotTestAsset(t, filepath.Join(assets, name)) }
	n, err := newNative(ctx, NativeConfig{Root: root, Firecracker: asset("firecracker"), Kernel: asset("vmlinux"),
		RootFS: asset("root.ext4"), Scratch: asset("work.ext4"), MarkerSHA256: asset("marker").SHA256,
		MaxVMs: 1, MaxCPUCount: 1, MaxMemoryMB: 192, ResidentPause: true, FullSnapshot: true}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		if err := n.Close(cleanup); err != nil {
			t.Error(err)
		}
	}()
	ctxHost, stopHost := context.WithCancel(ctx)
	hostDone := make(chan error, 1)
	socket := filepath.Join(root, "host.sock")
	go func() { hostDone <- n.ServeHost(ctxHost, socket, os.Getuid(), os.Getgid()) }()
	defer func() {
		stopHost()
		if err := <-hostDone; err != nil {
			t.Error(err)
		}
	}()
	var client *NativeClient
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		client, _, err = newNativeClient(ctx, socket, uint32(os.Geteuid()))
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || client == nil || !client.AllowsFullSnapshot() {
		t.Fatalf("Native Host Agent: %v", err)
	}
	oldRef := Ref{ID: "snapshot-source", CreationKey: "snapshot-source"}
	if _, err := n.Create(ctx, CreateRequest{BuildRef: n.BuildRef(), CreationKey: oldRef.ID, Timeout: time.Minute}); err != nil {
		t.Fatal(err)
	}
	old, err := n.lookup(oldRef)
	if err != nil {
		t.Fatal(err)
	}
	snapshotTestLogs(t, old)
	if _, err := n.Probe(ctx, oldRef, n.cfg.MarkerSHA256); err != nil {
		t.Fatal(err)
	}
	const diskText = "independent disk revision"
	written, err := n.WriteFile(ctx, oldRef, "checkpoint.txt", "disk-before-snapshot", nil, []byte(diskText))
	if err != nil {
		t.Fatal(err)
	}
	command := func(ref Ref, tag string, args ...string) Exit {
		t.Helper()
		exit, err := n.Exec(ctx, ref, Command{Tag: tag, Executable: "/bin/busybox", Directory: nativeguest.Workspace, Timeout: 4 * time.Second, Args: args})
		if err != nil || exit.Code != 0 {
			t.Fatalf("Guest %s: %+v %v", tag, exit, err)
		}
		return exit
	}
	command(oldRef, "memory-before-snapshot", "sh", "-ec", "printf 'guest tmpfs survived' > /tmp/runisle-snapshot-marker")
	const snapshotID = "smoke-snapshot"
	oldPID := old.command.Process.Pid
	snapshot, err := client.Hibernate(ctx, oldRef, snapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Source != oldRef || snapshot.Memory.Size != 192<<20 || snapshot.WorkDisk.Size != 32<<20 || snapshot.Format != "11.0.0" {
		t.Fatalf("unexpected snapshot manifest: %+v", snapshot)
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(oldPID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("source process was not reclaimed", err)
	}
	if _, err := os.Stat(old.jail); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("source jail was not reclaimed", err)
	}
	if prior, err := client.Hibernate(ctx, oldRef, snapshotID); err != nil || prior.ID != snapshot.ID || prior.Memory != snapshot.Memory {
		t.Fatalf("hibernate receipt was not recovered: %+v %v", prior, err)
	}
	if prior, err := client.GetSnapshot(ctx, oldRef, snapshotID); err != nil || prior != snapshot {
		t.Fatalf("stop and snapshot evidence could not be confirmed: %+v %v", prior, err)
	}
	directory, err := n.snapshotDirectory(snapshotID)
	if err != nil {
		t.Fatal(err)
	}
	saved := filepath.Join(directory, "work.ext4")
	if err := os.Rename(saved, saved+".held"); err != nil {
		t.Fatal(err)
	}
	newRef := Ref{ID: "snapshot-restore", CreationKey: "snapshot-restore"}
	request := CreateRequest{BuildRef: n.BuildRef(), CreationKey: newRef.ID, Timeout: time.Minute}
	var unavailable *Error
	if _, err := client.RestoreSnapshot(ctx, snapshotID, request); !errors.As(err, &unavailable) || unavailable.Code != "SNAPSHOT_ARTIFACT_UNAVAILABLE" {
		t.Fatalf("missing backing file was not rejected: %v", err)
	}
	if err := os.Rename(saved+".held", saved); err != nil {
		t.Fatal(err)
	}
	source := DiskForkSource{Ref: oldRef, SnapshotID: snapshot.ID, WorkDisk: snapshot.WorkDisk}
	childRef := Ref{ID: "cold-clone", CreationKey: "cold-clone"}
	cloneRequest := CreateRequest{BuildRef: n.BuildRef(), CreationKey: childRef.ID, Timeout: time.Minute, CPUCount: snapshot.CPUCount, MemoryMB: snapshot.MemoryMB}
	mismatch := source
	mismatch.WorkDisk.Size++
	if _, err := client.ForkDisk(ctx, mismatch, cloneRequest); !WasNotDispatched(err) {
		t.Fatal("mismatched work disk reached the VMM")
	}
	child, err := client.ForkDisk(ctx, source, cloneRequest)
	if err != nil || child.ID != childRef.ID || child.EndAt.After(snapshot.Deadline) {
		t.Fatal("cold disk clone failed", err)
	}
	if _, err := client.Probe(ctx, childRef, n.cfg.MarkerSHA256); err != nil {
		t.Fatal(err)
	}
	command(childRef, "no-inherited-memory", "sh", "-ec", "test ! -e /tmp/runisle-snapshot-marker")
	childFile, err := n.ReadFile(ctx, childRef, "checkpoint.txt", 0, 1024)
	if err != nil || childFile.SHA256 != written.SHA256 {
		t.Fatal("child did not inherit the frozen work disk", err)
	}
	if _, err := n.WriteFile(ctx, childRef, "checkpoint.txt", "change-cold-disk", &written.SHA256, []byte("child only")); err != nil {
		t.Fatal(err)
	}
	if err := client.Kill(ctx, childRef); err != nil {
		t.Fatal(err)
	}
	if prior, err := client.GetSnapshot(ctx, oldRef, snapshotID); err != nil || prior != snapshot {
		t.Fatal("child changed source snapshot", err)
	}
	restored, err := client.RestoreSnapshot(ctx, snapshotID, request)
	if err != nil {
		t.Fatal(err)
	}
	if restored.ID != newRef.ID || restored.EndAt.After(snapshot.Deadline) {
		t.Fatalf("restore changed instance identity or extended its hard deadline: %+v", restored)
	}
	newVM, err := n.lookup(newRef)
	if err != nil {
		t.Fatal(err)
	}
	snapshotTestLogs(t, newVM)
	if prior, err := client.RestoreSnapshot(ctx, snapshotID, request); err != nil || prior.ID != newRef.ID {
		t.Fatalf("restore receipt was not recovered: %+v %v", prior, err)
	}
	cloneRequest.CreationKey = "clone-after-restore"
	if _, err := client.ForkDisk(ctx, source, cloneRequest); !WasNotDispatched(err) {
		t.Fatal("consumed memory snapshot was cloned")
	}
	request.CreationKey = "duplicate-restore"
	if _, err := client.RestoreSnapshot(ctx, snapshotID, request); !errors.As(err, &unavailable) || unavailable.Code != "SNAPSHOT_ALREADY_RESTORED" {
		t.Fatalf("consumed memory could be restored again: %v", err)
	}
	if _, err := n.ReconnectExec(ctx, newRef, "memory-before-snapshot"); !IsMissing(err) {
		t.Fatalf("old execution receipt attached to new identity: %v", err)
	}
	if output := command(newRef, "verify-memory", "cat", "/tmp/runisle-snapshot-marker"); strings.TrimSpace(output.Stdout) != "guest tmpfs survived" {
		t.Fatal("Guest memory-backed bytes were not restored")
	}
	file, err := n.ReadFile(ctx, newRef, "checkpoint.txt", 0, 1024)
	if err != nil || file.SHA256 != written.SHA256 || string(file.Content) != diskText {
		t.Fatalf("disk state was not restored: %+v %v", file, err)
	}
	if _, err := n.WriteFile(ctx, newRef, "checkpoint.txt", "write-restored-disk", &file.SHA256, []byte("new incarnation")); err != nil {
		t.Fatal(err)
	}
	if persisted, err := inspectSnapshotAsset(ctx, saved, false); err != nil || persisted != snapshot.WorkDisk {
		t.Fatalf("snapshot backing artifact changed: %+v %v", persisted, err)
	}
	newPID := newVM.command.Process.Pid
	if oldPID == newPID {
		t.Fatalf("restored from the same process: %d", newPID)
	}
	if err := n.Kill(ctx, newRef); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(newPID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("restored process was not reclaimed", err)
	}
	t.Logf("Full snapshot source PID=%d restored PID=%d memory SHA256=%s vmstate SHA256=%s disk SHA256=%s", oldPID, newPID, snapshot.Memory.SHA256, snapshot.State.SHA256, snapshot.WorkDisk.SHA256)
}

func snapshotTestAsset(t *testing.T, name string) NativeAsset {
	t.Helper()
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return NativeAsset{Path: name, SHA256: fmt.Sprintf("%x", h.Sum(nil))}
}

func snapshotTestLogs(t *testing.T, vm *nativeVM) {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			vm.log.mu.Lock()
			defer vm.log.mu.Unlock()
			t.Logf("VMM %s serial:\n%s", vm.instance.ID, vm.log.data)
		}
	})
}
