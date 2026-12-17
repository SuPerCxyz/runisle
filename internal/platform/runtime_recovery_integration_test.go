package platform

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const fixtureProviderTeam = "73b410aa-d03f-4490-9c68-a194843abfc8"

func TestRuntimeCreationDispatchCrashDoesNotResend(t *testing.T) {
	s, ctx := integrationService(t)
	actor, _, err := s.Bootstrap(ctx, NewID("runtime"), "Runtime", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && (r.URL.Path == "/v2/sandboxes" || r.URL.Path == "/teams/"+fixtureProviderTeam+"/metrics"):
			fmt.Fprint(w, "[]")
		case r.Method == http.MethodPost:
			posts.Add(1)
			w.WriteHeader(503)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	provider, err := runtime.NewE2B(runtime.E2BConfig{APIOrigin: server.URL, ProxyOrigin: server.URL, APIKey: "fixture",
		TeamID: fixtureProviderTeam, GuestUser: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	err = s.ConfigureRuntime(ctx, RuntimeBinding{TenantID: actor.TenantID, InstanceID: "fixture-e2b", Provider: provider,
		TemplateRevisionID: "template-1", BuildRef: "studio/guest:f47ac10b-58cc-4372-a567-0e02b2c3d479", BuildMarkerSHA256: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command{Actor: actor, RequestID: "req-create", Key: "project"}
	project, err := s.CreateProject(ctx, cmd, CreateProject{Name: "Runtime"})
	if err != nil {
		t.Fatal(err)
	}
	cmd.Key = "sandbox"
	op, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: project.ID})
	if err != nil {
		t.Fatal(err)
	}
	metadataWorker, err := Open(ctx, os.Getenv("RUNISLE_TEST_DATABASE_URL"), s.log)
	if err != nil {
		t.Fatal(err)
	}
	defer metadataWorker.Close()
	if job, err := metadataWorker.claimOperation(ctx, "without-runtime", time.Minute); err != nil || job != nil {
		t.Fatalf("worker without a runtime tried to claim a sandbox operation: %v", err)
	}
	original, err := s.claimOperation(ctx, "first-worker", time.Minute)
	if err != nil || original == nil || original.ID != op.ID {
		t.Fatalf("initial claim did not obtain the operation: %v", err)
	}
	prepared, err := s.prepareRuntime(ctx, original)
	if err != nil || !prepared.Dispatch {
		t.Fatalf("initial dispatch reservation failed: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE operations SET lease_until=clock_timestamp()-interval '1 second'
		WHERE tenant_id=$1 AND id=$2`, actor.TenantID, op.ID); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := s.claimOperation(ctx, "replacement", time.Minute)
	if err != nil || reclaimed == nil || reclaimed.ID != op.ID {
		t.Fatalf("replacement did not recover the operation: %v", err)
	}
	if err := s.processRuntimeOperation(ctx, reclaimed); err != nil {
		t.Fatalf("read-only recovery failed: %v", err)
	}
	if err := s.processRuntimeOperation(ctx, original); !errors.Is(err, errLeaseLost) {
		t.Fatalf("old worker was not fenced: %v", err)
	}
	current, err := s.GetSandbox(ctx, actor, *op.ResourceID)
	if err != nil || current.State != "UNKNOWN" || current.ProviderID != nil || posts.Load() != 0 {
		t.Fatalf("ambiguous dispatch was replayed or settled without proof: %+v posts=%d err=%v", current, posts.Load(), err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE operations SET status='failed',completed_at=now(),retryable=false WHERE tenant_id=$1 AND id=$2`,
		actor.TenantID, op.ID); err != nil {
		t.Fatal(err)
	}
	cmd.Key = "cancel-create"
	cancellation, err := s.ChangeOperation(ctx, cmd, op.ID, nil, false)
	if err != nil || cancellation.State != "cancel_requested" {
		t.Fatalf("uncertain creation could not be scheduled for cancellation: %+v, %v", cancellation, err)
	}
	cleaner, err := s.claimOperation(ctx, "cleanup-worker", time.Minute)
	if err != nil || cleaner == nil || cleaner.ID != op.ID {
		t.Fatalf("cancelled operation was not claimed: %v", err)
	}
	if err := s.processRuntimeOperation(ctx, cleaner); err != nil {
		t.Fatal(err)
	}
	current, err = s.GetSandbox(ctx, actor, *op.ResourceID)
	final, opErr := s.GetOperation(ctx, actor, op.ID)
	if err != nil || opErr != nil || current.State != "UNKNOWN" || final.State != "cancel_requested" || posts.Load() != 0 {
		t.Fatalf("unproved cancellation was replayed or finalized: %s %s posts=%d, %v %v", current.State, final.State, posts.Load(), err, opErr)
	}
}

func TestRuntimeMissingSandboxCannotConfirmTermination(t *testing.T) {
	var deletes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes.Add(1)
		}
		w.WriteHeader(404)
	}))
	defer server.Close()
	provider, err := runtime.NewE2B(runtime.E2BConfig{APIOrigin: server.URL, ProxyOrigin: server.URL, APIKey: "fixture",
		TeamID: fixtureProviderTeam, GuestUser: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	id := "provider-id"
	observed := killOnRuntime(t.Context(), provider, runtimeWork{Sandbox: sandboxRecord{Sandbox: Sandbox{ProviderID: &id}, CreationKey: "op-creating",
		CreateDispatched: true}}, false, false)
	if observed.State != "CLEANUP_FAILED" || observed.TerminationAccepted || observed.Problem == nil || deletes.Load() != 0 {
		t.Fatalf("404 was trusted without a provider receipt: %+v", observed)
	}
}

func TestE2BTerminationReconcilesOwnedWorkspace(t *testing.T) {
	s, ctx, cmd, project, _ := storageFixture(t)
	cmd.Key = "workspace"
	workspace, err := s.CreateWorkspace(ctx, cmd, project.ID, *project.RevisionID, "Reserved workspace")
	if err != nil {
		t.Fatal(err)
	}
	var observation atomic.Int32
	var deletes atomic.Int32
	var creationKey atomic.Value
	const providerID = "owned-fixture-sandbox"
	const (
		stillVisible = iota
		providerUnavailable
		foreignOwner
		confirmedMissing
		scopeRejected
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/teams/" + fixtureProviderTeam + "/metrics":
			if observation.Load() == scopeRejected {
				w.WriteHeader(403)
				return
			}
			fmt.Fprint(w, "[]")
		case "/sandboxes/" + providerID:
			if r.Method == http.MethodDelete {
				deletes.Add(1)
				w.WriteHeader(204)
				return
			}
			switch observation.Load() {
			case stillVisible:
				fmt.Fprintf(w, `{"sandboxID":%q,"state":"running","metadata":{"runisle-creation":%q}}`, providerID, creationKey.Load())
			case providerUnavailable:
				w.WriteHeader(503)
			case foreignOwner:
				fmt.Fprintf(w, `{"sandboxID":%q,"state":"running","metadata":{"runisle-creation":"different-creation"}}`, providerID)
			default:
				w.WriteHeader(404)
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	provider, err := runtime.NewE2B(runtime.E2BConfig{APIOrigin: server.URL, ProxyOrigin: server.URL, APIKey: "fixture",
		TeamID: fixtureProviderTeam, GuestUser: "agent", WorkspaceHelperSHA256: strings.Repeat("c", 64)})
	if err != nil {
		t.Fatal(err)
	}
	err = s.ConfigureRuntime(ctx, RuntimeBinding{TenantID: cmd.Actor.TenantID, InstanceID: "fixture-e2b-termination", Provider: provider,
		TemplateRevisionID: "termination-template", BuildRef: "studio/guest:f47ac10b-58cc-4372-a567-0e02b2c3d479",
		BuildMarkerSHA256: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	cmd.Key = "create"
	created, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: project.ID, WorkspaceIDs: []string{workspace.ID}})
	if err != nil {
		t.Fatal(err)
	}
	boxID := *created.ResourceID
	creationKey.Store(strings.ReplaceAll(created.ID, "_", "-"))
	// Prepare a durable running allocation without involving the Guest data
	// plane. The test exercises the subsequent owned Provider DELETE and GET.
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE operations SET status='succeeded',completed_at=now()
			WHERE tenant_id=$1 AND id=$2`, cmd.Actor.TenantID, created.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET state='RUNNING',provider_state='running',
			provider_sandbox_id=$3,create_dispatched=true,guest_agent_ready=true,provider_end_at=hard_expires_at,
			workspace_archive_sha256=$4 WHERE tenant_id=$1 AND id=$2`, cmd.Actor.TenantID, boxID, providerID, strings.Repeat("d", 64))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if before, err := s.GetSandboxReadiness(ctx, cmd.Actor, boxID); err != nil || !before.WorkspaceReady {
		t.Fatalf("before termination the active sandbox should hold the Workspace: %+v %v", before, err)
	}
	process := func(op Operation) Operation {
		t.Helper()
		job, err := s.claimOperation(ctx, "termination-worker", time.Minute)
		if err != nil || job == nil || job.ID != op.ID {
			t.Fatalf("the expected operation was not claimed: %+v %v", job, err)
		}
		if err := s.processRuntimeOperation(ctx, job); err != nil {
			t.Fatal(err)
		}
		op, err = s.GetOperation(ctx, cmd.Actor, op.ID)
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
	state := func(expected string, writer bool) {
		t.Helper()
		box, err := s.GetSandbox(ctx, cmd.Actor, boxID)
		if err != nil || box.State != expected || box.GuestAgentReady {
			t.Fatalf("unexpected Sandbox state: %+v %v", box, err)
		}
		w, err := s.GetWorkspace(ctx, cmd.Actor, workspace.ID)
		if err != nil || (w.WriterID != nil) != writer || w.LastCheckpointID == nil {
			t.Fatalf("unexpected writer or checkpoint: %+v %v", w, err)
		}
		ready, err := s.GetSandboxReadiness(ctx, cmd.Actor, boxID)
		if err != nil || ready.WorkspaceReady {
			t.Fatalf("terminating Sandbox exposed workspace readiness: %+v %v", ready, err)
		}
	}
	cmd.Key = "kill"
	kill, err := s.SandboxAction(ctx, cmd, boxID, "kill", nil)
	if err != nil {
		t.Fatal(err)
	}
	if op := process(kill); op.State != "succeeded" || deletes.Load() != 1 {
		t.Fatalf("termination acceptance was not persisted: %+v deletes=%d", op, deletes.Load())
	}
	state("KILLING", true)
	cmd.Key = "reconcile"
	reconcile, err := s.SandboxAction(ctx, cmd, boxID, "reconcile", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		observation int32
		sandbox     string
		operation   string
	}{
		{stillVisible, "KILLING", "pending"},
		{providerUnavailable, "UNKNOWN", "pending"},
		{foreignOwner, "UNKNOWN", "pending"},
		{scopeRejected, "UNKNOWN", "failed"},
	} {
		observation.Store(check.observation)
		// Allow a deterministic next claim without wall-clock backoff.
		if _, err := s.pool.Exec(ctx, `UPDATE operations SET available_at=now() WHERE tenant_id=$1 AND id=$2`, cmd.Actor.TenantID, reconcile.ID); err != nil {
			t.Fatal(err)
		}
		if op := process(reconcile); op.State != check.operation {
			t.Fatalf("unverified termination settled early: %+v", op)
		}
		state(check.sandbox, true)
	}
	observation.Store(confirmedMissing)
	cmd.Key = "reconcile-verified"
	reconcile, err = s.SandboxAction(ctx, cmd, boxID, "reconcile", nil)
	if err != nil {
		t.Fatal(err)
	}
	if op := process(reconcile); op.State != "succeeded" {
		t.Fatalf("an authenticated absence did not settle: %+v", op)
	}
	state("KILLED", false)
	ready, err := s.GetSandboxReadiness(ctx, cmd.Actor, boxID)
	if err != nil || ready.TerminationAcceptedAt == nil || ready.ProviderEndAt != nil || ready.ObservedAt == nil || ready.WorkspaceReady {
		t.Fatalf("termination evidence or readiness is inconsistent: %+v %v", ready, err)
	}
	cmd.Key = "destroy-killed"
	destroy, err := s.SandboxAction(ctx, cmd, boxID, "destroy", nil)
	if err != nil {
		t.Fatal(err)
	}
	if op := process(destroy); op.State != "succeeded" || deletes.Load() != 1 {
		t.Fatalf("destroy of the terminated record sent another DELETE: %+v count=%d", op, deletes.Load())
	}
	state("DELETED", false)
}
