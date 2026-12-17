package platform

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type runtimeLeaseLogs chan string

func (l runtimeLeaseLogs) Write(data []byte) (int, error) {
	var item struct{ Msg string }
	if err := json.Unmarshal(data, &item); err == nil {
		select {
		case l <- item.Msg:
		default:
		}
	}
	return len(data), nil
}

func createTestLease(t *testing.T, duration time.Duration) (*Service, context.Context, *claim) {
	t.Helper()
	s, ctx := integrationService(t)
	actor, _, err := s.Bootstrap(ctx, NewID("tenant"), "Lease heartbeat", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	s.runtimes = []RuntimeBinding{{TenantID: actor.TenantID, InstanceID: "heartbeat-runtime", Provider: new(restartSnapshotFixture)}}
	cmd := Command{Actor: actor, RequestID: NewID("req"), Key: "heartbeat-project"}
	project, err := s.CreateProject(ctx, cmd, CreateProject{Name: "Lease heartbeat", Kind: "empty"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		_, err := enqueueRuntime(ctx, tx, actor, cmd, NewID("op"), project.ID, "heartbeat-test-run", "test.run", testRunPayload{RunID: "heartbeat-test-run"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	job, err := s.claimOperationQueue(ctx, "heartbeat-worker", duration, true)
	if err != nil || job == nil || job.Kind != "test.run" {
		t.Fatalf("working lease was not acquired: %v", err)
	}
	return s, ctx, job
}

func holdTestLeaseRow(t *testing.T, s *Service, ctx context.Context, job *claim) pgx.Tx {
	t.Helper()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `SELECT 1 FROM operations WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, job.Command.Actor.TenantID, job.ID); err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestRuntimeLeaseTransientPostgresLock(t *testing.T) {
	s, ctx, job := createTestLease(t, operationLease)
	logs := make(runtimeLeaseLogs, 16)
	s.log = slog.New(slog.NewJSONHandler(logs, nil))
	tx := holdTestLeaseRow(t, s, ctx, job)
	var cancelled atomic.Bool
	work, lease, stop := s.watchRuntimeLease(ctx, job, &cancelled)
	defer stop()
	timer := time.NewTimer(7 * time.Second)
	defer timer.Stop()
	select {
	case message := <-logs:
		if message != "operation lease renewal deferred" {
			t.Fatalf("expected retry after the locked UPDATE, received %q", message)
		}
	case <-timer.C:
		t.Fatal("the locked PostgreSQL renewal did not exercise the query timeout")
	}
	if work.Err() != nil || lease.Err() != nil || cancelled.Load() {
		t.Fatalf("transient PostgreSQL contention revoked the lease or cancelled work: %v %v", work.Err(), lease.Err())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wait := time.NewTicker(50 * time.Millisecond)
	defer wait.Stop()
	for {
		var measured time.Time
		err := s.pool.QueryRow(ctx, `SELECT lease_until FROM operations WHERE tenant_id=$1 AND id=$2`, job.Command.Actor.TenantID, job.ID).Scan(&measured)
		if err != nil {
			t.Fatal(err)
		}
		if measured.After(job.LeaseUntil.Add(time.Second)) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the original epoch never renewed after clearing the lock")
		case <-wait.C:
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE operations SET status='cancel_requested' WHERE tenant_id=$1 AND id=$2`,
		job.Command.Actor.TenantID, job.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-work.Done():
		if !cancelled.Load() || lease.Err() != nil {
			t.Fatal("durable cancellation did not preserve a lease for cleanup")
		}
	case <-ctx.Done():
		t.Fatal("durable cancellation was not observed")
	}
	if err := s.transaction(lease, func(tx pgx.Tx) error { return finishOperation(lease, tx, job, "cancelled", nil, 0) }); err != nil {
		t.Fatalf("could not settle a cancelled operation while holding the lease: %v", err)
	}
}

func TestRuntimeLeaseFencesReplacedOrExpiredWorkers(t *testing.T) {
	for _, scenario := range []string{"replaced", "expires_while_locked"} {
		t.Run(scenario, func(t *testing.T) {
			duration := operationLease
			if scenario == "expires_while_locked" {
				duration = 2100 * time.Millisecond
			}
			s, ctx, job := createTestLease(t, duration)
			if scenario == "replaced" {
				if _, err := s.pool.Exec(ctx, `UPDATE operations SET epoch=epoch+1,lease_holder='replacement'
					WHERE tenant_id=$1 AND id=$2`, job.Command.Actor.TenantID, job.ID); err != nil {
					t.Fatal(err)
				}
			}
			var lock pgx.Tx
			if scenario == "expires_while_locked" {
				lock = holdTestLeaseRow(t, s, ctx, job)
			}
			var cancelled atomic.Bool
			_, lease, stop := s.watchRuntimeLease(ctx, job, &cancelled)
			defer stop()
			timer := time.NewTimer(5 * time.Second)
			defer timer.Stop()
			select {
			case <-lease.Done():
				if !errors.Is(context.Cause(lease), errLeaseLost) || cancelled.Load() {
					t.Fatalf("loss of ownership was mistaken for cancellation: %v", context.Cause(lease))
				}
			case <-timer.C:
				t.Fatal("the expired or replaced worker kept processing")
			}
			if lock != nil {
				if err := lock.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				// The local deadline is conservative because PostgreSQL calculates its own expiration.
				wait, stopWaiting := context.WithTimeout(ctx, 500*time.Millisecond)
				defer stopWaiting()
				tick := time.NewTicker(10 * time.Millisecond)
				defer tick.Stop()
				for {
					replacement, err := s.claimOperationQueue(wait, "replacement", operationLease, true)
					if err != nil {
						t.Fatalf("failed to claim the settled operation: %v", err)
					}
					if replacement != nil {
						if replacement.Epoch <= job.Epoch {
							t.Fatalf("the expected work was not fenced: %v", replacement)
						}
						break
					}
					select {
					case <-wait.Done():
						t.Fatal("the original worker retained the lease beyond its expiration")
					case <-tick.C:
					}
				}
			}
		})
	}
}

func TestNativeTestRunCancellationRequiresAuthoritativeSignal(t *testing.T) {
	state, code := nativeTestError(context.Canceled, false)
	if state != "error" || valueOrEmpty(code) != "TEST_EXECUTION_INTERRUPTED" {
		t.Fatalf("infra interruption was mistaken for a cancelled TestRun: %s %v", state, code)
	}
	for _, failure := range []error{errTestRunCancelled, context.Canceled} {
		state, code := nativeTestError(failure, failure == context.Canceled)
		if state != "cancelled" || valueOrEmpty(code) != "CANCELLED" {
			t.Fatalf("expected durable cancellation: %s %v", state, code)
		}
	}
}
