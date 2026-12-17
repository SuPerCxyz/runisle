//go:build linux && amd64

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNativePlaywrightFixture(t *testing.T) {
	assets := os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_ASSETS")
	state := os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_STATE")
	if assets == "" || state == "" {
		t.Skip("use scripts/test-native-playwright.sh")
	}
	asset := func(name string) NativeAsset {
		t.Helper()
		path := filepath.Join(assets, name)
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		digest := sha256.New()
		if _, err := io.Copy(digest, f); err != nil {
			t.Fatal(err)
		}
		return NativeAsset{Path: path, SHA256: hex.EncodeToString(digest.Sum(nil))}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	root, err := os.MkdirTemp(state, "vm-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	n, err := newNative(ctx, NativeConfig{Root: root, Firecracker: asset("firecracker"),
		Kernel: asset("vmlinux"), RootFS: asset("root.ext4"), Scratch: asset("work.ext4"),
		MarkerSHA256: asset("marker").SHA256, MaxVMs: 1, MaxCPUCount: 1, MaxMemoryMB: 1024}, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		deadline, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := n.Close(deadline); err != nil {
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
	ref := Ref{ID: "native-playwright", CreationKey: "native-playwright"}
	if _, err := client.Create(ctx, CreateRequest{CreationKey: ref.CreationKey, BuildRef: n.BuildRef(), CPUCount: 1, MemoryMB: 1024, Timeout: 3 * time.Minute}); err != nil {
		t.Fatal(err)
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
	readyCtx, stop := context.WithTimeout(ctx, 20*time.Second)
	ready, err := client.Probe(readyCtx, ref, n.cfg.MarkerSHA256)
	stop()
	if err != nil || !ready.GuestAgentReady || !ready.BuildVerified || ready.GuestAgentSHA256 == "" {
		t.Fatalf("Guest readiness %+v: %v", ready, err)
	}
	t.Logf("Verified Guest Agent %s sha256=%s VMM pid=%d", ready.GuestAgentVersion, ready.GuestAgentSHA256, vm.command.Process.Pid)
	if _, err := ObserveNativeBrowser(ctx, client, NativeBrowserFixtureSpec{Ref: ref, BuildMarkerSHA256: n.cfg.MarkerSHA256,
		GuestAgentSHA256: strings.Repeat("f", 64), ExecutionTag: "wrong-agent", Engine: "chromium", Version: "151.0.7922.34", Framework: "1.62.0"}); err == nil {
		t.Fatal("Browser observation accepted the wrong Guest Agent digest.")
	}
	for _, expected := range []struct{ name, version string }{{"chromium", "151.0.7922.34"}, {"firefox", "153.0"}, {"webkit", "26.5"}} {
		t.Run(expected.name, func(t *testing.T) {
			runCtx, stop := context.WithTimeout(ctx, 34*time.Second)
			defer stop()
			proof, err := ObserveNativeBrowser(runCtx, client, NativeBrowserFixtureSpec{Ref: ref, BuildMarkerSHA256: n.cfg.MarkerSHA256,
				GuestAgentSHA256: asset("guest-agent").SHA256, ExecutionTag: "browser-" + expected.name, Framework: "1.62.0",
				Engine: expected.name, Version: expected.version})
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(proof)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s", data)
		})
	}
	if err := client.Kill(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join("/proc", strconv.Itoa(vm.command.Process.Pid))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("VMM cleanup was not observed: %v", err)
	}
	if _, err := os.Stat(vm.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Guest work disk and sockets were not removed: %v", err)
	}
}
