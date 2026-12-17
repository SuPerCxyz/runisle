package platform

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"runisle/internal/runtime"
)

type nativeStateFixture struct {
	runtime.Provider
	kind, state              string
	pauseMode                string
	exit                     runtime.Exit
	terminateErr, observeErr error
}

func (n nativeStateFixture) Kind() string { return n.kind }
func (n nativeStateFixture) Get(_ context.Context, ref runtime.Ref) (runtime.Instance, error) {
	return runtime.Instance{ID: ref.ID, State: n.state, PauseMode: n.pauseMode}, nil
}
func (n nativeStateFixture) Kill(context.Context, runtime.Ref) error { return nil }
func (n nativeStateFixture) Exec(context.Context, runtime.Ref, runtime.Command) (runtime.Exit, error) {
	return n.exit, nil
}
func (n nativeStateFixture) TerminateExec(context.Context, runtime.Ref, string) error {
	return n.terminateErr
}
func (n nativeStateFixture) ReconnectExec(context.Context, runtime.Ref, string) (runtime.Exit, error) {
	return n.exit, n.observeErr
}

func TestNativeStateProjection(t *testing.T) {
	ctx := context.Background()
	id := "provider-native"
	box := sandboxRecord{Sandbox: Sandbox{ProviderID: &id, HardExpiresAt: time.Now().Add(time.Minute)}}
	fixture := nativeStateFixture{kind: runtime.NativeKind, state: "paused"}
	if got := observeRuntime(ctx, fixture, box, box.ref()); got.State != "PAUSED" {
		t.Fatalf("Native resident state: %+v", got)
	}
	fixture.kind = runtime.E2BKind
	if got := observeRuntime(ctx, fixture, box, box.ref()); got.State != "HIBERNATING" || got.Problem == nil {
		t.Fatalf("E2B pause in progress: %+v", got)
	}
	fixture.pauseMode = "full"
	if got := observeRuntime(ctx, fixture, box, box.ref()); got.State != "HIBERNATED" {
		t.Fatalf("E2B pause state: %+v", got)
	}
	fixture.kind, fixture.state = runtime.NativeKind, "stopped"
	work := runtimeWork{Sandbox: box}
	if got := killOnRuntime(ctx, fixture, work, false, false); got.State != "KILLED" || got.Problem != nil {
		t.Fatalf("Native verified cleanup state: %+v", got)
	}
	fixture.state = "running"
	if got := killOnRuntime(ctx, fixture, work, false, false); got.State != "CLEANUP_FAILED" || got.Problem == nil {
		t.Fatalf("unverified termination was accepted: %+v", got)
	}
	work.Payload = runtimeOperation{ExecutionID: "exec-native", Command: &GuestAction{TimeoutSeconds: 1}}
	work.Dispatch = true
	fixture.exit.TimedOut = true
	if got := executeOnRuntime(ctx, ctx, fixture, work, &atomic.Bool{}); got.ExecState != "timed_out" || got.Problem == nil {
		t.Fatalf("verified Guest timeout state: %+v", got)
	}
	fixture.exit = runtime.Exit{Cancelled: true}
	if got := cancelGuestExecution(ctx, fixture, box.ref(), work.Payload.ExecutionID); got.ExecState != "cancelled" || !got.Cancelled {
		t.Fatalf("verified Guest cancellation state: %+v", got)
	}
}

func TestNativeExecutionOutcomeAndCancelObservation(t *testing.T) {
	ctx := context.Background()
	id := "provider-native"
	box := sandboxRecord{Sandbox: Sandbox{ProviderID: &id, HardExpiresAt: time.Now().Add(time.Minute)}}
	work := runtimeWork{Sandbox: box, Dispatch: true,
		Payload: runtimeOperation{ExecutionID: "exec-native", Command: &GuestAction{TimeoutSeconds: 10}}}
	fixture := nativeStateFixture{kind: runtime.NativeKind, exit: runtime.Exit{Code: -1}}
	if got := executeOnRuntime(ctx, ctx, fixture, work, &atomic.Bool{}); got.ExecState != "failed" || got.Problem == nil ||
		got.Problem.Code != "EXECUTION_OUTCOME_UNKNOWN" || got.Execution == nil {
		t.Fatalf("negative exit code was reported as an exit: %+v", got)
	}
	fixture = nativeStateFixture{kind: runtime.NativeKind, exit: runtime.Exit{Cancelled: true},
		terminateErr: &runtime.Error{Code: "EXECUTION_PENDING", Message: "pending", Status: 503, Uncertain: true}}
	if got := cancelGuestExecution(ctx, fixture, box.ref(), work.Payload.ExecutionID); got.ExecState != "cancelled" || !got.Cancelled || got.Problem != nil {
		t.Fatalf("observed cancellation was discarded after a pending cancel acknowledgement: %+v", got)
	}
	fixture = nativeStateFixture{kind: runtime.NativeKind, exit: runtime.Exit{TimedOut: true},
		terminateErr: context.DeadlineExceeded}
	if got := cancelGuestExecution(ctx, fixture, box.ref(), work.Payload.ExecutionID); got.ExecState != "timed_out" || got.Problem == nil || got.Problem.Code != "EXECUTION_TIMED_OUT" {
		t.Fatalf("observed timeout was discarded after cancel timeout: %+v", got)
	}
	fixture = nativeStateFixture{kind: runtime.NativeKind, observeErr: context.DeadlineExceeded}
	if got := cancelGuestExecution(ctx, fixture, box.ref(), work.Payload.ExecutionID); got.ExecState != "failed" || got.Problem == nil || got.Problem.Code != "EXECUTION_CANCELLATION_UNVERIFIED" {
		t.Fatalf("unverified cancellation was accepted: %+v", got)
	}
}
