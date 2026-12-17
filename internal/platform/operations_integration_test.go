package platform

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func integrationService(t *testing.T) (*Service, context.Context) {
	t.Helper()
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	svc, err := Open(ctx, dsn, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return svc, ctx
}

func TestOperationLeaseReclaimAndFencing(t *testing.T) {
	s, ctx := integrationService(t)
	actor, _, err := s.Bootstrap(ctx, NewID("lease"), "Lease verification", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command{Actor: actor, RequestID: "req-test-create", Key: "create"}
	project, err := s.CreateProject(ctx, cmd, CreateProject{Name: "Archive me"})
	if err != nil {
		t.Fatal(err)
	}
	cmd.Key = "archive"
	op, err := s.ArchiveProject(ctx, cmd, project.ID, project.Version)
	if err != nil || op.State != "pending" {
		t.Fatalf("enqueue: %+v %v", op, err)
	}
	first, err := s.claimOperation(ctx, "worker-first", time.Minute)
	if err != nil || first == nil || first.ID != op.ID {
		t.Fatalf("claim did not find pending operation: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE operations SET lease_until=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, actor.TenantID, op.ID); err != nil {
		t.Fatal(err)
	}
	second, err := s.claimOperation(ctx, "worker-replacement", time.Minute)
	if err != nil || second == nil || second.ID != op.ID || second.Epoch <= first.Epoch {
		t.Fatalf("replacement claim: %v", err)
	}
	if err := s.processOperation(ctx, first); !errors.Is(err, errLeaseLost) {
		t.Fatalf("expired worker must be fenced: %v", err)
	}
	if err := s.processOperation(ctx, second); err != nil {
		t.Fatal(err)
	}
	current, err := s.GetProject(ctx, actor, project.ID)
	if err != nil || current.State != "archived" || current.Version != project.Version+1 {
		t.Fatalf("archive after reclaim: %+v %v", current, err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM operation_attempts WHERE tenant_id=$1 AND operation_id=$2`, actor.TenantID, op.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("expected both attempts, count=%d err=%v", count, err)
	}
	if replay, err := s.ArchiveProject(ctx, cmd, project.ID, project.Version); err != nil || replay.ID != op.ID {
		t.Fatalf("archive retry lost its operation: %+v %v", replay, err)
	}
}

func TestConcurrentProjectUpdateAndArchiveClaim(t *testing.T) {
	s, ctx := integrationService(t)
	actor, _, err := s.Bootstrap(ctx, NewID("lock"), "Lock verification", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 12; attempt++ {
		cmd := Command{Actor: actor, RequestID: NewID("req"), Key: NewID("create")}
		p, err := s.CreateProject(ctx, cmd, CreateProject{Name: "Project"})
		if err != nil {
			t.Fatal(err)
		}
		cmd.Key = NewID("archive")
		if _, err := s.ArchiveProject(ctx, cmd, p.ID, p.Version); err != nil {
			t.Fatal(err)
		}
		cmd.Key = NewID("update")
		var group sync.WaitGroup
		start := make(chan struct{})
		var patchErr, workerErr error
		group.Go(func() {
			<-start
			description := "concurrent update"
			_, patchErr = s.UpdateProject(ctx, cmd, p.ID, p.Version, nil, &description)
		})
		group.Go(func() {
			<-start
			job, err := s.claimOperation(ctx, "worker-archive", time.Minute)
			workerErr = err
			if err == nil && job != nil {
				workerErr = s.processOperation(ctx, job)
			}
		})
		close(start)
		group.Wait()
		var domain *Error
		if workerErr != nil || (patchErr != nil && (!errors.As(patchErr, &domain) || domain.Code != "STALE_VERSION")) {
			t.Fatalf("unexpected errors: update %v, worker %v", patchErr, workerErr)
		}
	}
}

func TestRefuseUnknownMigration(t *testing.T) {
	s, ctx := integrationService(t)
	_, err := s.pool.Exec(ctx, `INSERT INTO schema_migrations(version,sha256) VALUES('9999_future_test.sql',decode(repeat('00',32),'hex'))`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := s.pool.Exec(context.Background(), `DELETE FROM schema_migrations WHERE version='9999_future_test.sql'`); err != nil {
			t.Error(err)
		}
	})
	if err := s.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "not known") {
		t.Fatalf("expected unknown migration failure, got %v", err)
	}
}
