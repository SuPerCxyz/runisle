package platform

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestPostgresShardReportAuthority(t *testing.T) {
	s, ctx := integrationService(t)
	a, _, err := s.Bootstrap(ctx, NewID("tenant"), "Report authority", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command{Actor: a, RequestID: NewID("req"), Key: "make-project"}
	project, err := s.CreateProject(ctx, cmd, CreateProject{Name: "Report authority", Kind: "empty"})
	if err != nil {
		t.Fatal(err)
	}
	var spec testPlanSpec
	spec.Artifacts.Kinds = []string{"junit"}
	part := newTestAttempt()
	part.State, part.FinishedAt, part.Cleanup.State = "passed", testNow(), "completed"
	part.Counts.Total, part.Counts.Passed = 1, 1
	part.Coverage = &testCoverage{Complete: true, Shard: testShard{Index: 1, Count: 2}}
	run := testRun{ID: NewID("run"), ProjectID: project.ID, Jobs: []testJob{{Required: true, State: "passed", Attempts: []testAttempt{part}}}}
	// An unfinished shard group has no output. Revoking authority after the
	// original claim must still block report derivation at finalization.
	check := func(code string) {
		t.Helper()
		err := s.transaction(ctx, func(tx pgx.Tx) error { return mergeTestReports(ctx, tx, a, &run, testPreview{}, spec) })
		var problem *Error
		if code == "" && err != nil || code != "" && (!errors.As(err, &problem) || problem.Code != code) {
			t.Fatalf("expected %q, got %v", code, err)
		}
		if run.Jobs[0].Attempts[0].Cleanup.State != "completed" {
			t.Fatal("cleanup was overwritten")
		}
	}
	check("")
	run.ProjectID = NewID("project")
	check("NOT_FOUND")
	run.ProjectID = project.ID
	if _, err = s.pool.Exec(ctx, `UPDATE tenant_memberships SET role='member',version=version+1 WHERE tenant_id=$1 AND user_id=$2`, a.TenantID, a.UserID); err != nil {
		t.Fatal(err)
	}
	check("FORBIDDEN")
	if _, err = s.pool.Exec(ctx, `UPDATE api_keys SET revoked_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`, a.TenantID, a.KeyID); err != nil {
		t.Fatal(err)
	}
	check("AUTH_REQUIRED")
}

func TestPostgresShardReportFinalization(t *testing.T) {
	s, ctx, actor, project, preview, run, old := claimedTestFixture(t)
	job := run.Jobs[0]
	part := newTestAttempt()
	part.State, part.FinishedAt, part.Cleanup.State = "passed", testNow(), "completed"
	part.Counts.Total, part.Counts.Passed = 1, 1
	part.Coverage = &testCoverage{Complete: true, Shard: testShard{Index: 1, Count: 2}}
	job.setAttempt(part)
	if err := s.writeTestJob(ctx, old, &run, job); err != nil {
		t.Fatal(err)
	}
	run.Jobs[0] = job
	if _, err := s.pool.Exec(ctx, `UPDATE api_keys SET revoked_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`, actor.TenantID, actor.KeyID); err != nil {
		t.Fatal(err)
	}
	var spec testPlanSpec
	spec.Artifacts.Kinds = []string{"junit"}
	if err := s.finishTestRun(ctx, old, run, preview, spec, nil); err != nil {
		t.Fatal(err)
	}
	current, err := readTestRun(ctx, s.pool, actor.TenantID, project.ID, run.ID)
	if err != nil || current.State != "failed" || current.Outcome != "incomplete" || current.Summary.AllPassed || len(current.Jobs) != 1 || len(current.Jobs[0].Attempts) != 1 || current.Jobs[0].Attempts[0].Cleanup.State != "completed" || len(current.Jobs[0].Attempts[0].Artifacts) != 0 {
		t.Fatalf("revoked run lost evidence or published an invalid result: %v", err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM operations o JOIN audit_logs a ON a.tenant_id=o.tenant_id AND a.resource_id=o.id
 WHERE o.tenant_id=$1 AND o.id=$2 AND o.status='failed' AND o.error_code='AUTH_REQUIRED' AND a.outcome='failed' AND a.action='operation.finished'`, actor.TenantID, old.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed operation or audit missing: %d %v", count, err)
	}
}
