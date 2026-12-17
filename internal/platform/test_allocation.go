package platform

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type testSandboxOwner struct {
	operationID string
	jobID       string
	attemptID   string
	component   string
}

// All allocation callers hold the parent operation and project write locks.
// Plan and target updates take the same project lock before changing a version.
func readTestAllocationPreview(ctx context.Context, tx pgx.Tx, actor Actor, project, operation string) (string, testPreview, error) {
	var runID string
	var preview testPreview
	if err := activeTestProject(ctx, tx, actor, project); err != nil {
		return runID, preview, err
	}
	err := tx.QueryRow(ctx, `SELECT r.id,p.result,coalesce(p.derived_from_run_id,''),coalesce(p.original_required_total,0)
		FROM test_runs r
		JOIN operations o ON (o.tenant_id,o.project_id,o.id,o.resource_id)=(r.tenant_id,r.project_id,r.operation_id,r.id)
		JOIN test_matrix_previews p ON (p.tenant_id,p.project_id,p.id,p.plan_id)=(r.tenant_id,r.project_id,r.preview_id,r.plan_id)
		WHERE r.tenant_id=$1 AND r.project_id=$2 AND o.id=$3 AND o.user_id=$4 AND o.kind='test.run'
		AND o.status='running' AND r.state='running'
		AND r.result->>'test_plan_revision_id'=p.plan_revision_id AND r.result->>'project_revision_manifest_id'=p.project_revision_id
		AND r.result->>'desired_preview_sha256'=p.result->>'preview_sha256'`,
		actor.TenantID, project, operation, actor.UserID).Scan(&runID, &preview, &preview.derivedFrom, &preview.originalRequired)
	if errors.Is(err, pgx.ErrNoRows) {
		return runID, preview, conflicts("TEST_ATTEMPT_CHANGED", "The parent operation no longer owns a running TestRun.")
	}
	if err != nil {
		return runID, preview, err
	}
	_, err = readTestPlanForPreview(ctx, tx, actor, preview)
	return runID, preview, err
}

func (preview testPreview) checkExpiry() error {
	if !preview.ExpiresAt.After(time.Now()) {
		return conflicts("PLAN_EXPIRED", "The matrix preview has expired. Create a new preview.")
	}
	return nil
}

func (preview *testPreview) boundExpiry(limit *time.Time) {
	if limit != nil && limit.Before(preview.ExpiresAt) {
		preview.ExpiresAt = *limit
	}
}

func readTestPlanForPreview(ctx context.Context, tx pgx.Tx, actor Actor, preview testPreview) (testPlan, error) {
	if preview.Resolver != testMatrixResolver {
		return testPlan{}, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "Generate a new matrix preview for the pinned plan and project revision with a new idempotency key.")
	}
	if err := preview.checkExpiry(); err != nil {
		return testPlan{}, err
	}
	plan, err := readTestPlan(ctx, tx, actor.TenantID, preview.ProjectID, preview.PlanID, "")
	if err != nil {
		return testPlan{}, err
	}
	if plan.State != "active" || plan.Revision != preview.PlanRevision || plan.Version != preview.PlanVersion {
		return testPlan{}, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The test plan or matrix resolver changed after this preview.")
	}
	if err := preview.checkDigest(preview.Hash); err != nil {
		return testPlan{}, err
	}
	var spec testPlanSpec
	if err := json.Unmarshal(plan.Spec, &spec); err != nil {
		return testPlan{}, err
	}
	quota, err := readMatrixQuota(ctx, tx, actor.TenantID)
	if err != nil {
		return testPlan{}, err
	}
	if err := preview.checkBudget(spec, quota); err != nil {
		return testPlan{}, err
	}
	// The tenant quota lock can outlive an otherwise valid preview.
	return plan, preview.checkExpiry()
}

func fixedTestCellTarget(ctx context.Context, tx pgx.Tx, tenant, project string, cell testCell) (testTarget, error) {
	target, err := fixedTestTarget(ctx, tx, tenant, project, cell.TargetID, cell.TargetVersion)
	if err == nil && target.Digest != cell.TargetDigest {
		err = conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The target no longer matches the fixed preview digest.")
	}
	return target, err
}

func testAllocationCell(preview testPreview, job testJob) (testCell, error) {
	for _, cell := range preview.Cells {
		if cell.ID == job.CellID && cell.PlanID == job.CellPlan && cell.Capability == "supported" {
			if cell.disabledTopology() {
				return testCell{}, unsupportedTestRoute()
			}
			return cell, nil
		}
	}
	return testCell{}, conflicts("TEST_ATTEMPT_CHANGED", "The cell no longer owns the fixed TestRun input.")
}

func testSandboxCheckpoint(ctx context.Context, tx pgx.Tx, actor Actor, project string, owner testSandboxOwner, selection testWorkspace) (string, error) {
	runID, preview, err := readTestAllocationPreview(ctx, tx, actor, project, owner.operationID)
	if err != nil {
		return "", err
	}
	var job testJob
	err = tx.QueryRow(ctx, `SELECT result FROM test_jobs WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND result->>'job_id'=$4`,
		actor.TenantID, project, runID, owner.jobID).Scan(&job)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", conflicts("TEST_ATTEMPT_CHANGED", "The cell does not belong to the parent TestRun.")
	}
	if err != nil {
		return "", err
	}
	attempt := job.lastAttempt()
	if attempt == nil || len(job.Attempts) > preview.Budget.Attempts || attempt.Number != len(job.Attempts) || attempt.ID != owner.attemptID || attempt.FinishedAt != nil || attempt.Cleanup.State != "not_started" {
		return "", conflicts("TEST_ATTEMPT_CHANGED", "The attempt is no longer allocating components.")
	}
	cell, err := testAllocationCell(preview, job)
	if err != nil {
		return "", err
	}
	if _, err := fixedTestCellTarget(ctx, tx, actor.TenantID, project, cell); err != nil {
		return "", err
	}
	component := owner.component
	if component == "" && len(attempt.Workspaces) == 1 {
		component = attempt.Workspaces[0].Key
	}
	i := slices.IndexFunc(attempt.Workspaces, func(work testWorkspace) bool {
		return work.Key == component && work.Workspace == selection.Workspace && work.Plan == selection.Plan
	})
	if i < 0 || i >= len(attempt.Checkpoints) || !ValidID(attempt.Checkpoints[i]) {
		return "", conflicts("TEST_ATTEMPT_CHANGED", "The component does not own the selected environment plan and workspace.")
	}
	workspace, err := readWorkspace(ctx, tx, actor, selection.Workspace, false)
	if err != nil {
		return "", err
	}
	if workspace.ProjectID != project || valueOrEmpty(workspace.PrivateOwner) != actor.UserID {
		return "", conflicts("TEST_ATTEMPT_CHANGED", "The selected workspace is not private to the TestRun owner.")
	}
	return attempt.Checkpoints[i], preview.checkExpiry()
}

func validateTestSandboxDispatch(ctx context.Context, tx pgx.Tx, actor Actor, job *claim, sandbox sandboxRecord) error {
	owner := testSandboxOwner{operationID: *job.ParentTest}
	if err := tx.QueryRow(ctx, `SELECT test_job_id,COALESCE(test_attempt_id,''),COALESCE(test_component_key,'')
		FROM operations WHERE tenant_id=$1 AND id=$2`, actor.TenantID, job.ID).Scan(&owner.jobID, &owner.attemptID, &owner.component); err != nil {
		return err
	}
	selection := testWorkspace{Workspace: valueOrEmpty(sandbox.WorkspaceID), Plan: valueOrEmpty(sandbox.PlanID)}
	checkpoint, err := testSandboxCheckpoint(ctx, tx, actor, sandbox.ProjectID, owner, selection)
	if err != nil {
		return err
	}
	if checkpoint != valueOrEmpty(sandbox.WorkspaceCheckpoint) {
		return conflicts("PLAN_STALE", "The sandbox lease no longer pins the TestRun attempt's checkpoint.")
	}
	return nil
}
