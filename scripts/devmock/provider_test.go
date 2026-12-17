package devmock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func request() runtime.CreateRequest {
	return runtime.CreateRequest{BuildRef: Build, CreationKey: "example", CPUCount: 1, MemoryMB: 128, Timeout: time.Minute}
}

func setup(t *testing.T, lose bool) *MockProvider {
	t.Helper()
	mock, err := New(true, lose)
	if err != nil {
		t.Fatal(err)
	}
	return mock
}

func expect(t *testing.T, err error, code string) {
	t.Helper()
	var problem *runtime.Error
	if !errors.As(err, &problem) || problem.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

func TestExplicitDevelopmentBoundary(t *testing.T) {
	ctx := t.Context()
	mock, err := New(false, false)
	if mock != nil {
		t.Fatal("unexpected implicit initialization")
	}
	expect(t, err, "MOCK_DISABLED")
	var zero MockProvider
	expect(t, zero.VerifyScope(ctx), "MOCK_DISABLED")
	_, err = zero.Create(ctx, request())
	expect(t, err, "MOCK_DISABLED")
	var provider runtime.Provider = setup(t, false)
	if provider.Kind() != Kind || provider.Fingerprint() == "" || runtime.GuestWorkspaceAvailable(provider) {
		t.Fatal("invalid development capabilities")
	}
	// Exercise the public production registration code before any schema or database access.
	var service platform.Service
	binding := platform.RuntimeBinding{
		TenantID: "fixture", InstanceID: "sim", TemplateRevisionID: "template",
		BuildRef: "example:00000000-0000-0000-0000-000000000000", BuildMarkerSHA256: strings.Repeat("0", 64), Provider: provider,
	}
	var rejected *platform.Error
	if err = service.ConfigureRuntime(ctx, binding); !errors.As(err, &rejected) || rejected.Code != "INVALID_ARGUMENT" || rejected.Message != "The runtime provider is invalid." {
		t.Fatalf("production accepted an unsupported provider kind: %v", err)
	}
}

func TestCreationReplayAndOwnership(t *testing.T) {
	ctx := t.Context()
	var provider runtime.Provider = setup(t, true)
	req := request()
	created, err := provider.Create(ctx, req)
	if !runtime.IsUncertain(err) || runtime.WasNotDispatched(err) || created.ID != "" {
		t.Fatal("expected missing acknowledgment")
	}
	found, err := provider.FindCreation(ctx, req.CreationKey)
	if err != nil || found.ID == "" || found.State != "running" {
		t.Fatalf("creation not found: %v", err)
	}
	replay, err := provider.Create(ctx, req)
	if err != nil || replay.ID != found.ID || replay.EndAt != found.EndAt {
		t.Fatal("replay duplicated or extended simulation")
	}
	req.MemoryMB++
	_, err = provider.Create(ctx, req)
	expect(t, err, "PROVIDER_CONFLICT")
	ref := runtime.Ref{ID: found.ID, CreationKey: req.CreationKey}
	different := setup(t, false)
	if different.Fingerprint() == provider.Fingerprint() {
		t.Fatal("shared instance identity")
	}
	if _, err = different.Create(ctx, request()); err != nil {
		t.Fatal(err)
	}
	expect(t, different.Kill(ctx, ref), "PROVIDER_OWNERSHIP_UNKNOWN")
	bad := runtime.Ref{ID: found.ID, CreationKey: "foreign"}
	_, err = provider.Connect(ctx, bad, time.Second)
	expect(t, err, "PROVIDER_OWNERSHIP_UNKNOWN")
	expect(t, provider.Kill(ctx, bad), "PROVIDER_OWNERSHIP_UNKNOWN")
	if _, err = provider.Get(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if provider.Kill(ctx, ref) != nil || provider.Kill(ctx, ref) != nil {
		t.Fatal("idempotent kill failed")
	}
	if _, err = provider.FindCreation(ctx, req.CreationKey); !runtime.IsMissing(err) {
		t.Fatalf("expected absence after removal: %v", err)
	}
	_, err = provider.Create(ctx, request())
	expect(t, err, "PROVIDER_CONFLICT")
}

func TestNoExecutionOrFalseReadiness(t *testing.T) {
	ctx := t.Context()
	var provider runtime.Provider = setup(t, false)
	req := request()
	bad := req
	bad.BuildRef = "invalid"
	_, err := provider.Create(ctx, bad)
	expect(t, err, "UNSUPPORTED_CAPABILITY")
	bad = req
	bad.Volume = &runtime.VolumeBinding{}
	_, err = provider.Create(ctx, bad)
	expect(t, err, "UNSUPPORTED_CAPABILITY")
	instance, err := provider.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	ref := runtime.Ref{ID: instance.ID, CreationKey: req.CreationKey}
	readiness, err := provider.Probe(ctx, ref, strings.Repeat("f", 64))
	if !runtime.IsUncertain(err) || !reflect.DeepEqual(readiness, runtime.Readiness{}) {
		t.Fatal("unexpected Guest evidence")
	}
	path := filepath.Join(t.TempDir(), "must-not-exist")
	exit, err := provider.Exec(ctx, ref, runtime.Command{Executable: "/usr/bin/touch", Args: []string{path}})
	expect(t, err, "UNSUPPORTED_CAPABILITY")
	if exit != (runtime.Exit{}) {
		t.Fatal("unexpected command result")
	}
	if _, err = os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("host file was created")
	}
	_, err = provider.ReconnectExec(ctx, ref, "tag")
	expect(t, err, "UNSUPPORTED_CAPABILITY")
	expect(t, provider.TerminateExec(ctx, ref, "tag"), "UNSUPPORTED_CAPABILITY")
}

func TestDeadlinesAndCancellation(t *testing.T) {
	ctx := t.Context()
	p := setup(t, false)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }
	req := request()
	req.HardDeadline = now.Add(time.Second)
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if _, err := p.Create(cancelled, req); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled create dispatched")
	}
	if _, err := p.FindCreation(ctx, req.CreationKey); !runtime.IsMissing(err) {
		t.Fatal("cancelled operation created an instance")
	}
	instance, err := p.Create(ctx, req)
	if err != nil || instance.EndAt != req.HardDeadline {
		t.Fatal("deadline ignored")
	}
	ref := runtime.Ref{ID: instance.ID, CreationKey: req.CreationKey}
	if err = p.Kill(cancelled, ref); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled removal dispatched")
	}
	if connected, err := p.Connect(ctx, ref, time.Hour); err != nil || connected.EndAt != req.HardDeadline {
		t.Fatal("connection extended deadline")
	}
	now = req.HardDeadline
	if _, err = p.Get(ctx, ref); !runtime.IsMissing(err) {
		t.Fatal("expired simulation survived")
	}
	req.CreationKey = "new"
	_, err = p.Create(ctx, req)
	expect(t, err, "PROVIDER_REJECTED")
}

func TestConcurrentCreation(t *testing.T) {
	p := setup(t, true)
	var missing atomic.Int32
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			created, err := p.Create(t.Context(), request())
			if runtime.IsUncertain(err) {
				missing.Add(1)
			} else if existing, lookup := p.FindCreation(t.Context(), request().CreationKey); err != nil || lookup != nil || existing.ID != created.ID {
				t.Error("concurrent creation did not converge")
			}
		})
	}
	group.Wait()
	if missing.Load() != 1 || len(p.created) != 1 {
		t.Fatal("unexpected receipt or resource count")
	}
}
