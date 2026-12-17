package platform

import (
	"context"
	"encoding/json"
	"slices"
)

type testRunView struct {
	testRun
	CoverageComplete bool `json:"coverage_complete"`
}

func (view testRunView) ContractData() any { return view.testRun }

type testRunPage struct{ environmentPage[testRunView] }

func (view testRunPage) ContractData() any {
	items := make([]testRun, 0, len(view.Items))
	for _, run := range view.Items {
		items = append(items, run.testRun)
	}
	return environmentPage[testRun]{Items: items, Next: view.Next}
}

func readTestRunView(ctx context.Context, query sessionQuery, actor Actor, project, runID string) (testRunView, error) {
	run, err := readTestRun(ctx, query, actor.TenantID, project, runID)
	if err != nil {
		return testRunView{}, err
	}
	return testRunCoverageView(ctx, query, actor.TenantID, run)
}

func listTestRunViews(ctx context.Context, query sessionQuery, actor Actor, args environmentArgs) (testRunPage, error) {
	page, err := listTestRuns(ctx, query, actor, args)
	if err != nil {
		return testRunPage{}, err
	}
	views := environmentPage[testRunView]{Items: make([]testRunView, 0, len(page.Items)), Next: page.Next}
	for _, run := range page.Items {
		view, err := testRunCoverageView(ctx, query, actor.TenantID, run)
		if err != nil {
			return testRunPage{}, err
		}
		views.Items = append(views.Items, view)
	}
	return testRunPage{views}, nil
}

func testRunCoverageView(ctx context.Context, query sessionQuery, tenant string, run testRun) (testRunView, error) {
	complete, err := readTestRunCoverage(ctx, query, tenant, run)
	return testRunView{testRun: run, CoverageComplete: complete}, err
}

func readTestRunCoverage(ctx context.Context, query queryRow, tenant string, run testRun) (bool, error) {
	if run.State == "failed" || run.State == "cancelled" || run.Summary.Total == 0 || slices.ContainsFunc(run.Jobs, func(job testJob) bool {
		return job.Required && coveredAttempt(job) == nil
	}) {
		return false, nil
	}
	var original *int
	var preview testPreview
	var raw json.RawMessage
	if err := query.QueryRow(ctx, `SELECT v.result,v.original_required_total,p.spec
		FROM test_matrix_previews v JOIN test_plan_revisions p ON (p.tenant_id,p.project_id,p.plan_id,p.id)
		=(v.tenant_id,v.project_id,v.plan_id,v.plan_revision_id)
		WHERE v.tenant_id=$1 AND v.project_id=$2 AND v.id=$3`, tenant, run.ProjectID, run.PreviewID).
		Scan(&preview, &original, &raw); err != nil {
		return false, err
	}
	if original != nil && *original != run.Summary.Total {
		return false, nil
	}
	var spec testPlanSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return false, err
	}
	return verifiedTestRunCoverage(run, preview, spec.Matrix)
}

func coveredAttempt(job testJob) *testCoverage {
	if job.State != "passed" && job.State != "failed" {
		return nil
	}
	attempt := job.lastAttempt()
	if attempt != nil && attempt.State == job.State && attempt.FinishedAt != nil && attempt.Coverage != nil && attempt.Coverage.Complete &&
		attempt.Counts.Total > 0 && attempt.Counts.Skipped == 0 && attempt.Counts.Passed+attempt.Counts.Failed == attempt.Counts.Total {
		return attempt.Coverage
	}
	return nil
}

func shardGroupKey(matrix testMatrixSpec, cell testCell) (string, error) {
	shardValues := map[testSelection]bool{}
	for _, axis := range matrix.Axes {
		for _, value := range axis.Values {
			if value.Kind == "shard" {
				shardValues[testSelection{Axis: axis.ID, Value: value.ID}] = true
			}
		}
	}
	selections := slices.DeleteFunc(slices.Clone(cell.Selections), func(item testSelection) bool { return shardValues[item] })
	return contentDigest([]any{cell.TargetID, cell.TargetVersion, cell.TargetDigest, cell.Suite, cell.RunnerKey, cell.RunnerPlan, selections})
}

func verifiedTestRunCoverage(run testRun, preview testPreview, matrix testMatrixSpec) (bool, error) {
	if run.ProjectID != preview.ProjectID || run.PreviewID != preview.ID || run.PreviewHash != preview.Hash ||
		run.PlanRevision != preview.PlanRevision || run.PlanID != preview.PlanID || run.ProjectRevision != preview.ProjectRevision ||
		run.Fingerprint != preview.Fingerprint || len(run.Jobs) != len(preview.Cells) {
		return false, nil
	}
	jobs := make(map[string]testJob, len(run.Jobs))
	ids := map[string]bool{}
	for _, job := range run.Jobs {
		if _, dup := jobs[job.CellID]; dup || ids[job.ID] || job.RunID != run.ID {
			return false, nil
		}
		jobs[job.CellID] = job
		ids[job.ID] = true
	}
	type coverageGroup struct {
		shards    map[int]bool
		inventory string
		framework string
		count     int
		required  bool
	}
	groups := map[string]coverageGroup{}
	matched := 0
	for _, cell := range preview.Cells {
		job := jobs[cell.ID]
		delete(jobs, cell.ID)
		if job.ID == "" || job.CellPlan != cell.PlanID || job.Required != cell.Required {
			return false, nil
		}
		if cell.Required {
			matched++
		}
		shard, err := selectedNativeShard(matrix, cell)
		if err != nil {
			return false, nil
		}
		coverage := coveredAttempt(job)
		if cell.Required && (coverage == nil || coverage.Shard != shard) {
			return false, nil
		}
		if shard.Count == 1 || coverage == nil {
			continue
		}
		if coverage.FrameworkVersion != nativeSuiteVersion {
			return false, nil
		}
		key, err := shardGroupKey(matrix, cell)
		if err != nil {
			return false, err
		}
		group := groups[key]
		if group.shards == nil {
			group = coverageGroup{shards: map[int]bool{}, inventory: coverage.Inventory, framework: coverage.FrameworkVersion, count: shard.Count}
		}
		if group.count != shard.Count || group.inventory != coverage.Inventory || group.framework != coverage.FrameworkVersion ||
			coverage.Shard != shard || group.shards[shard.Index] {
			return false, nil
		}
		group.shards[shard.Index] = true
		group.required = group.required || cell.Required
		groups[key] = group
	}
	for _, group := range groups {
		if group.required && len(group.shards) != group.count {
			return false, nil
		}
	}
	return matched > 0 && matched == run.Summary.Total, nil
}
