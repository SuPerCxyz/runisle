package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

type testRunPayload struct {
	RunID string `json:"test_run_id"`
}

func summarizeTestRun(jobs []testJob) (result testRunSummary) {
	optionalRunning := false
	for _, job := range jobs {
		if !job.Required {
			if failedTestJob(job) {
				result.OptionalBad++
			}
			optionalRunning = optionalRunning || testJobInProgress(job)
			continue
		}
		result.Total++
		if job.Capability == "unverified" {
			result.Unverified++
		} else if job.Capability == "unsupported" {
			result.Unsupported++
		}
		switch job.State {
		case "passed":
			result.Passed++
		case "failed", "error", "timed_out":
			result.Failed++
		case "cancelled":
			result.Cancelled++
		case "skipped":
			result.Skipped++
		case "queued", "running", "provisioning", "collecting_artifacts":
			result.Pending++
		}
	}
	result.AllPassed = result.Total > 0 && result.Total == result.Passed && result.OptionalBad == 0 && !optionalRunning
	return result
}

func failedTestJob(job testJob) bool {
	return job.State == "failed" || job.State == "error" || job.State == "timed_out" ||
		job.State == "blocked" && valueOrEmpty(job.Error) == "TARGET_ORIGIN_DENIED"
}

func testJobInProgress(job testJob) bool {
	return job.State == "queued" || job.State == "provisioning" || job.State == "running" || job.State == "collecting_artifacts"
}

func (s *Service) runTestWorker(ctx context.Context, childOnly bool) {
	worker := NewID("test-worker")
	kind, process := "test.run", s.processTestRun
	if childOnly {
		kind, process = "", s.processRuntimeOperation
	}
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		poll, stop := context.WithTimeout(ctx, 4*time.Second)
		job, err := s.claimOperationSelection(poll, worker, operationLease, kind, childOnly)
		stop()
		if err == nil && job != nil {
			err = process(ctx, job)
		}
		if err != nil && !errors.Is(err, errLeaseLost) && ctx.Err() == nil {
			s.log.Error("test worker interrupted", "error_type", fmt.Sprintf("%T", err))
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

func (s *Service) processTestRun(ctx context.Context, claim *claim) error {
	var payload testRunPayload
	if claim.ProjectID == nil || json.Unmarshal(claim.Payload, &payload) != nil || !ValidID(payload.RunID) {
		return Invalid("The persisted test operation is invalid.")
	}
	var actor Actor
	var authErr error
	var preview testPreview
	var spec testPlanSpec
	var run testRun
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, claim)
		if err != nil {
			return err
		}
		actor, authErr = currentActor(ctx, tx, claim.Command.Actor)
		if authErr == nil {
			authErr = requireAdmin(tx, actor)
		}
		tenant := claim.Command.Actor.TenantID
		run, err = readTestRun(ctx, tx, tenant, *claim.ProjectID, payload.RunID)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT result,coalesce(derived_from_run_id,''),coalesce(original_required_total,0)
			FROM test_matrix_previews WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
			tenant, run.ProjectID, run.PreviewID).Scan(&preview, &preview.derivedFrom, &preview.originalRequired); err != nil {
			return err
		}
		if authErr == nil && preview.Hash != run.PreviewHash {
			authErr = conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The fixed preview has changed since this run was accepted.")
		}
		plan, err := readTestPlan(ctx, tx, tenant, run.ProjectID, run.PlanID, run.PlanRevision)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(plan.Spec, &spec); err != nil {
			return err
		}
		if state == "cancel_requested" {
			run.State = "cancelling"
		} else {
			run.State = "running"
		}
		run.Version++
		return writeRunProjection(ctx, tx, tenant, run)
	})
	if err != nil {
		return err
	}
	var cancelled atomic.Bool
	cancelled.Store(run.State == "cancelling")
	jobContext, leaseContext, stop := s.watchRuntimeLease(ctx, claim, &cancelled)
	defer stop()
	deadline := run.CreatedAt.Add(time.Duration(spec.Timeout) * time.Second)
	bounded, limit := context.WithDeadline(jobContext, deadline)
	defer limit()
	if err := s.executeTestCells(bounded, leaseContext, claim, actor, &run, preview, spec, deadline, authErr, &cancelled); err != nil {
		return err
	}
	if leaseContext.Err() != nil {
		return context.Cause(leaseContext)
	}
	return s.finishTestRun(ctx, claim, run, preview, spec, authErr)
}

func (s *Service) finishTestRun(ctx context.Context, claim *claim, run testRun, preview testPreview, spec testPlanSpec, authErr error) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, claim)
		if err != nil {
			return err
		}
		var current testRun
		if err := tx.QueryRow(ctx, `SELECT result FROM test_runs WHERE tenant_id=$1 AND project_id=$2 AND id=$3 FOR UPDATE`,
			claim.Command.Actor.TenantID, run.ProjectID, run.ID).Scan(&current); err != nil {
			return err
		}
		run.Summary = summarizeTestRun(run.Jobs)
		if err := applyTestRunCoverage(ctx, tx, claim.Command.Actor.TenantID, &run); err != nil {
			return err
		}
		run.State, run.Outcome, run.FinishedAt = "completed", "incomplete", testNow()
		operationState := "succeeded"
		var problem *Error
		if state == "cancel_requested" {
			run.State, run.Outcome, run.Summary.AllPassed, operationState = "cancelled", "cancelled", false, "cancelled"
		} else if claim.Attempts > claim.MaxAttempts {
			run.State, run.Outcome, run.Summary.AllPassed, operationState = "failed", "incomplete", false, "failed"
			problem = &Error{Code: "TEST_WORKER_LEASE_EXHAUSTED", Message: "The worker lost its normal TestRun leases.", Status: 503}
		} else if run.Summary.AllPassed {
			run.Outcome = "all_passed"
		} else if run.Summary.Failed+run.Summary.OptionalBad > 0 {
			run.Outcome = "failed"
		}
		if operationState == "succeeded" && authErr == nil {
			if err := mergeTestReports(ctx, tx, claim.Command.Actor, &run, preview, spec); err != nil {
				if !errors.As(err, &problem) {
					return err
				}
				run.State, run.Outcome, run.Summary.AllPassed, operationState = "failed", "incomplete", false, "failed"
			}
		}
		run.Version = current.Version + 1
		if err := writeRunProjection(ctx, tx, claim.Command.Actor.TenantID, run); err != nil {
			return err
		}
		return finishOperation(ctx, tx, claim, operationState, problem, 0)
	})
}

func (s *Service) executeTestCells(ctx, lease context.Context, claim *claim, actor Actor, run *testRun, preview testPreview,
	spec testPlanSpec, deadline time.Time, authErr error, cancelled *atomic.Bool) error {
	type cellWork struct {
		index int
		job   testJob
		cell  testCell
		err   error
	}
	work := make([]cellWork, 0, len(run.Jobs))
	failed := false
	for index, job := range run.Jobs {
		if !testJobInProgress(job) && !job.mayRetry(spec.Retry) {
			failed = failed || failedTestJob(job)
			continue
		}
		cellIndex := slices.IndexFunc(preview.Cells, func(cell testCell) bool { return cell.ID == job.CellID && cell.PlanID == job.CellPlan })
		if cellIndex < 0 {
			return conflicts("PLAN_STALE", "A scheduled cell no longer matches its fixed preview.")
		}
		work = append(work, cellWork{index: index, job: job, cell: preview.Cells[cellIndex]})
	}
	// A replacement worker settles already allocated attempts before assigning capacity to new cells.
	slices.SortStableFunc(work, func(a, b cellWork) int { return testJobRunOrder(a.job) - testJobRunOrder(b.job) })
	parallelism := max(1, min(preview.Budget.Parallelism, MaxTestParallelism))
	for wave := range slices.Chunk(work, parallelism) {
		if lease.Err() != nil {
			return context.Cause(lease)
		}
		var tasks sync.WaitGroup
		for i := range wave {
			item := &wave[i]
			tasks.Go(func() {
				current := *run
				item.err = s.executeTestCell(ctx, lease, claim, actor, &current, &item.job, item.cell, preview,
					spec, deadline, authErr, spec.FailFast && failed, cancelled)
			})
		}
		tasks.Wait()
		var err error
		for _, item := range wave {
			run.Jobs[item.index] = item.job
			failed = failed || failedTestJob(item.job)
			err = errors.Join(err, item.err)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func testJobRunOrder(job testJob) int {
	if attempt := job.lastAttempt(); attempt != nil && attempt.FinishedAt == nil {
		return 0
	}
	return 1
}

func (s *Service) executeTestCell(ctx, lease context.Context, claim *claim, actor Actor, run *testRun, job *testJob, cell testCell,
	preview testPreview, spec testPlanSpec, deadline time.Time, authErr error, failFast bool, cancelled *atomic.Bool) error {
	for {
		retrying := job.mayRetry(spec.Retry)
		terminal := authErr
		if terminal == nil && cancelled.Load() {
			terminal = errTestRunCancelled
		}
		if terminal == nil && claim.Attempts > claim.MaxAttempts {
			terminal = conflicts("TEST_WORKER_LEASE_EXHAUSTED", "The TestRun worker is settling resources after lease exhaustion.")
		}
		if terminal == nil {
			terminal = ctx.Err()
		}
		if terminal == nil && (len(spec.Components) != 1 || cell.disabledTopology()) {
			terminal = unsupportedTestRoute()
			if retrying {
				job.State, job.Error, job.FinishedAt = "blocked", ptrTestString("ENVIRONMENT_REVALIDATION_REQUIRED"), testNow()
				return s.writeTestJob(lease, claim, run, *job)
			}
		}
		if terminal == nil && failFast && len(job.Attempts) == 0 {
			job.State, job.Error, job.FinishedAt = "skipped", ptrTestString("FAIL_FAST"), testNow()
			return s.writeTestJob(lease, claim, run, *job)
		}
		if terminal == nil && (job.State == "queued" || retrying) {
			terminal = s.revalidateTestPreviewForDispatch(ctx, actor, preview, cell.ID)
		}
		if lease.Err() != nil {
			return context.Cause(lease)
		}
		if retrying && terminal != nil {
			return nil
		}
		before := len(job.Attempts)
		if err := s.runNativeTestJob(ctx, lease, claim, actor, run, job, cell, spec, deadline, terminal, cancelled); err != nil {
			return err
		}
		if !job.mayRetry(spec.Retry) || retrying && len(job.Attempts) == before {
			return nil
		}
	}
}

func failExhaustedTestRun(ctx context.Context, tx pgx.Tx, claim *claim) error {
	var payload testRunPayload
	if claim.ProjectID == nil || json.Unmarshal(claim.Payload, &payload) != nil || !ValidID(payload.RunID) {
		return nil
	}
	tenant := claim.Command.Actor.TenantID
	run, err := readTestRun(ctx, tx, tenant, *claim.ProjectID, payload.RunID)
	if err != nil {
		return err
	}
	for i, job := range run.Jobs {
		switch job.State {
		case "queued", "provisioning", "running", "collecting_artifacts":
			job.State, job.Error, job.FinishedAt = "error", ptrTestString("TEST_WORKER_LEASE_EXHAUSTED"), testNow()
			if attempt := job.lastAttempt(); attempt != nil {
				attempt.State, attempt.Error, attempt.FinishedAt = job.State, job.Error, job.FinishedAt
				attempt.Cleanup.State, attempt.Cleanup.Reason = "failed", ptrTestString("The worker lost its cleanup lease before confirmation.")
				job.setAttempt(*attempt)
			}
			if _, err := tx.Exec(ctx, `UPDATE test_jobs SET result=$5 WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND cell_id=$4`,
				tenant, run.ProjectID, run.ID, job.CellID, job); err != nil {
				return err
			}
			run.Jobs[i] = job
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE operations SET status='cancel_requested',version=version+1
		WHERE tenant_id=$1 AND parent_test_operation_id=$2 AND kind IN ('sandbox.create','sandbox.exec') AND status IN ('pending','running')`,
		tenant, claim.ID); err != nil {
		return err
	}
	run.Summary = summarizeTestRun(run.Jobs)
	run.State, run.Outcome, run.Summary.AllPassed, run.FinishedAt = "failed", "incomplete", false, testNow()
	run.Version++
	return writeRunProjection(ctx, tx, tenant, run)
}

func (s *Service) revalidateTestPreviewForDispatch(ctx context.Context, actor Actor, preview testPreview, cellID string) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		if err := authorizeProjectWrite(ctx, tx, actor, preview.ProjectID); err != nil {
			return err
		}
		_, err := s.revalidateTestPreview(ctx, tx, actor, preview, cellID)
		return err
	})
}

func (s *Service) writeTestJob(ctx context.Context, claim *claim, run *testRun, job testJob) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, claim)
		if err != nil {
			return err
		}
		return writeTestJobProjection(ctx, tx, claim.Command.Actor.TenantID, run, job, state)
	})
}

func writeTestJobProjection(ctx context.Context, tx pgx.Tx, tenant string, run *testRun, job testJob, operationState string) error {
	if _, err := tx.Exec(ctx, `UPDATE test_jobs SET result=$5 WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND cell_id=$4`,
		tenant, run.ProjectID, run.ID, job.CellID, job); err != nil {
		return err
	}
	persisted, err := readTestRun(ctx, tx, tenant, run.ProjectID, run.ID)
	if err != nil {
		return err
	}
	if operationState == "cancel_requested" {
		persisted.State = "cancelling"
	}
	persisted.Summary, persisted.Version = summarizeTestRun(persisted.Jobs), persisted.Version+1
	persisted.Summary.AllPassed = false
	if err := writeRunProjection(ctx, tx, tenant, persisted); err != nil {
		return err
	}
	run.Version, run.State = persisted.Version, persisted.State
	return nil
}

func writeRunProjection(ctx context.Context, tx pgx.Tx, tenant string, run testRun) error {
	run.Jobs = []testJob{}
	_, err := tx.Exec(ctx, `UPDATE test_runs SET state=$4,result=$5 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
		tenant, run.ProjectID, run.ID, run.State, run)
	return err
}

func waitNativeTestChild(ctx context.Context, service *Service, actor Actor, operation Operation) (Operation, error) {
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		switch operation.State {
		case "succeeded":
			return operation, nil
		case "failed", "cancelled":
			return operation, testOperationError(operation)
		}
		select {
		case <-ctx.Done():
			return operation, ctx.Err()
		case <-ticker.C:
		}
		next, err := service.GetOperation(ctx, actor, operation.ID)
		if err != nil {
			return operation, err
		}
		operation = next
	}
}

func testNow() *time.Time {
	now := time.Now().UTC()
	return &now
}

func ptrTestString(value string) *string { return &value }
