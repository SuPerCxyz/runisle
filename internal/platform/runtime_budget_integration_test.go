package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"runisle/internal/guestpty"
	"runisle/internal/runtime"
)

type residentBudgetFixture struct {
	e2bReclaimFixture
	pauseCount int
	terminal   guestpty.State
}

func (*residentBudgetFixture) Kind() string              { return runtime.NativeKind }
func (*residentBudgetFixture) Fingerprint() string       { return "runtime-budget-native" }
func (*residentBudgetFixture) AllowsResidentPause() bool { return true }

func (p *residentBudgetFixture) SetResidentPause(_ context.Context, _ runtime.Ref, pause bool) error {
	if pause {
		p.instance.State = "paused"
		p.pauseCount++
	} else {
		p.instance.State = "running"
	}
	return nil
}

func (p *residentBudgetFixture) Kill(context.Context, runtime.Ref) error {
	p.instance.State = "stopped"
	return nil
}

func (*residentBudgetFixture) Probe(context.Context, runtime.Ref, string) (runtime.Readiness, error) {
	return runtime.Readiness{GuestAgentReady: true, BuildVerified: true, PTYSupported: true}, nil
}

func (p *residentBudgetFixture) GuestPTY(_ context.Context, _ runtime.Ref, req guestpty.Request) (guestpty.State, error) {
	switch req.Action {
	case guestpty.Open:
		p.terminal = guestpty.State{ID: req.ID, State: guestpty.Running, Rows: req.Rows, Cols: req.Cols}
	case guestpty.Write:
		if req.Sequence != p.terminal.NextInputSequence {
			return guestpty.State{}, &runtime.Error{Code: "PTY_INPUT_SEQUENCE", Status: 409}
		}
		p.terminal.NextInputSequence++
	}
	return p.terminal, nil
}

func (p *residentBudgetFixture) Exec(context.Context, runtime.Ref, runtime.Command) (runtime.Exit, error) {
	return runtime.Exit{Code: 0}, nil
}

func TestPostgresRuntimeBudgetExpiryAndWorkerRestart(t *testing.T) {
	s, ctx, cmd, project, _ := storageFixture(t)
	provider := new(residentBudgetFixture)
	binding := RuntimeBinding{TenantID: cmd.Actor.TenantID, InstanceID: "budget-host", TemplateRevisionID: "budget-image",
		BuildRef: "sha256:" + strings.Repeat("b", 64), BuildMarkerSHA256: strings.Repeat("a", 64), Provider: provider}
	if err := s.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	maxTime, idleTime, pause := int64(60), int64(5), "pause"
	cmd.Key = "create-runtime-budget"
	create, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: project.ID, MaxRuntimeSeconds: &maxTime,
		IdleTimeoutSeconds: &idleTime, IdleAction: &pause})
	if err != nil {
		t.Fatal(err)
	}
	id := *create.ResourceID
	row := func() sandboxRecord {
		t.Helper()
		b, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	query := func(sql string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, cmd.Actor.TenantID, id); err != nil {
			t.Fatal(err)
		}
	}
	process := func(service *Service, kind, id string) {
		t.Helper()
		job, err := service.claimOperationKind(ctx, "budget-worker", operationLease, kind)
		if err != nil || job == nil || job.ID != id {
			t.Fatalf("claim %s: %+v %v", id, job, err)
		}
		if err := service.processRuntimeOperation(ctx, job); err != nil {
			t.Fatal(err)
		}
	}
	schedule := func() {
		t.Helper()
		if err := s.scheduleSandboxExpiry(ctx); err != nil {
			t.Fatal(err)
		}
	}
	process(s, "", create.ID)
	b := row()
	if b.State != "RUNNING" || b.Budget.RuntimeLimitAt == nil || b.Budget.LastActivityAt == nil {
		t.Fatalf("missing running anchors: %+v", b.Budget)
	}

	// Real concurrent activity commits under the same lock the due scan uses.
	query(`UPDATE runtime_sandboxes SET last_activity_at=clock_timestamp()-interval '7 seconds' WHERE tenant_id=$1 AND id=$2`)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := readSandbox(ctx, tx, cmd.Actor, id, true); err != nil {
		t.Fatal(err)
	}
	schedule()
	if err := recordSandboxActivity(ctx, tx, cmd.Actor.TenantID, id, false); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	schedule()
	if current := row(); current.ActiveOperation != create.ID || !current.Budget.RuntimeLimitAt.Equal(*b.Budget.RuntimeLimitAt) {
		t.Fatalf("an activity write lost the transaction race or extended runtime: %+v", current.Budget)
	}

	cmd.Key = "budget-pty-open"
	terminal, err := s.OpenSandboxPTY(ctx, cmd, id, OpenPTY{Executable: "/bin/sh", WorkingDir: "/workspace", Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	previous := row()
	cmd.Key = "budget-pty-empty"
	if _, err := s.WriteSandboxPTY(ctx, cmd, id, terminal.ID, 0, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !row().Budget.LastActivityAt.Equal(*previous.Budget.LastActivityAt) {
		t.Fatal("empty PTY input was counted as activity")
	}
	cmd.Key = "budget-pty-write"
	write := func() {
		t.Helper()
		if _, err := s.WriteSandboxPTY(ctx, cmd, id, terminal.ID, 1, []byte("ls\\n"), nil); err != nil {
			t.Fatal(err)
		}
	}
	write()
	inputAt := row().Budget.LastActivityAt
	write()
	if !inputAt.After(*previous.Budget.LastActivityAt) || !row().Budget.LastActivityAt.Equal(*inputAt) || provider.terminal.NextInputSequence != 2 {
		t.Fatal("non-empty PTY input or replay incorrectly changed the activity clock")
	}
	cmd.Key = "accepted-exec"
	input := GuestAction{Executable: "/bin/true", WorkingDir: "/workspace", TimeoutSeconds: 30}
	exec, err := s.QueueExecution(ctx, cmd, id, input)
	if err != nil {
		t.Fatal(err)
	}
	accepted := row()
	replayed, err := s.QueueExecution(ctx, cmd, id, input)
	if err != nil || replayed.ID != exec.ID || !row().Budget.LastActivityAt.Equal(*accepted.Budget.LastActivityAt) {
		t.Fatalf("exec replay changed idle activity: %+v %v", replayed, err)
	}
	lease, err := s.claimOperation(ctx, "active-agent", operationLease)
	if err != nil || lease == nil || lease.ID != exec.ID {
		t.Fatalf("exec work lease: %+v %v", lease, err)
	}
	query(`UPDATE runtime_sandboxes SET last_activity_at=clock_timestamp()-interval '7 seconds' WHERE tenant_id=$1 AND id=$2`)
	schedule()
	if current := row(); current.ActiveOperation != exec.ID {
		t.Fatal("an execution with a valid operation lease did not protect the Guest")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE operations SET lease_until=clock_timestamp()-interval '1 second'
		WHERE tenant_id=$1 AND id=$2`, cmd.Actor.TenantID, exec.ID); err != nil {
		t.Fatal(err)
	}
	var scans sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		scans.Add(1)
		go func() { defer scans.Done(); errs <- s.scheduleSandboxExpiry(ctx) }()
	}
	scans.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	pausedOperation := row().ActiveOperation
	if pausedOperation == exec.ID {
		t.Fatal("an expired work lease still suppressed idle")
	}
	var enqueued int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM operations WHERE tenant_id=$1 AND resource_id=$2 AND kind='sandbox.expire'`,
		cmd.Actor.TenantID, id).Scan(&enqueued); err != nil || enqueued != 1 {
		t.Fatalf("concurrent schedulers did not commit one operation: %d %v", enqueued, err)
	}

	replacement, err := Open(ctx, os.Getenv("RUNISLE_TEST_DATABASE_URL"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Close()
	if err := replacement.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	process(replacement, sandboxExpireOperation, pausedOperation)
	paused := row()
	time.Sleep(80 * time.Millisecond)
	if paused.State != "PAUSED" || paused.Budget.RuntimeLimitAt != nil || provider.pauseCount != 1 ||
		paused.Readiness.HardExpiry == nil || paused.Readiness.HardExpiry.Reason != idleTimeoutReason ||
		row().Budget.RunningElapsedSeconds != paused.Budget.RunningElapsedSeconds || paused.Budget.RunningElapsedSeconds == 0 {
		t.Fatalf("pause did not freeze the persisted clock: %+v", paused)
	}
	cmd.Key = "resume-after-idle"
	resume, err := replacement.SandboxAction(ctx, cmd, id, "resume", nil)
	if err != nil {
		t.Fatal(err)
	}
	process(replacement, "", resume.ID)
	running := row()
	if running.State != "RUNNING" || running.canExecute() != nil || running.Budget.RunningElapsedSeconds < paused.Budget.RunningElapsedSeconds ||
		!running.Budget.RuntimeLimitAt.After(*b.Budget.RuntimeLimitAt) || running.Readiness.IncarnationID != paused.Readiness.IncarnationID {
		t.Fatalf("resume reset the accumulated clock or changed ownership: %+v", running.Budget)
	}

	// Set the same DB clock fields the production worker consumes. The stale
	// idle deadline is deliberately earlier to verify priority overrides time.
	query(`UPDATE runtime_sandboxes SET running_elapsed_us=60000000, state='RUNNING',
		last_activity_at=clock_timestamp()-interval '9 seconds' WHERE tenant_id=$1 AND id=$2`)
	cmd.Key = "too-late"
	_, err = replacement.QueueExecution(ctx, cmd, id, input)
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "EXPIRED" {
		t.Fatalf("work was accepted after the cumulative deadline: %v", err)
	}
	schedule()
	process(replacement, sandboxExpireOperation, row().ActiveOperation)
	ended := row()
	if ended.State != "KILLED" || ended.Readiness.HardExpiry == nil || ended.Readiness.HardExpiry.Reason != maxRuntimeReason {
		t.Fatalf("max runtime did not supersede idle: %+v", ended.Readiness.HardExpiry)
	}
}

func TestPostgresRuntimeBudgetUsesOnlyCurrentTestAttemptLease(t *testing.T) {
	f := createTestAllocationFixture(t)
	s, ctx := f.service, f.context
	attempt, err := f.prepare()
	if err != nil {
		t.Fatal(err)
	}
	cmd, input := f.createSandboxInput(attempt)
	idleTime, pause := int64(3), "pause"
	input.IdleTimeoutSeconds, input.IdleAction = &idleTime, &pause
	guest, err := s.CreateSandbox(ctx, cmd, input)
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.claimOperationSelection(ctx, "test-child", operationLease, "sandbox.create", true)
	if err != nil || job == nil || job.ID != guest.ID {
		t.Fatalf("sandbox claim: %+v %v", job, err)
	}
	if err := s.processRuntimeOperation(ctx, job); err != nil {
		t.Fatal(err)
	}
	confirmed, err := s.GetOperation(ctx, cmd.Actor, guest.ID)
	if err != nil || confirmed.State != "succeeded" {
		t.Fatalf("sandbox creation: %s %s %v", confirmed.State, valueOrEmpty(confirmed.ErrorCode), err)
	}

	id := *guest.ResourceID
	tenant := cmd.Actor.TenantID
	if _, err := s.pool.Exec(ctx, `UPDATE runtime_sandboxes SET last_activity_at=clock_timestamp()-interval '6 seconds' WHERE tenant_id=$1 AND id=$2`,
		tenant, id); err != nil {
		t.Fatal(err)
	}
	active := func() string {
		t.Helper()
		if err := s.scheduleSandboxExpiry(ctx); err != nil {
			t.Fatal(err)
		}
		b, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
		if err != nil {
			t.Fatal(err)
		}
		return b.ActiveOperation
	}
	if active() != guest.ID {
		t.Fatal("the running TestRun attempt did not keep its component active")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE operations SET test_attempt_id=$3 WHERE tenant_id=$1 AND id=$2`, tenant, guest.ID, NewID("stale-attempt")); err != nil {
		t.Fatal(err)
	}
	if active() == guest.ID {
		t.Fatal("an older test attempt borrowed the current test worker's lease")
	}
}

func TestPostgresRuntimeBudgetMigratesPriorObservations(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use the PostgreSQL test runner")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	root, err := Open(ctx, dsn, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	isolated := NewID("clock_upgrade")
	ident := pgx.Identifier{isolated}.Sanitize()
	if _, err := root.pool.Exec(ctx, `CREATE SCHEMA `+ident); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := root.pool.Exec(context.Background(), `DROP SCHEMA `+ident+` CASCADE`); err != nil {
			t.Error(err)
		}
	}()
	conf := root.pool.Config()
	conf.ConnConfig.RuntimeParams["search_path"] = isolated
	isolatedPool, err := pgxpool.NewWithConfig(ctx, conf)
	if err != nil {
		t.Fatal(err)
	}
	defer isolatedPool.Close()
	s := &Service{pool: isolatedPool, log: logger}
	migrationFiles, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	const target = "0032_sandbox_runtime_budget.sql"
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `CREATE TABLE schema_migrations (version text PRIMARY KEY, sha256 bytea NOT NULL)`); err != nil {
			return err
		}
		for _, file := range migrationFiles {
			if file.Name() >= target {
				break
			}
			data, err := migrations.ReadFile("migrations/" + file.Name())
			if err != nil {
				return err
			}
			digest := sha256.Sum256(data)
			if _, err := tx.Exec(ctx, string(data)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations VALUES($1,$2)`, file.Name(), digest[:]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	actor, _, err := s.Bootstrap(ctx, NewID("migration-tenant"), "Budget upgrade", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command{Actor: actor, RequestID: NewID("req"), Key: "init"}
	project, err := s.CreateProject(ctx, cmd, CreateProject{Name: "Budget upgrade"})
	if err != nil {
		t.Fatal(err)
	}
	var dbNow time.Time
	if err := s.pool.QueryRow(ctx, `SELECT statement_timestamp()`).Scan(&dbNow); err != nil {
		t.Fatal(err)
	}
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		for _, id := range []string{"previously-running", "previously-paused"} {
			op, err := enqueueRuntime(ctx, tx, actor, cmd, NewID("op"), project.ID, id, "sandbox.create", runtimeOperation{SandboxID: id})
			if err != nil {
				return err
			}
			state := "RUNNING"
			if id == "previously-paused" {
				state = "PAUSED"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO runtime_sandboxes
				(tenant_id,id,project_id,name,runtime_instance_id,provider_kind,provider_identity,template_revision_id,build_ref,build_marker_sha256,incarnation_id,
					creation_key,active_operation_id,state,hard_expires_at,last_observed_at)
				VALUES($1,$2,$3,$2,'runtime','native_firecracker','host','template','build','marker',$4,$2,$5,$6,$7,$8)`,
				actor.TenantID, id, project.ID, NewID("inc"), op.ID, state, dbNow.Add(time.Hour), dbNow.Add(-time.Second)); err != nil {
				return err
			}
			for _, item := range []struct {
				state   string
				seconds int
			}{{"RUNNING", 90}, {"RUNNING", 80}, {"PAUSED", 60}, {"UNKNOWN", 59},
				{"RUNNING", 20}, {"RUNNING", 5}, {"PAUSED", 1}} {
				if state == "RUNNING" && item.seconds == 1 {
					continue
				}
				if err := publish(ctx, tx, actor.TenantID, &project.ID, &op.ID, "sandbox.observed", id, item.state); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `UPDATE event_outbox SET created_at=$2 WHERE tenant_id=$1
					AND sequence=(SELECT last_sequence FROM tenant_event_sequences WHERE tenant_id=$1)`,
					actor.TenantID, dbNow.Add(-time.Duration(item.seconds)*time.Second)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 2; n++ {
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if quota, err := s.GetMatrixQuota(ctx, actor); err != nil || quota != (MatrixQuota{Cells: 24, Parallelism: 4, Attempts: 2, Timeout: 86400, Version: 1}) {
		t.Fatalf("tenant missing compatible matrix defaults after upgrade: %+v %v", quota, err)
	}
	type clock struct {
		elapsed       int64
		since, active *time.Time
	}
	read := func(id string) clock {
		t.Helper()
		var c clock
		if err := s.pool.QueryRow(ctx, `SELECT running_elapsed_us,running_since,last_activity_at
			FROM runtime_sandboxes WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id).Scan(&c.elapsed, &c.since, &c.active); err != nil {
			t.Fatal(err)
		}
		return c
	}
	running, paused := read("previously-running"), read("previously-paused")
	if running.elapsed != 30_000_000 || running.since == nil || !running.since.Equal(dbNow.Add(-20*time.Second)) ||
		running.active == nil || running.active.Before(dbNow) || paused.elapsed != 49_000_000 || paused.since != nil || paused.active != nil {
		t.Fatalf("upgrade reset old work or counted pause: %+v %+v", running, paused)
	}
}

func TestPostgresRuntimeBudgetIdleE2BReclaimsWithoutDuplicatePause(t *testing.T) {
	s, ctx, cmd, project, _ := storageFixture(t)
	provider := new(e2bReclaimFixture)
	binding := RuntimeBinding{TenantID: cmd.Actor.TenantID, InstanceID: "budget-resume-runtime", TemplateRevisionID: "budget-resume-image",
		BuildRef: "studio/image:a31d2d87-c198-4686-b5db-a637b5c0c109", BuildMarkerSHA256: strings.Repeat("f", 64), Provider: provider}
	if err := s.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	idle, maxTime, pause := int64(4), int64(80), "pause"
	cmd.Key = "e2b-budget-create"
	create, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: project.ID, MaxRuntimeSeconds: &maxTime,
		IdleTimeoutSeconds: &idle, IdleAction: &pause})
	if err != nil {
		t.Fatal(err)
	}
	id := *create.ResourceID
	proc := func(worker, kind string) *claim {
		t.Helper()
		job, err := s.claimOperationKind(ctx, worker, operationLease, kind)
		if err != nil || job == nil {
			t.Fatalf("claim %s: %+v %v", worker, job, err)
		}
		if err := s.processRuntimeOperation(ctx, job); err != nil {
			t.Fatal(err)
		}
		return job
	}
	proc("create", "")
	if _, err := s.pool.Exec(ctx, `UPDATE runtime_sandboxes SET last_activity_at=clock_timestamp()-interval '5 seconds'
		WHERE tenant_id=$1 AND id=$2`, cmd.Actor.TenantID, id); err != nil {
		t.Fatal(err)
	}
	if err := s.scheduleSandboxExpiry(ctx); err != nil {
		t.Fatal(err)
	}
	first := proc("idle-first-dispatch", sandboxExpireOperation)
	if _, err := s.pool.Exec(ctx, `UPDATE operations SET available_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`,
		cmd.Actor.TenantID, first.ID); err != nil {
		t.Fatal(err)
	}
	second := proc("idle-reclaim", sandboxExpireOperation)
	box, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
	if second.ID != first.ID || second.Epoch <= first.Epoch || err != nil || provider.pauseEffects != 1 || box.State != "HIBERNATED" ||
		box.Readiness.HardExpiry == nil || box.Readiness.HardExpiry.Reason != idleTimeoutReason || box.Budget.RuntimeLimitAt != nil {
		t.Fatalf("the E2B idle dispatch was duplicated or the hibernation lost evidence: %+v %v", box, err)
	}
}
