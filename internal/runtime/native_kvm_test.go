package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"runisle/internal/guestarchive"
	"runisle/internal/nativeguest"
)

func TestNativeKVM(t *testing.T) {
	assets := os.Getenv("RUNISLE_NATIVE_SMOKE_ASSETS")
	if assets == "" {
		t.Skip("use scripts/test-native-kvm.sh for an isolated real Guest")
	}
	var affinity unix.CPUSet
	if err := unix.SchedGetaffinity(0, &affinity); err != nil {
		t.Fatal(err)
	}
	if affinity.Count() != 1 {
		t.Fatal("run the nested KVM smoke with one host CPU assigned")
	}
	asset := func(name string) NativeAsset {
		t.Helper()
		path := filepath.Join(assets, name)
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		sum := sha256.New()
		if _, err := io.Copy(sum, file); err != nil {
			t.Fatal(err)
		}
		return NativeAsset{Path: path, SHA256: hex.EncodeToString(sum.Sum(nil))}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	root, err := os.MkdirTemp("/tmp", "rn-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	n, err := newNative(ctx, NativeConfig{Root: root, Firecracker: asset("firecracker"),
		Kernel: asset("vmlinux"), RootFS: asset("root.ext4"), Scratch: asset("work.ext4"),
		MarkerSHA256: asset("marker").SHA256, MaxVMs: 1, MaxCPUCount: 1, MaxMemoryMB: 192,
		ResidentPause: os.Getenv("RUNISLE_NATIVE_SMOKE_PAUSE") == "1"}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		settle, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := n.Close(settle); err != nil {
			t.Error(err)
		}
	}()
	control := filepath.Join(root, "host.sock")
	hostCtx, stopHost := context.WithCancel(ctx)
	hostDone := make(chan error, 1)
	go func() { hostDone <- n.ServeHost(hostCtx, control, os.Getuid(), os.Getgid()) }()
	defer func() {
		stopHost()
		if err := <-hostDone; err != nil {
			t.Error(err)
		}
	}()
	var client *NativeClient
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		client, _, err = newNativeClient(ctx, control, uint32(os.Getuid()))
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal("Host Agent socket:", err)
	}
	if _, _, err := newNativeClient(ctx, control, uint32(os.Getuid())+1); err == nil {
		t.Fatal("Host Agent accepted a mismatched server peer identity")
	}
	ref := Ref{ID: "smoke-native", CreationKey: "smoke-native"}
	binding := guestarchive.Binding{WorkspaceID: "workspace", IncarnationID: "incarnation", Generation: 1, LeaseEpoch: 4}
	instance, err := client.Create(ctx, CreateRequest{BuildRef: n.BuildRef(), CreationKey: ref.CreationKey, Timeout: time.Minute,
		NativeWorkspace: &NativeWorkspaceOwner{TenantID: "tenant", ProjectID: "project", SandboxID: "sandbox", Binding: binding}})
	if err != nil || instance.ID != ref.ID {
		t.Fatalf("boot: %v", err)
	}
	vm, err := n.lookup(ref)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			vm.log.mu.Lock()
			defer vm.log.mu.Unlock()
			t.Logf("Guest serial:\n%s", vm.log.data)
		}
	})
	probeCtx, stop := context.WithTimeout(ctx, 12*time.Second)
	ready, err := client.Probe(probeCtx, ref, n.cfg.MarkerSHA256)
	stop()
	if err != nil || !ready.GuestAgentReady || !ready.BuildVerified || ready.GuestAgentVersion != nativeguest.Version {
		t.Fatalf("Guest readiness %v: %v", ready, err)
	}
	if _, err := client.Get(ctx, Ref{ID: ref.ID, CreationKey: "wrong-owner"}); !IsMissing(err) {
		t.Fatal("accepted mismatched ownership")
	}
	var stage bytes.Buffer
	stream := tar.NewWriter(&stage)
	dataFromCheckpoint := bytes.Repeat([]byte("persisted checkpoint\n"), 100000)
	if err := stream.WriteHeader(&tar.Header{Name: "nested/checkpoint", Mode: 0640, Size: int64(len(dataFromCheckpoint))}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write(dataFromCheckpoint); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(stage.Bytes())
	checkpoint := guestarchive.Receipt{Binding: binding, Size: int64(stage.Len()), SHA256: hex.EncodeToString(hash[:])}
	if receipt, err := client.ImportWorkspace(ctx, ref, checkpoint, bytes.NewReader(stage.Bytes())); err != nil || receipt != checkpoint {
		t.Fatalf("real Guest import: %+v %v", receipt, err)
	}
	if receipt, err := client.ImportWorkspace(ctx, ref, checkpoint, bytes.NewReader(stage.Bytes())); err != nil || receipt != checkpoint {
		t.Fatalf("immutable checkpoint replay: %+v %v", receipt, err)
	}
	execGuest := func(tag string, args ...string) (Exit, error) {
		return client.Exec(ctx, ref, Command{Executable: "/bin/busybox", Args: args,
			Directory: nativeguest.Workspace, Timeout: 4 * time.Second, Tag: tag})
	}
	exit, err := execGuest("verify-identity", "id", "-u")
	if err != nil || exit.Code != 0 || strings.TrimSpace(exit.Stdout) != "1000" || exit.PID == 0 {
		t.Fatalf("non-root argv did not run: %+v %v", exit, err)
	}
	t.Logf("real Guest version=%s uid=%s pid=%d", ready.GuestAgentVersion, strings.TrimSpace(exit.Stdout), exit.PID)
	exit, err = execGuest("verify-checkpoint", "wc", "-c", "nested/checkpoint")
	if err != nil || exit.Code != 0 || !strings.HasPrefix(strings.TrimSpace(exit.Stdout), strconv.Itoa(len(dataFromCheckpoint))+" ") {
		t.Fatalf("materialized file not readable by Guest: %+v %v", exit, err)
	}
	var exported bytes.Buffer
	bound := binding
	bound.Generation++
	export, err := client.ExportWorkspace(ctx, ref, bound, []string{"nested/checkpoint"}, &exported)
	if err != nil || export.Binding != bound || export.Size != checkpoint.Size || export.SHA256 != checkpoint.SHA256 || !bytes.Equal(exported.Bytes(), stage.Bytes()) {
		t.Fatalf("real Guest export: %+v %v", export, err)
	}
	bound.LeaseEpoch++
	if _, err := client.ExportWorkspace(ctx, ref, bound, []string{"nested/checkpoint"}, io.Discard); err == nil || !strings.Contains(err.Error(), "SYNC_CONFLICT") {
		t.Fatalf("stale transfer binding accepted: %v", err)
	}
	t.Logf("verified Workspace checkpoint import and export size=%d sha256=%s", export.Size, export.SHA256)
	data := []byte("runisle workspace bytes\n")
	written, err := client.WriteFile(ctx, ref, "hello", "write-hello", nil, data)
	if err != nil || written.Size != int64(len(data)) {
		t.Fatalf("write: %+v %v", written, err)
	}
	duplicate, err := client.WriteFile(ctx, ref, "hello", "write-hello", nil, data)
	if err != nil || duplicate.SHA256 != written.SHA256 {
		t.Fatalf("idempotent write: %+v %v", duplicate, err)
	}
	if _, err := client.WriteFile(ctx, ref, "hello", "write-conflict", nil, []byte("changed")); err == nil {
		t.Fatal("create-only write replaced existing bytes")
	}
	read, err := client.ReadFile(ctx, ref, "hello", 0, 1024)
	if err != nil || string(read.Content) != string(data) || read.SHA256 != written.SHA256 {
		t.Fatalf("read: %+v %v", read, err)
	}
	exit, err = execGuest("verify-bytes", "cat", "hello")
	if err != nil || exit.Code != 0 || exit.Stdout != string(data) {
		t.Fatalf("Guest disk did not contain API bytes: %+v %v", exit, err)
	}
	if _, err := execGuest("symlink", "ln", "-s", "/etc/passwd", "escape"); err != nil {
		t.Fatal(err)
	}
	if _, err := client.ReadFile(ctx, ref, "escape", 0, 100); err == nil {
		t.Fatal("Guest allowed a file path through an escaping symlink")
	}
	if _, err := client.ReadFile(ctx, ref, "../etc/passwd", 0, 100); err == nil {
		t.Fatal("Guest allowed path traversal")
	}
	exit, err = client.Exec(ctx, ref, Command{Executable: "/bin/busybox", Directory: nativeguest.Workspace,
		Timeout: time.Second, Tag: "timeout-tree", Args: []string{"sh", "-ec",
			"busybox setsid busybox sleep 30 >/dev/null 2>&1 & echo $! > child.pid; exec busybox sleep 30"}})
	if err != nil || !exit.TimedOut {
		t.Fatalf("Guest did not report command timeout: %+v %v", exit, err)
	}
	exit, err = execGuest("verify-reap", "sh", "-ec", "test ! -e /proc/$(busybox cat child.pid)")
	if err != nil || exit.Code != 0 {
		t.Fatalf("Guest retained a session-detached process: %+v %v", exit, err)
	}
	t.Log("Guest cgroup reaped the session-detached child after timeout")
	pid := vm.command.Process.Pid
	if n.AllowsResidentPause() {
		if err := client.SetResidentPause(ctx, ref, true); err != nil {
			t.Fatal(err)
		}
		paused, err := client.Get(ctx, ref)
		if err != nil || paused.State != "paused" {
			t.Fatalf("pause state: %+v %v", paused, err)
		}
		if _, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pid))); err != nil {
			t.Fatal("VMM did not remain resident:", err)
		}
		if err := client.SetResidentPause(ctx, ref, false); err != nil {
			t.Fatal(err)
		}
		resumeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		_, err = client.Connect(resumeCtx, ref, 0)
		cancel()
		if err != nil {
			t.Fatal("resident resume Guest reconnect:", err)
		}
		afterResume, err := client.ReadFile(ctx, ref, "hello", 0, 1024)
		if err != nil || afterResume.SHA256 != written.SHA256 || vm.command.Process.Pid != pid {
			t.Fatalf("resident resume lost Guest bytes or process: %+v %v", afterResume, err)
		}
		exit, err = execGuest("verify-resumed-exec", "cat", "hello")
		if err != nil || exit.Code != 0 || exit.Stdout != string(data) {
			t.Fatalf("Guest execution failed after resident resume: %+v %v", exit, err)
		}
		t.Logf("Firecracker %s pid=%d remained resident across pause and resume", NativeFirecrackerVersion, pid)
	}
	if err := client.Kill(ctx, ref); err != nil {
		t.Fatal(err)
	}
	final, err := client.Get(ctx, ref)
	if err != nil || final.State != "stopped" {
		t.Fatalf("terminal receipt: %+v %v", final, err)
	}
	if _, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pid))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("VMM PID %d was not reaped: %v", pid, err)
	}
	if _, err := os.Stat(vm.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private per-VM resources were retained: %v", err)
	}
	t.Logf("VMM pid=%d reaped after kill, scratch and sockets removed, file sha256=%s", pid, written.SHA256)
}
