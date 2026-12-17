//go:build linux && amd64

package nativesnapshot_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runisle/internal/runtime"
)

// Only the external supervisor can collect host RSS, inspect the Jailer owner and
// prepare corrupt manifest copies. The client runs unprivileged throughout.
func observed(t *testing.T, step string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(os.TempDir(), step), nil, 0600); err != nil {
		t.Fatal(err)
	}
	limit := time.After(30 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(filepath.Dir(os.TempDir()), "ack-"+step)); err == nil {
			return
		}
		select {
		case <-limit:
			t.Fatalf("missing host observation at %s", step)
		case <-time.After(75 * time.Millisecond):
		}
	}
}
func TestNativePowerKVM(t *testing.T) {
	if os.Getenv("RUNISLE_AGENT_POWER_KVM") != "1" {
		t.Skip("isolated Jailer only")
	}
	if os.Geteuid() == 0 {
		t.Fatal("test driver must be unprivileged")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 160*time.Second)
	defer cancel()
	client, info, err := runtime.NewNativeClient(ctx, os.Getenv("RUNISLE_NATIVE_SOCKET"))
	if err != nil || !client.AllowsResidentPause() || !client.AllowsFullSnapshot() {
		t.Fatal("required power modes unavailable")
	}
	splitControl(t, ctx)
	const lifetime = 110 * time.Second
	seed := runtime.Ref{ID: "power-source", CreationKey: "power-source"}
	request := func(id string) runtime.CreateRequest {
		return runtime.CreateRequest{CreationKey: id, BuildRef: info.BuildRef, CPUCount: 1, MemoryMB: 256, Timeout: lifetime}
	}
	probe := func(ref runtime.Ref) {
		t.Helper()
		actual, err := client.Probe(ctx, ref, info.MarkerSHA256)
		if err != nil || !actual.GuestAgentReady || !actual.BuildVerified {
			t.Fatal("Guest was not authenticated", err)
		}
	}
	exec := func(ref runtime.Ref, tag, program string) string {
		t.Helper()
		exit, err := client.Exec(ctx, ref, runtime.Command{Tag: tag, Executable: "/bin/busybox", Args: []string{"sh", "-ec", program}, Directory: "/workspace", Timeout: 5 * time.Second})
		if err != nil || exit.Code != 0 || exit.Truncated {
			t.Fatal("Guest check failed", tag, err)
		}
		return strings.TrimSpace(exit.Stdout)
	}
	original, err := client.Create(ctx, request(seed.ID))
	if err != nil || original.ID != seed.ID {
		t.Fatal("initial VMM creation failed", err)
	}
	probe(seed)
	written, err := client.WriteFile(ctx, seed, "saved.txt", "initial", nil, []byte("source disk"))
	if err != nil {
		t.Fatal(err)
	}
	check := func(ref runtime.Ref) {
		t.Helper()
		file, err := client.ReadFile(ctx, ref, "saved.txt", 0, 1024)
		if err != nil || file.SHA256 != written.SHA256 || string(file.Content) != "source disk" {
			t.Fatal("work disk mismatch", err)
		}
	}
	exec(seed, "before-pause", "printf 'resident data' >/tmp/state-proof")
	observed(t, "live")
	if err := client.SetResidentPause(ctx, seed, true); err != nil {
		t.Fatal(err)
	}
	paused, err := client.Get(ctx, seed)
	if err != nil || paused.State != "paused" || !paused.EndAt.Equal(original.EndAt) {
		t.Fatal("invalid pause receipt", err)
	}
	observed(t, "paused")
	if err := client.SetResidentPause(ctx, seed, false); err != nil {
		t.Fatal(err)
	}
	probe(seed)
	observed(t, "resumed")
	if exec(seed, "after-pause", "/bin/busybox cat /tmp/state-proof") != "resident data" {
		t.Fatal("resume lost tmpfs")
	}
	check(seed)
	const snapshotID = "power-hibernate"
	snapshot, err := client.Hibernate(ctx, seed, snapshotID)
	if err != nil || snapshot.Source != seed || snapshot.SourceRetained || snapshot.Memory.Size != 256<<20 || snapshot.WorkDisk.Size != 128<<20 || snapshot.Release != runtime.NativeFirecrackerVersion || snapshot.Format != "11.0.0" || snapshot.BuildRef != info.BuildRef || !snapshot.Deadline.Equal(original.EndAt) {
		t.Fatal("invalid hibernation receipt", err)
	}
	if cached, err := client.GetSnapshot(ctx, seed, snapshotID); err != nil || cached != snapshot {
		t.Fatal("snapshot read failed", err)
	}
	if cached, err := client.Hibernate(ctx, seed, snapshotID); err != nil || cached != snapshot {
		t.Fatal("hibernate replay failed", err)
	}
	observed(t, "hibernated")
	for _, part := range []string{"format", "release"} {
		id := "power-denied-" + part
		_, err := client.RestoreSnapshot(ctx, "wrong-"+part, request(id))
		var detail *runtime.Error
		if !errors.As(err, &detail) || detail.Code != "SNAPSHOT_INCOMPATIBLE" {
			t.Fatal("incorrect version accepted", part, err)
		}
		if _, err := client.FindCreation(ctx, id); !runtime.IsMissing(err) {
			t.Fatal("incompatible snapshot allocated an incarnation", err)
		}
		t.Logf("invalid_%s=SNAPSHOT_INCOMPATIBLE not_dispatched=true", part)
	}
	observed(t, "rejected")
	fork := runtime.Ref{ID: "power-fork", CreationKey: "power-fork"}
	frozen := runtime.DiskForkSource{Ref: seed, SnapshotID: snapshotID, WorkDisk: snapshot.WorkDisk}
	child, err := client.ForkDisk(ctx, frozen, request(fork.ID))
	if err != nil || child.ID != fork.ID || child.EndAt.After(snapshot.Deadline) {
		t.Fatal("fork failed", err)
	}
	probe(fork)
	check(fork)
	exec(fork, "cold-check", "test ! -e /tmp/state-proof")
	if _, err := client.WriteFile(ctx, fork, "saved.txt", "fork-private", &written.SHA256, []byte("child disk")); err != nil {
		t.Fatal(err)
	}
	if err := client.Kill(ctx, fork); err != nil {
		t.Fatal(err)
	}
	if after, err := client.GetSnapshot(ctx, seed, snapshotID); err != nil || after != snapshot {
		t.Fatal("cold fork altered snapshot", err)
	}
	fresh := runtime.Ref{ID: "power-restore", CreationKey: "power-restore"}
	restored, err := client.RestoreSnapshot(ctx, snapshotID, request(fresh.ID))
	if err != nil || restored.ID != fresh.ID || restored.EndAt.After(snapshot.Deadline) {
		t.Fatal("full restore failed", err)
	}
	probe(fresh)
	observed(t, "restored")
	if _, err := client.ReconnectExec(ctx, fresh, "before-pause"); !runtime.IsMissing(err) {
		t.Fatal("previous execution receipt survived the new identity")
	}
	if exec(fresh, "after-hibernate", "/bin/busybox cat /tmp/state-proof") != "resident data" {
		t.Fatal("restored memory missing")
	}
	check(fresh)
	if prior, err := client.RestoreSnapshot(ctx, snapshotID, request(fresh.ID)); err != nil || prior.ID != fresh.ID {
		t.Fatal("restore receipt not recovered", err)
	}
	_, err = client.RestoreSnapshot(ctx, snapshotID, request("power-second"))
	var consumed *runtime.Error
	if !errors.As(err, &consumed) || consumed.Code != "SNAPSHOT_ALREADY_RESTORED" {
		t.Fatal("memory snapshot reused", err)
	}
	if err := client.Kill(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	observed(t, "released")
	t.Log(fmt.Sprintf("Firecracker=%s snapshot_format=%s ram=%d disk=%d state=%d new_identity=true receipt_replay=true fork_disk_private=true", snapshot.Release, snapshot.Format, snapshot.Memory.Size, snapshot.WorkDisk.Size, snapshot.State.Size))
}
