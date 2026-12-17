package platform

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func claimedTestFixture(t *testing.T) (*Service, context.Context, Actor, Project, testPreview, testRun, *claim) {
	t.Helper()
	s, ctx := integrationService(t)
	actor, _, err := s.Bootstrap(ctx, NewID("tenant"), "TestRun recovery", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command{Actor: actor, RequestID: NewID("req"), Key: "matrix-project"}
	project, err := s.CreateProject(ctx, cmd, CreateProject{Name: "TestRun recovery", Kind: "empty"})
	if err != nil {
		t.Fatal(err)
	}
	s.runtimes = []RuntimeBinding{{TenantID: actor.TenantID, InstanceID: "test-recovery-runtime",
		Provider: new(restartSnapshotFixture), NativePlaywrightPolicy: "isolated-test"}}
	route := json.RawMessage(`{"kind":"direct"}`)
	preview := testPreview{ID: NewID("preview"), ProjectID: project.ID, PlanID: NewID("test-plan"), PlanRevision: NewID("test-plan-rev"),
		ProjectRevision: *project.RevisionID, Cells: []testCell{{ID: NewID("cell"), PlanID: NewID("cell-plan"), Capability: "supported", Required: true,
			Route: &route}}, RequiredSupported: 1}
	var run testRun
	var opID string
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		args := []any{actor.TenantID, project.ID, preview.PlanID, preview.PlanRevision}
		if _, err := tx.Exec(ctx, `INSERT INTO test_plans(tenant_id,project_id,id,current_revision_id) VALUES($1,$2,$3,$4)`, args...); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO test_plan_revisions(tenant_id,project_id,plan_id,id,revision_number,name,spec,spec_sha256)
			VALUES($1,$2,$3,$4,1,'Failure recovery','{}',$5)`, append(args, strings.Repeat("a", 64))...); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO test_matrix_previews(tenant_id,project_id,plan_id,plan_revision_id,id,project_revision_id,result)
			VALUES($1,$2,$3,$4,$5,$6,$7)`, append(args, preview.ID, preview.ProjectRevision, preview)...); err != nil {
			return err
		}
		run, err = s.persistTestRun(ctx, tx, actor, cmd, preview, "require_all_supported")
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `UPDATE operations SET max_attempts=1 WHERE tenant_id=$1 AND kind='test.run' AND resource_id=$2 RETURNING id`,
			actor.TenantID, run.ID).Scan(&opID)
	}); err != nil {
		t.Fatal(err)
	}
	old, err := s.claimOperationQueue(ctx, "first", operationLease, true)
	if err != nil || old == nil || old.ID != opID {
		t.Fatalf("initial claim: %v %v", old, err)
	}
	return s, ctx, actor, project, preview, run, old
}

func TestPostgresTestRunLeaseExhaustionAndFencing(t *testing.T) {
	s, ctx, actor, project, _, run, old := claimedTestFixture(t)
	opID := old.ID
	job := run.Jobs[0]
	attempt := newTestAttempt()
	finished := attempt
	finished.State, finished.Error, finished.FinishedAt, finished.Cleanup.State = "failed", ptrTestString("ASSERTION_FAILED"), testNow(), "completed"
	job.setAttempt(finished)
	if err := s.writeTestJob(ctx, old, &run, job); err != nil {
		t.Fatal(err)
	}
	policy := &testRetryPolicy{Attempts: 2, On: []string{"assertion_failed"}}
	if _, err := s.prepareNativeAttempt(ctx, old, &run, &job, nil, policy, time.Now()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired TestRun attempted to prepare a retry: %v", err)
	}
	beforeRecovery, err := readTestRun(ctx, s.pool, actor.TenantID, project.ID, run.ID)
	if err != nil || len(beforeRecovery.Jobs) != 1 || len(beforeRecovery.Jobs[0].Attempts) != 1 || beforeRecovery.Jobs[0].Attempts[0].State != "failed" {
		t.Fatalf("deadline handling changed the original attempt: %+v %v", beforeRecovery.Jobs, err)
	}
	job.setAttempt(attempt)
	if err := s.writeTestJob(ctx, old, &run, job); err != nil {
		t.Fatal(err)
	}
	expire := func() {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `UPDATE operations SET lease_until=clock_timestamp()-interval '1 millisecond' WHERE tenant_id=$1 AND id=$2`,
			actor.TenantID, opID); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	rescue, err := s.claimOperationQueue(ctx, "rescue", operationLease, true)
	if err != nil || rescue == nil || rescue.Epoch <= old.Epoch || rescue.Attempts != 2 {
		t.Fatalf("expected one fenced cleanup lease: %v %v", rescue, err)
	}
	intruder := newTestAttempt()
	if err := s.saveTestAttempt(ctx, old, &run, &job, &attempt, 3600, []testArtifactData{newTestProof(map[string]string{"proof": "stale"}, false)}); !errors.Is(err, errLeaseLost) {
		t.Fatalf("stale worker wrote artifact or result: %v", err)
	}
	job.setAttempt(intruder)
	if err := s.writeTestJob(ctx, old, &run, job); !errors.Is(err, errLeaseLost) {
		t.Fatalf("stale worker replaced the attempt: %v", err)
	}
	expire()
	if next, err := s.claimOperationQueue(ctx, "after-exhaustion", operationLease, true); err != nil || next != nil {
		t.Fatalf("lease exhaustion did not converge: %v %v", next, err)
	}
	current, err := readTestRun(ctx, s.pool, actor.TenantID, project.ID, run.ID)
	if err != nil || len(current.Jobs) != 1 || len(current.Jobs[0].Attempts) != 1 || current.Jobs[0].Attempts[0].ID != attempt.ID ||
		len(current.Jobs[0].Attempts[0].Artifacts) != 0 || current.State != "failed" || current.Outcome != "incomplete" || current.Summary.AllPassed ||
		current.Jobs[0].Attempts[0].Cleanup.State != "failed" || current.Summary.Pending != 0 {
		t.Fatalf("unexpected exhausted state: %+v %v", current, err)
	}
	op, err := s.GetOperation(ctx, actor, opID)
	if err != nil || op.State != "failed" || valueOrEmpty(op.ErrorCode) != "LEASE_EXPIRED" {
		t.Fatalf("exhausted operation: %+v %v", op, err)
	}
}
