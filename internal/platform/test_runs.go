package platform

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type testJob struct {
	ID          string          `json:"job_id"`
	RunID       string          `json:"test_run_id"`
	CellID      string          `json:"cell_id"`
	CellPlan    string          `json:"cell_plan_id"`
	Required    bool            `json:"required"`
	Capability  string          `json:"capability_status"`
	State       string          `json:"state"`
	Attempts    []testAttempt   `json:"attempts"`
	Flaky       bool            `json:"flaky"`
	Workspaces  []testWorkspace `json:"component_workspaces"`
	Executions  []string        `json:"execution_ids"`
	Artifacts   []string        `json:"artifact_ids"`
	Checkpoints []string        `json:"checkpoint_ids"`
	Error       *string         `json:"error_code"`
	StartedAt   *time.Time      `json:"started_at"`
	FinishedAt  *time.Time      `json:"finished_at"`
}

type testRunSummary struct {
	Total       int  `json:"required_total"`
	Passed      int  `json:"required_passed"`
	Failed      int  `json:"required_failed"`
	Unsupported int  `json:"required_unsupported"`
	Unverified  int  `json:"required_unverified"`
	Pending     int  `json:"required_pending"`
	Cancelled   int  `json:"required_cancelled"`
	Skipped     int  `json:"required_skipped"`
	OptionalBad int  `json:"optional_failed"`
	AllPassed   bool `json:"all_passed"`
}

type testRun struct {
	ID              string         `json:"test_run_id"`
	ProjectID       string         `json:"project_id"`
	PlanID          string         `json:"test_plan_id"`
	PlanRevision    string         `json:"test_plan_revision_id"`
	PreviewID       string         `json:"preview_id"`
	State           string         `json:"state"`
	Outcome         string         `json:"outcome"`
	ProjectRevision string         `json:"project_revision_manifest_id"`
	Fingerprint     string         `json:"dependency_fingerprint"`
	PreviewHash     string         `json:"desired_preview_sha256"`
	Jobs            []testJob      `json:"jobs"`
	Summary         testRunSummary `json:"summary"`
	CreatedAt       time.Time      `json:"created_at"`
	FinishedAt      *time.Time     `json:"finished_at"`
	Version         int            `json:"version"`
}

func readTestRun(ctx context.Context, query sessionQuery, tenant, project, id string) (testRun, error) {
	var result testRun
	if err := query.QueryRow(ctx, `SELECT result FROM test_runs WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, tenant, project, id).Scan(&result); err != nil {
		return result, visibleError(err)
	}
	err := loadTestJobs(ctx, query, tenant, &result)
	return result, err
}

func loadTestJobs(ctx context.Context, query sessionQuery, tenant string, run *testRun) error {
	rows, err := query.Query(ctx, `SELECT result FROM test_jobs WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 ORDER BY position`, tenant, run.ProjectID, run.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	run.Jobs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (testJob, error) {
		var job testJob
		err := row.Scan(&job)
		return job, err
	})
	return err
}

func listTestRuns(ctx context.Context, query sessionQuery, actor Actor, a environmentArgs) (environmentPage[testRun], error) {
	limit := a.num("limit", 50)
	rows, err := query.Query(ctx, `SELECT result FROM test_runs WHERE tenant_id=$1 AND project_id=$2 AND id>$3
		AND ($4='' OR state=$4) AND ($5='' OR plan_id=$5) ORDER BY id LIMIT $6`,
		actor.TenantID, a.text("project_id"), a.text("cursor"), a.text("state"), a.text("test_plan_id"), limit+1)
	if err != nil {
		return environmentPage[testRun]{}, err
	}
	defer rows.Close()
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (testRun, error) {
		var run testRun
		err := row.Scan(&run)
		return run, err
	})
	if err != nil {
		return environmentPage[testRun]{}, err
	}
	page := environmentPageOf(items, limit, func(item testRun) string { return item.ID })
	for i := range page.Items {
		if err := loadTestJobs(ctx, query, actor.TenantID, &page.Items[i]); err != nil {
			return environmentPage[testRun]{}, err
		}
	}
	return page, nil
}

func listTestArtifacts(ctx context.Context, query sessionQuery, actor Actor, a environmentArgs) (environmentPage[json.RawMessage], error) {
	project, run, limit := a.text("project_id"), a.text("test_run_id"), a.num("limit", 50)
	var id string
	if err := query.QueryRow(ctx, `SELECT id FROM test_runs WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
		actor.TenantID, project, run).Scan(&id); err != nil {
		return environmentPage[json.RawMessage]{}, visibleError(err)
	}
	rows, err := query.Query(ctx, `SELECT id,result FROM test_artifacts WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3
		AND id>$4 AND body IS NOT NULL AND expires_at>clock_timestamp() AND ($5='' OR cell_id=$5) AND ($6='' OR result->>'job_id'=$6)
		ORDER BY id LIMIT $7`, actor.TenantID, project, run, a.text("cursor"), a.text("cell_id"), a.text("job_id"), limit+1)
	if err != nil {
		return environmentPage[json.RawMessage]{}, err
	}
	defer rows.Close()
	items := make([]json.RawMessage, 0, limit)
	var next *string
	for rows.Next() {
		var rowID string
		var artifact json.RawMessage
		if err := rows.Scan(&rowID, &artifact); err != nil {
			return environmentPage[json.RawMessage]{}, err
		}
		if len(items) == limit {
			next = &id
			break
		}
		items, id = append(items, artifact), rowID
	}
	return environmentPage[json.RawMessage]{Items: items, Next: next}, rows.Err()
}

func (s *Service) revalidateTestPreview(ctx context.Context, tx pgx.Tx, actor Actor, preview testPreview, dispatchCell string) (time.Time, error) {
	plan, err := readTestPlanForPreview(ctx, tx, actor, preview)
	if err != nil {
		return time.Time{}, err
	}
	var spec testPlanSpec
	if err := json.Unmarshal(plan.Spec, &spec); err != nil {
		return time.Time{}, err
	}
	if err := s.validateTestPlan(ctx, tx, actor.TenantID, preview.ProjectID, spec); err != nil {
		return time.Time{}, err
	}
	if err := preview.checkCoverage(spec); err != nil {
		return time.Time{}, err
	}
	for _, cell := range preview.Cells {
		if (cell.Route != nil || cell.Capability == "supported") && cell.disabledTopology() {
			return time.Time{}, unsupportedTestRoute()
		}
	}
	if err := s.verifyMatrixCapacity(ctx, tx, actor.TenantID, preview, dispatchCell); err != nil {
		return time.Time{}, err
	}
	seen := make(map[string]bool)
	for _, cell := range preview.Cells {
		target, err := fixedTestCellTarget(ctx, tx, actor.TenantID, preview.ProjectID, cell)
		if err != nil {
			return time.Time{}, err
		}
		if cell.disabledTopology() {
			continue
		}
		remotePlan, remote := remoteCellPlan(cell)
		if remote {
			fixed := remotePlan
			current, _, expires, err := s.verifyRemoteBrowserPlan(ctx, tx, actor, target, &fixed.Request)
			if err != nil {
				if reason, visible := domainTestReason(err); visible {
					return time.Time{}, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", reason)
				}
				return time.Time{}, err
			}
			preview.boundExpiry(&expires)
			if current.Hash != fixed.Hash {
				return time.Time{}, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The remote browser's verified configuration or observation changed.")
			}
		}
		for _, component := range cell.Components {
			guarded := cell.Capability == "supported" && !remote && component.Key == cell.RunnerKey && component.BrowserExecution != nil
			if component.PlanID == nil || !guarded && seen[*component.PlanID] {
				continue
			}
			seen[*component.PlanID] = true
			fixed, err := readEnvironmentPlan(ctx, tx, actor, *component.PlanID)
			if err != nil {
				return time.Time{}, err
			}
			image, err := s.validateEnvironmentPlan(ctx, tx, actor, fixed, true, &target)
			if err != nil {
				var invalid *Error
				if errors.As(err, &invalid) && invalid.Code == "PLAN_STALE" {
					return time.Time{}, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", invalid.Message)
				}
				return time.Time{}, err
			}
			if guarded && image.Details["native_browser_origin"] != nativeOriginGuard {
				return time.Time{}, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", missingOriginGuard)
			}
			preview.boundExpiry(fixed.RevalidateAfter)
			preview.boundExpiry(image.ExpiresAt)
		}
	}
	// A later validation can take longer than the remaining life of an
	// earlier plan or probe. The caller must retain this shortest deadline.
	return preview.ExpiresAt, preview.checkExpiry()
}

func (s *Service) startTestRun(ctx context.Context, cmd Command, a environmentArgs) (testRun, error) {
	project, previewID, policy := a.text("project_id"), a.text("preview_id"), a.text("execution_policy")
	return mutate(ctx, s, cmd, "test_run_start", a.businessFields(), func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (testRun, error) {
		var preview testPreview
		if err := tx.QueryRow(ctx, `SELECT result,coalesce(derived_from_run_id,''),coalesce(original_required_total,0)
			FROM test_matrix_previews WHERE tenant_id=$1 AND project_id=$2 AND id=$3 FOR UPDATE`,
			actor.TenantID, project, previewID).Scan(&preview, &preview.derivedFrom, &preview.originalRequired); err != nil {
			return testRun{}, visibleError(err)
		}
		if preview.ID != previewID || preview.ProjectID != project || preview.Hash != a.text("expected_preview_sha256") {
			return testRun{}, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The supplied hash does not match this fixed matrix preview.")
		}
		if preview.PlanVersion != a.num("expected_version", -1) {
			return testRun{}, StaleVersion()
		}
		var existing, storedPolicy string
		err := tx.QueryRow(ctx, `SELECT id,execution_policy FROM test_runs WHERE tenant_id=$1 AND project_id=$2 AND preview_id=$3`,
			actor.TenantID, project, previewID).Scan(&existing, &storedPolicy)
		if err == nil {
			if policy != storedPolicy {
				return testRun{}, conflicts("PREVIEW_USED", "This preview already belongs to a run with a different execution policy.")
			}
			return readTestRun(ctx, tx, actor.TenantID, project, existing)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return testRun{}, err
		}
		if err := activeTestProject(ctx, tx, actor, project); err != nil {
			return testRun{}, err
		}
		deadline, err := s.revalidateTestPreview(ctx, tx, actor, preview, "")
		if err != nil {
			return testRun{}, err
		}
		run, err := s.persistTestRun(ctx, tx, actor, cmd, preview, policy)
		if err != nil {
			return testRun{}, err
		}
		// Roll back the job and operation too if storage was blocked.
		preview.ExpiresAt = deadline
		return run, preview.checkExpiry()
	})
}

func (s *Service) persistTestRun(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, preview testPreview, policy string) (testRun, error) {
	now := time.Now().UTC()
	run := testRun{ID: NewID("test-run"), ProjectID: preview.ProjectID, PlanID: preview.PlanID, PlanRevision: preview.PlanRevision,
		PreviewID: preview.ID, State: "blocked", Outcome: "blocked", ProjectRevision: preview.ProjectRevision, Fingerprint: preview.Fingerprint,
		PreviewHash: preview.Hash, Jobs: []testJob{}, CreatedAt: now, FinishedAt: &now, Version: 1}
	runtimes := s.tenantRuntimes(actor.TenantID)
	nativeEnabled := slices.ContainsFunc(runtimes, func(config RuntimeBinding) bool { return config.NativePlaywrightPolicy != "" })
	canExecute := actor.Role == "admin" && len(runtimes) != 0 &&
		(policy == "run_supported_and_report_blocked" || preview.RequiredUnverified+preview.RequiredUnsupported == 0)
	for _, cell := range preview.Cells {
		code := "CAPABILITY_UNVERIFIED"
		if cell.Capability == "unsupported" {
			code = "UNSUPPORTED_CAPABILITY"
		} else if cell.Capability == "supported" {
			code = "EXECUTION_UNAVAILABLE"
		}
		job := testJob{ID: NewID("test-job"), RunID: run.ID, CellID: cell.ID, CellPlan: cell.PlanID, Required: cell.Required,
			Capability: cell.Capability, State: "blocked", Error: &code, Attempts: []testAttempt{}, Workspaces: []testWorkspace{},
			Executions: []string{}, Artifacts: []string{}, Checkpoints: []string{}, FinishedAt: &now}
		_, remote := remoteCellPlan(cell)
		if canExecute && !cell.disabledTopology() && (nativeEnabled || remote) && cell.Capability == "supported" && cell.Route != nil {
			job.State, job.Error, job.FinishedAt = "queued", nil, nil
			run.State, run.Outcome, run.FinishedAt = "queued", "not_run", nil
		}
		run.Jobs = append(run.Jobs, job)
	}
	var operation *string
	if run.State == "queued" {
		op, err := enqueueRuntime(ctx, tx, actor, cmd, NewID("op"), run.ProjectID, run.ID, "test.run", testRunPayload{RunID: run.ID})
		if err != nil {
			return testRun{}, err
		}
		operation = &op.ID
	}
	run.Summary = summarizeTestRun(run.Jobs)
	if _, err := tx.Exec(ctx, `INSERT INTO test_runs(tenant_id,project_id,id,preview_id,plan_id,state,execution_policy,result,operation_id)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, actor.TenantID, run.ProjectID, run.ID, run.PreviewID, run.PlanID, run.State, policy, run, operation); err != nil {
		return testRun{}, err
	}
	for i, job := range run.Jobs {
		if _, err := tx.Exec(ctx, `INSERT INTO test_jobs(tenant_id,project_id,run_id,cell_id,position,result) VALUES($1,$2,$3,$4,$5,$6)`,
			actor.TenantID, run.ProjectID, run.ID, job.CellID, i, job); err != nil {
			return testRun{}, err
		}
	}
	return run, record(ctx, tx, cmd, &run.ProjectID, nil, "test_run_start", run.ID, run.State)
}

func (s *Service) cancelTestRun(ctx context.Context, cmd Command, a environmentArgs) (testRun, error) {
	project, id := a.text("project_id"), a.text("test_run_id")
	return mutate(ctx, s, cmd, "test_run_cancel", a.businessFields(), func(tx pgx.Tx, actor Actor) error {
		return authorizeProject(ctx, tx, actor, project, "")
	}, func(tx pgx.Tx, actor Actor) (testRun, error) {
		if _, err := tx.Exec(ctx, `SELECT o.id FROM test_runs r JOIN operations o ON (o.tenant_id,o.id)=(r.tenant_id,r.operation_id)
			WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.id=$3 FOR UPDATE OF o`, actor.TenantID, project, id); err != nil {
			return testRun{}, err
		}
		if err := authorizeProjectWrite(ctx, tx, actor, project); err != nil {
			return testRun{}, err
		}
		run, err := readTestRun(ctx, tx, actor.TenantID, project, id)
		if err != nil {
			return run, err
		}
		if run.Version != a.num("expected_version", -1) {
			return testRun{}, StaleVersion()
		}
		if run.State == "cancelled" || run.State == "cancelling" {
			return run, nil
		}
		if run.State != "queued" && run.State != "running" {
			return testRun{}, conflicts("INVALID_STATE", "The test run has no queued work that this service can cancel.")
		}
		tag, err := tx.Exec(ctx, `UPDATE operations SET status='cancel_requested',version=version+1 WHERE tenant_id=$1 AND kind='test.run'
			AND project_id=$2 AND resource_id=$3 AND status IN ('pending','running')`, actor.TenantID, project, id)
		if err != nil {
			return testRun{}, err
		}
		if tag.RowsAffected() != 1 {
			return testRun{}, StaleVersion()
		}
		run.State, run.Version = "cancelling", run.Version+1
		if _, err := tx.Exec(ctx, `UPDATE test_runs SET state=$4,result=$5 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
			actor.TenantID, project, id, run.State, run); err != nil {
			return testRun{}, err
		}
		return run, record(ctx, tx, cmd, &project, nil, "test_run_cancel", run.ID, run.State)
	})
}
