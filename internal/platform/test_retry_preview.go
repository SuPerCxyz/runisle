package platform

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type testRunPreview struct {
	Preview          testPreview `json:"preview"`
	DerivedFromRun   *string     `json:"derived_from_run_id"`
	OriginalRequired int         `json:"original_required_total"`
	SelectedRequired int         `json:"selected_required_total"`
}

func testPreviewRequired(preview testPreview) int {
	return preview.RequiredSupported + preview.RequiredUnverified + preview.RequiredUnsupported
}

func readTestRunPreview(ctx context.Context, query queryRow, actor Actor, runID string) (testRunPreview, string, error) {
	var result testRunPreview
	var project string
	var required *int
	err := query.QueryRow(ctx, `SELECT v.result,r.project_id,v.derived_from_run_id,v.original_required_total
		FROM test_runs r JOIN projects p ON (r.tenant_id,r.project_id)=(p.tenant_id,p.id)
		JOIN test_matrix_previews v ON (v.tenant_id,v.project_id,v.id)=(r.tenant_id,r.project_id,r.preview_id)
		WHERE r.tenant_id=$1 AND r.id=$4 AND p.state<>'deleted' AND `+readProjectPermission,
		actor.TenantID, actor.UserID, actor.Role, runID).Scan(&result.Preview, &project, &result.DerivedFromRun, &required)
	if err != nil {
		return result, project, visibleError(err)
	}
	result.SelectedRequired = testPreviewRequired(result.Preview)
	result.OriginalRequired = result.SelectedRequired
	if required != nil {
		result.OriginalRequired = *required
		result.Preview.derivedFrom = valueOrEmpty(result.DerivedFromRun)
		result.Preview.originalRequired = *required
	}
	return result, project, nil
}

func (s *Service) ReadTestRunPreview(ctx context.Context, actor Actor, runID string) (any, error) {
	if !ValidID(runID) {
		return nil, NotFound()
	}
	result, _, err := readTestRunPreview(ctx, s.pool, actor, runID)
	return result, err
}

func (s *Service) RetryTestRunPreview(ctx context.Context, cmd Command, runID string, expectedVersion int) (any, error) {
	if !ValidID(runID) || expectedVersion < 1 {
		return nil, Invalid("A fixed TestRun and its current version are required.")
	}
	var original testRunPreview
	var project string
	return mutate(ctx, s, cmd, "test_run_retry_preview", []any{runID, expectedVersion}, func(tx pgx.Tx, actor Actor) error {
		var err error
		original, project, err = readTestRunPreview(ctx, tx, actor, runID)
		if err != nil {
			return err
		}
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (testRunPreview, error) {
		source, err := readTestRun(ctx, tx, actor.TenantID, project, runID)
		if err != nil {
			return testRunPreview{}, err
		}
		if source.Version != expectedVersion {
			return testRunPreview{}, StaleVersion()
		}
		if source.State != "completed" && source.State != "failed" && source.State != "cancelled" {
			return testRunPreview{}, conflicts("INVALID_STATE", "The source run must finish before failed cells can be selected.")
		}
		if err := activeTestProject(ctx, tx, actor, project); err != nil {
			return testRunPreview{}, err
		}
		legacy := original.Preview.Resolver == "runisle-matrix/1"
		if legacy && (source.PreviewID != original.Preview.ID || source.PreviewHash != original.Preview.Hash) {
			return testRunPreview{}, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The legacy run lost its preview identity.")
		}
		if !legacy {
			if err := original.Preview.checkDigest(source.PreviewHash); err != nil {
				return testRunPreview{}, err
			}
		}
		preview, err := failedTestPreview(original.Preview, source)
		if err != nil {
			return testRunPreview{}, err
		}
		preview.derivedFrom, preview.originalRequired = runID, original.OriginalRequired
		if legacy {
			preview, err = s.replanLegacyRetry(ctx, tx, actor, source, preview)
		} else {
			preview.Hash, err = preview.digest()
		}
		if err != nil {
			return testRunPreview{}, err
		}
		deadline, err := s.revalidateTestPreview(ctx, tx, actor, preview, "")
		if err != nil {
			return testRunPreview{}, err
		}
		if deadline.Before(preview.ExpiresAt) {
			preview.ExpiresAt = deadline
			preview.Hash, err = preview.digest()
			if err != nil {
				return testRunPreview{}, err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO test_matrix_previews(tenant_id,project_id,id,plan_id,plan_revision_id,project_revision_id,result,derived_from_run_id,original_required_total)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, actor.TenantID, project, preview.ID, preview.PlanID, preview.PlanRevision, preview.ProjectRevision, preview,
			runID, original.OriginalRequired); err != nil {
			return testRunPreview{}, err
		}
		if err := preview.checkExpiry(); err != nil {
			return testRunPreview{}, err
		}
		result := testRunPreview{Preview: preview, DerivedFromRun: &runID, OriginalRequired: original.OriginalRequired, SelectedRequired: testPreviewRequired(preview)}
		return result, record(ctx, tx, cmd, &project, nil, "test_run_retry_preview", preview.ID, "saved")
	})
}

func failedTestPreview(original testPreview, source testRun) (testPreview, error) {
	toRetry := make(map[string]string)
	for _, job := range source.Jobs {
		switch job.State {
		case "failed", "error", "timed_out":
			if job.Capability == "supported" {
				toRetry[job.CellID] = job.CellPlan
			}
		}
	}
	if len(toRetry) == 0 {
		return testPreview{}, conflicts("NO_FAILED_CELLS", "The run has no failed executable cells to retry.")
	}
	preview := original
	preview.ID, preview.Hash = NewID("preview"), ""
	preview.CreatedAt = time.Now().UTC()
	preview.ExpiresAt = preview.CreatedAt.Add(testPreviewTTL)
	preview.Cells, preview.Excluded = make([]testCell, 0, len(toRetry)), []testMatrixRule{}
	preview.RequiredSupported, preview.RequiredUnverified, preview.RequiredUnsupported = 0, 0, 0
	for _, cell := range original.Cells {
		fixed := toRetry[cell.ID]
		if fixed == "" {
			continue
		}
		if cell.disabledTopology() {
			return testPreview{}, unsupportedTestRoute()
		}
		if fixed != cell.PlanID || cell.Capability != "supported" || cell.Route == nil {
			return testPreview{}, conflicts("PLAN_STALE", "A failed cell no longer matches the locked preview.")
		}
		for _, component := range cell.Components {
			if component.PlanID == nil {
				return testPreview{}, conflicts("PLAN_STALE", "A failed cell has no locked component plan.")
			}
		}
		preview.Cells = append(preview.Cells, cell)
		if cell.Required {
			preview.RequiredSupported++
		}
	}
	if len(preview.Cells) != len(toRetry) {
		return testPreview{}, conflicts("PLAN_STALE", "The original preview does not cover every failed job.")
	}
	preview.RawCount, preview.CellCount, preview.Budget.Cells = len(preview.Cells), len(preview.Cells), len(preview.Cells)
	preview.Budget.Parallelism = min(preview.Budget.Parallelism, preview.CellCount)
	return preview, nil
}

func applyTestRunCoverage(ctx context.Context, query queryRow, tenant string, run *testRun) error {
	if !run.Summary.AllPassed {
		return nil
	}
	complete, err := readTestRunCoverage(ctx, query, tenant, *run)
	run.Summary.AllPassed = complete
	return err
}

// The previous resolver hashed RawMessages before PostgreSQL JSONB reordered
// their keys. Rebuild each selected component from the original environment ID
// and re-create its v1 cell digest before issuing any new v2 preview.
func (s *Service) replanLegacyRetry(ctx context.Context, tx pgx.Tx, actor Actor, source testRun, retry testPreview) (testPreview, error) {
	plan, err := readTestPlan(ctx, tx, actor.TenantID, source.ProjectID, source.PlanID, "")
	if err != nil {
		return testPreview{}, err
	}
	if plan.State != "active" || plan.ID != retry.PlanID || plan.ProjectID != retry.ProjectID ||
		source.PlanRevision != retry.PlanRevision || plan.Revision != retry.PlanRevision || plan.Version != retry.PlanVersion ||
		source.ProjectRevision != retry.ProjectRevision || source.Fingerprint != retry.Fingerprint {
		return testPreview{}, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "Review the current plan and create a new preview. The old fixed inputs changed.")
	}
	revision, err := readRevision(ctx, tx, actor.TenantID, source.ProjectID, source.ProjectRevision)
	if err != nil {
		return testPreview{}, err
	}
	return s.planTestPreview(ctx, tx, actor, plan, revision, &retry)
}

func checkLegacyCell(previous, rebuilt testCell, planRevision, projectRevision string) error {
	stale := conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The former cell cannot be reproduced from its pinned evidence. Generate a new matrix preview.")
	if rebuilt.Capability != "supported" || rebuilt.Route == nil {
		return stale
	}
	if previous.disabledTopology() || rebuilt.disabledTopology() {
		return unsupportedTestRoute()
	}
	digest, err := contentDigest([]any{planRevision, projectRevision, rebuilt})
	if err != nil {
		return err
	}
	if previous.PlanID != "cell-plan-"+digest {
		return stale
	}
	return nil
}
