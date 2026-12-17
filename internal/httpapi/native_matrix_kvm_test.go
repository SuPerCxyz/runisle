//go:build linux && amd64 && runisle_browser_fixture

package httpapi

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func TestNativeMatrixKVM(t *testing.T) {
	dsn, assets, state := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_ASSETS"), os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_STATE")
	if dsn == "" || assets == "" || state == "" {
		t.Skip("run the Native Playwright fixture script with product verification enabled")
	}
	asset := func(name string) runtime.NativeAsset {
		t.Helper()
		file := filepath.Join(assets, name)
		opened, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		defer opened.Close()
		hash := sha256.New()
		if _, err := io.Copy(hash, opened); err != nil {
			t.Fatal(err)
		}
		return runtime.NativeAsset{Path: file, SHA256: fmt.Sprintf("%x", hash.Sum(nil))}
	}
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Minute)
	defer stop()
	root, err := os.MkdirTemp(state, "m-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	native, err := runtime.NewNativeBrowserFixture(ctx, runtime.NativeConfig{Root: root, Firecracker: asset("firecracker"),
		Kernel: asset("vmlinux"), RootFS: asset("root.ext4"), Scratch: asset("work.ext4"), MarkerSHA256: asset("marker").SHA256,
		MaxVMs: 1, MaxCPUCount: 1, MaxMemoryMB: 1024})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := native.Close(cleanup); err != nil {
			t.Error(err)
		}
	}()
	socket := filepath.Join(root, "host.sock")
	hostContext, stopHost := context.WithCancel(ctx)
	hostDone := make(chan error, 1)
	go func() { hostDone <- native.ServeHost(hostContext, socket, os.Getuid(), os.Getgid()) }()
	defer func() {
		stopHost()
		if err := <-hostDone; err != nil {
			t.Error(err)
		}
	}()
	var guest *runtime.NativeClient
	var info runtime.NativeDescription
	connect, done := context.WithTimeout(ctx, 4*time.Second)
	defer done()
	waitMatrixCondition(t, connect, func() bool {
		guest, info, err = runtime.ConnectNativeBrowserFixture(connect, socket)
		return err == nil
	})
	binding := platform.RuntimeBinding{InstanceID: "native-kvm-matrix", TemplateRevisionID: "native-kvm-matrix-image", BuildRef: info.BuildRef,
		BuildMarkerSHA256: info.MarkerSHA256, CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker",
			KernelDigest: "sha256:" + info.KernelSHA256, RootFSDigest: "sha256:" + info.RootFSSHA256,
			GuestAgentDigest: "sha256:" + asset("guest-agent").SHA256, FirecrackerVersion: runtime.NativeFirecrackerVersion}}
	t.Logf("Firecracker=%s kernel_sha256=%s root_sha256=%s", runtime.NativeFirecrackerVersion, info.KernelSHA256, info.RootFSSHA256)
	monitor, stopMonitor := context.WithCancel(ctx)
	monitored := make(chan struct{})
	go func() {
		defer close(monitored)
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		seen := map[string]bool{}
		for {
			select {
			case <-monitor.Done():
				return
			case <-ticker.C:
				for _, message := range runtime.NativeBrowserFixtureBootFailures(native) {
					if !seen[message] {
						t.Log(message)
						seen[message] = true
					}
				}
			}
		}
	}()
	defer func() { stopMonitor(); <-monitored }()
	t.Run("REST_and_MCP", func(t *testing.T) { exerciseNativeMatrix(t, ctx, dsn, binding, guest) })
	left, err := os.ReadDir(filepath.Join(root, "vms"))
	if err != nil || len(left) != 0 {
		t.Errorf("Native KVM instance directories remain: %v %v", left, err)
	}
}

func TestNativeRuntimeCatalogKVM(t *testing.T) {
	dsn, assets := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_NATIVE_SMOKE_ASSETS")
	if dsn == "" || assets == "" {
		t.Skip("use the Native smoke script with catalog verification enabled")
	}
	asset := func(name string) runtime.NativeAsset {
		file := filepath.Join(assets, name)
		opened, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.New()
		if n, err := io.Copy(hash, opened); err != nil || n == 0 {
			opened.Close()
			t.Fatalf("hash fixture %s: %v", name, err)
		}
		if err := opened.Close(); err != nil {
			t.Fatal(err)
		}
		return runtime.NativeAsset{Path: file, SHA256: fmt.Sprintf("%x", hash.Sum(nil))}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	commonGuest, kernel, work, binary := asset("guest-agent"), asset("vmlinux"), asset("work.ext4"), asset("firecracker")
	var bindings []platform.RuntimeBinding
	var markers []string
	for _, version := range []string{"a", "b"} {
		marker, rootfs := asset("marker-"+version), asset("root-"+version+".ext4")
		contents, err := os.ReadFile(marker.Path)
		if err != nil {
			t.Fatal(err)
		}
		markers = append(markers, string(contents))
		state, err := os.MkdirTemp("/tmp", "rm-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(state) })
		guest, err := runtime.NewNativeBrowserFixture(ctx, runtime.NativeConfig{Root: state, Firecracker: binary,
			Kernel: kernel, RootFS: rootfs, Scratch: work, MarkerSHA256: marker.SHA256, MaxVMs: 1, MaxCPUCount: 1, MaxMemoryMB: 512})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := guest.Close(cleanup); err != nil {
				t.Error(err)
			}
		})
		hostCtx, stop := context.WithCancel(ctx)
		socket := filepath.Join(state, "host.sock")
		done := make(chan error, 1)
		go func() { done <- guest.ServeHost(hostCtx, socket, os.Getuid(), os.Getgid()) }()
		t.Cleanup(func() {
			stop()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		var client *runtime.NativeClient
		var info runtime.NativeDescription
		readyCtx, stopReady := context.WithTimeout(ctx, 3*time.Second)
		waitMatrixCondition(t, readyCtx, func() bool {
			client, info, err = runtime.ConnectNativeBrowserFixture(readyCtx, socket)
			return err == nil
		})
		stopReady()
		bindings = append(bindings, platform.RuntimeBinding{InstanceID: "native-kvm-" + version, TemplateRevisionID: "image-kvm-" + version,
			BuildRef: info.BuildRef, BuildMarkerSHA256: info.MarkerSHA256, Provider: client, CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker",
				KernelDigest: "sha256:" + info.KernelSHA256, RootFSDigest: "sha256:" + info.RootFSSHA256,
				GuestAgentDigest: "sha256:" + commonGuest.SHA256, FirecrackerVersion: runtime.NativeFirecrackerVersion}})
	}
	if bindings[0].BuildRef == bindings[1].BuildRef || bindings[0].Provider.Fingerprint() == bindings[1].Provider.Fingerprint() {
		t.Fatal("catalog fixture did not start two immutable builds with independent managers")
	}
	exerciseNativeCatalog(t, dsn, bindings, markers)
}
