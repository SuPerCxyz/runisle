package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"runisle/internal/runtime"
)

func TestPostgresHardExpiryWorkerRunsWhileRuntimeQueueIsBusy(t *testing.T) {
	s, ctx, cmd, project, _ := storageFixture(t)
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/teams/"+fixtureProviderTeam+"/metrics":
			fmt.Fprint(w, `[]`)
		case r.Method == http.MethodPost && r.URL.Path == "/v2/sandboxes":
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fixture.Close()
	defer close(release)
	provider, err := runtime.NewE2B(runtime.E2BConfig{APIOrigin: fixture.URL, ProxyOrigin: fixture.URL, APIKey: "fixture",
		TeamID: fixtureProviderTeam, GuestUser: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureRuntime(ctx, RuntimeBinding{TenantID: cmd.Actor.TenantID, InstanceID: NewID("e2b"), Provider: provider,
		TemplateRevisionID: "expiry-queue-template", BuildRef: "studio/guest:f47ac10b-58cc-4372-a567-0e02b2c3d479",
		BuildMarkerSHA256: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	cmd.Key = "long-provider-create"
	long, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: project.ID})
	if err != nil {
		t.Fatal(err)
	}
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.RunWorker(workerCtx)
	}()
	defer func() {
		stop()
		<-done
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("the ordinary runtime worker did not reach the delayed provider")
	}
	cmd.Key = "pending-sandbox-before-expiry"
	pending, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: project.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE runtime_sandboxes SET hard_expires_at=clock_timestamp()-interval '1 second'
		WHERE tenant_id=$1 AND id=$2`, cmd.Actor.TenantID, pending.ResourceID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		box, err := readSandbox(ctx, s.pool, cmd.Actor, *pending.ResourceID, false)
		if err != nil {
			t.Fatal(err)
		}
		if box.State == "KILLED" && box.Readiness.HardExpiry != nil && !box.CreateDispatched {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("a long ordinary operation blocked hard expiry: %s", box.State)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if operation, err := s.GetOperation(ctx, cmd.Actor, long.ID); err != nil || operation.State != "running" {
		t.Fatalf("unrelated runtime operation did not remain active: %+v %v", operation, err)
	}
}

func TestPostgresHardExpiryReclaimsAndPreservesWorkspace(t *testing.T) {
	for _, outcome := range []string{"accepted", "lost_receipt", "already_absent", "hibernated"} {
		t.Run(outcome, func(t *testing.T) {
			s, ctx, cmd, project, _ := storageFixture(t)
			tenant := cmd.Actor.TenantID
			cmd.Key = "workspace"
			workspace, err := s.CreateWorkspace(ctx, cmd, project.ID, *project.RevisionID, "Workspace before expiry")
			if err != nil {
				t.Fatal(err)
			}
			var phase atomic.Int32
			var marker atomic.Value
			var deletes atomic.Int32
			providerID := strings.ReplaceAll(NewID("owned"), "_", "-")
			pausedUntil := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/teams/" + fixtureProviderTeam + "/metrics":
					if phase.Load() == 3 {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					fmt.Fprint(w, `[]`)
				case "/v2/sandboxes":
					if phase.Load() == 4 {
						fmt.Fprintf(w, `[{"sandboxID":%q,"state":"running","metadata":{"runisle-creation":%q}}]`, providerID, marker.Load())
						return
					}
					fmt.Fprint(w, `[]`)
				case "/sandboxes/" + providerID:
					if r.Method == http.MethodDelete {
						deletes.Add(1)
						if outcome == "lost_receipt" {
							w.WriteHeader(http.StatusServiceUnavailable)
							return
						}
						w.WriteHeader(http.StatusNoContent)
						return
					}
					switch {
					case outcome == "already_absent" || phase.Load() >= 2:
						w.WriteHeader(http.StatusNotFound)
					case phase.Load() == 1:
						w.WriteHeader(http.StatusServiceUnavailable)
					case outcome == "hibernated":
						fmt.Fprintf(w, `{"sandboxID":%q,"state":"paused","pauseMode":"full","expiresAt":%q,"metadata":{"runisle-creation":%q}}`,
							providerID, pausedUntil.Format(time.RFC3339), marker.Load())
					default:
						fmt.Fprintf(w, `{"sandboxID":%q,"state":"running","metadata":{"runisle-creation":%q}}`, providerID, marker.Load())
					}
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer fixture.Close()
			provider, err := runtime.NewE2B(runtime.E2BConfig{APIOrigin: fixture.URL, ProxyOrigin: fixture.URL, APIKey: "fixture",
				TeamID: fixtureProviderTeam, GuestUser: "agent", WorkspaceHelperSHA256: strings.Repeat("c", 64)})
			if err != nil {
				t.Fatal(err)
			}
			binding := RuntimeBinding{TenantID: tenant, InstanceID: NewID("e2b"), Provider: provider, TemplateRevisionID: "termination-template",
				BuildRef: "studio/guest:f47ac10b-58cc-4372-a567-0e02b2c3d479", BuildMarkerSHA256: strings.Repeat("a", 64)}
			if err := s.ConfigureRuntime(ctx, binding); err != nil {
				t.Fatal(err)
			}
			cmd.Key = "create"
			created, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: project.ID, WorkspaceIDs: []string{workspace.ID}})
			if err != nil {
				t.Fatal(err)
			}
			boxID := *created.ResourceID
			marker.Store(strings.ReplaceAll(created.ID, "_", "-"))
			first, err := s.claimOperation(ctx, "original-worker", time.Minute)
			if err != nil || first == nil || first.ID != created.ID {
				t.Fatalf("expected original operation: %+v %v", first, err)
			}
			if _, err := s.pool.Exec(ctx, `UPDATE runtime_sandboxes SET state='RUNNING',provider_state='running',
				provider_sandbox_id=$3,create_dispatched=true,guest_agent_ready=true,hard_expires_at=clock_timestamp()-interval '1 second',
				provider_end_at=clock_timestamp()-interval '2 seconds',workspace_archive_sha256=$4 WHERE tenant_id=$1 AND id=$2`,
				tenant, boxID, providerID, strings.Repeat("d", 64)); err != nil {
				t.Fatal(err)
			}
			if err := s.scheduleSandboxExpiry(ctx); err != nil {
				t.Fatal(err)
			}
			var active string
			if err := s.pool.QueryRow(ctx, `SELECT active_operation_id FROM runtime_sandboxes WHERE tenant_id=$1 AND id=$2`, tenant, boxID).
				Scan(&active); err != nil || active != first.ID {
				t.Fatalf("scheduler displaced a valid lease: %s %v", active, err)
			}
			if _, err := s.pool.Exec(ctx, `UPDATE operations SET lease_until=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, tenant, first.ID); err != nil {
				t.Fatal(err)
			}
			results := make(chan error, 2)
			for range 2 {
				go func() { results <- s.scheduleSandboxExpiry(ctx) }()
			}
			for range 2 {
				if err := <-results; err != nil {
					t.Fatal(err)
				}
			}
			var count int
			if err := s.pool.QueryRow(ctx, `SELECT count(*),min(id) FROM operations WHERE tenant_id=$1 AND resource_id=$2 AND kind=$3`,
				tenant, boxID, sandboxExpireOperation).Scan(&count, &active); err != nil || count != 1 {
				t.Fatalf("expected one hard expiry operation: %d %v", count, err)
			}
			cmd.Key = "cancel-expiry"
			if _, err := s.ChangeOperation(ctx, cmd, active, nil, false); err == nil {
				t.Fatal("a user cancelled the mandatory hard expiry")
			}
			if job, err := s.claimOperation(ctx, "wrong-queue", time.Minute); err != nil || job != nil {
				t.Fatalf("a regular runtime worker claimed the expiry: %+v %v", job, err)
			}
			if err := s.processRuntimeOperation(ctx, first); !errors.Is(err, errLeaseLost) {
				t.Fatalf("superseded worker was not fenced: %v", err)
			}
			if outcome == "accepted" {
				cmd.Key = "revoke-before-expiry"
				if _, err := s.RevokeKey(ctx, cmd, cmd.Actor.KeyID); err != nil {
					t.Fatal(err)
				}
			}
			worker, err := Open(ctx, os.Getenv("RUNISLE_TEST_DATABASE_URL"), s.log)
			if err != nil {
				t.Fatal(err)
			}
			defer worker.Close()
			if err := worker.ConfigureRuntime(ctx, binding); err != nil {
				t.Fatal(err)
			}

			process := func(state, operation string, holdsWriter bool, reason ...string) {
				t.Helper()
				if _, err := s.pool.Exec(ctx, `UPDATE operations SET available_at=now() WHERE tenant_id=$1 AND id=$2`, tenant, active); err != nil {
					t.Fatal(err)
				}
				job, err := worker.claimOperationKind(ctx, "restarted-expiry-worker", time.Minute, sandboxExpireOperation)
				if err != nil || job == nil || job.ID != active {
					t.Fatalf("hard expiry claim: %+v %v", job, err)
				}
				if err := worker.processRuntimeOperation(ctx, job); err != nil {
					t.Fatal(err)
				}
				operationResult, err := s.GetOperation(ctx, cmd.Actor, active)
				if err != nil || operationResult.State != operation {
					t.Fatalf("hard expiry finished unexpectedly: %+v %v", operationResult, err)
				}
				current, err := readSandbox(ctx, s.pool, cmd.Actor, boxID, false)
				if err != nil || current.State != state || current.GuestAgentReady {
					t.Fatalf("unexpected hard expiry state: %s ready=%t err=%v", current.State, current.GuestAgentReady, err)
				}
				evidence := current.Readiness.HardExpiry
				expectedDeadline := current.HardExpiresAt
				expectedReason := hardExpiryReason
				if len(reason) > 0 {
					expectedReason = reason[0]
					expectedDeadline = *current.Readiness.DeleteAt
				}
				if evidence == nil || evidence.OperationID != active || evidence.LastCheckpointID == nil || evidence.LastCheckpointAt == nil ||
					evidence.NativeRecovery != nil || !evidence.UncheckpointedChanges || !evidence.Deadline.Equal(expectedDeadline) || evidence.Reason != expectedReason {
					t.Fatalf("missing confirmed business checkpoint or uncertain data window: %+v", evidence)
				}
				w, err := s.GetWorkspace(ctx, cmd.Actor, workspace.ID)
				if err != nil || (w.WriterID != nil) != holdsWriter || w.LastCheckpointID == nil || *w.LastCheckpointID != *evidence.LastCheckpointID {
					t.Fatalf("expiry lost the checkpoint or released the wrong lease: %+v %v", w, err)
				}
				if state == "HIBERNATED" && (current.ProviderPausedAt == nil || !current.ProviderPausedAt.Equal(pausedUntil)) {
					t.Fatal("platform deadline modified the independent snapshot retention")
				}
			}
			switch outcome {
			case "accepted":
				process("KILLING", "pending", true)
				for _, step := range []int32{1, 3, 4} {
					phase.Store(step)
					process("UNKNOWN", "pending", true)
				}
				phase.Store(2)
				process("KILLED", "succeeded", false)
			case "lost_receipt", "already_absent":
				process("UNKNOWN", "pending", true)
				phase.Store(2)
				process("UNKNOWN", "pending", true)
			case "hibernated":
				process("HIBERNATED", "succeeded", false)
				// Hard expiry preserves a paused Provider snapshot. A subsequent
				// platform deletion can still reclaim it under the original ownership.
				previous := active
				if _, err := s.pool.Exec(ctx, `UPDATE runtime_sandboxes SET delete_at=clock_timestamp()-interval '1 second'
					WHERE tenant_id=$1 AND id=$2`, tenant, boxID); err != nil {
					t.Fatal(err)
				}
				if err := worker.scheduleSandboxExpiry(ctx); err != nil {
					t.Fatal(err)
				}
				if err := s.pool.QueryRow(ctx, `SELECT active_operation_id FROM runtime_sandboxes WHERE tenant_id=$1 AND id=$2`, tenant, boxID).
					Scan(&active); err != nil || active == previous {
					t.Fatalf("scheduled deletion did not take ownership after hard expiry: %q %v", active, err)
				}
				process("DELETING", "pending", false, scheduledDelete)
				phase.Store(2)
				process("DELETED", "succeeded", false, scheduledDelete)
			}
			wantDeletes := int32(0)
			if outcome == "accepted" || outcome == "lost_receipt" || outcome == "hibernated" {
				wantDeletes = 1
			}
			if deletes.Load() != wantDeletes {
				t.Fatalf("expiry dispatched %d deletes, want %d", deletes.Load(), wantDeletes)
			}
			var auditActor string
			if err := s.pool.QueryRow(ctx, `SELECT actor_id FROM audit_logs WHERE tenant_id=$1 AND resource_id=$2 AND action='sandbox.hard_expired'`,
				tenant, boxID).Scan(&auditActor); err != nil || auditActor != sandboxExpiryActor {
				t.Fatalf("hard expiry action was not attributed to the scheduler: %s %v", auditActor, err)
			}
		})
	}
}
