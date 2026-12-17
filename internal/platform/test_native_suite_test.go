package platform

import (
	"testing"
	"time"
)

func TestNativeSuiteCoverageChecksCasesAndFrameworkRetries(t *testing.T) {
	settings := nativeSuiteSettings{Shard: &testShard{Index: 2, Count: 2}, Inventory: "checked-inventory", Retries: 1,
		Cases: []nativeSuiteCase{{ID: "one"}, {ID: "two"}}}
	input := nativeRunInput{nativeSuiteSettings: settings}
	for _, fixture := range []struct {
		name    string
		passed  bool
		results []nativeSuiteCaseResult
		want    testCounts
	}{
		{"passes after retry", true, []nativeSuiteCaseResult{{"one", []bool{false, true}}, {"two", []bool{true}}}, testCounts{Total: 2, Passed: 2}},
		{"ran every case but failed", false, []nativeSuiteCaseResult{{"one", []bool{false, false}}, {"two", []bool{true}}}, testCounts{Total: 2, Passed: 1, Failed: 1}},
		{"missing case", false, []nativeSuiteCaseResult{{"one", []bool{false, false}}}, testCounts{}},
		{"duplicated case", false, []nativeSuiteCaseResult{{"one", []bool{true}}, {"one", []bool{true}}}, testCounts{}},
		{"retry after passing", true, []nativeSuiteCaseResult{{"one", []bool{true, true}}, {"two", []bool{true}}}, testCounts{}},
		{"retried too early", false, []nativeSuiteCaseResult{{"one", []bool{false}}, {"two", []bool{true}}}, testCounts{}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			attempt := newTestAttempt()
			observed := nativeRunResult{Passed: &fixture.passed, Inventory: settings.Inventory, Runner: nativeSuiteRunner,
				Shard: settings.Shard, Cases: fixture.results, Framework: nativePlaywrightVersion}
			err := measureNativeSuiteCoverage(input, observed, &attempt)
			if fixture.want.Total == 0 {
				if err == nil || attempt.Coverage != nil {
					t.Fatalf("unverified evidence accepted: %+v", attempt)
				}
				return
			}
			if err != nil || attempt.Coverage == nil || !attempt.Coverage.Complete || attempt.Counts != fixture.want || attempt.Retries != 1 {
				t.Fatalf("coverage=%+v counts=%+v retries=%d err=%v", attempt.Coverage, attempt.Counts, attempt.Retries, err)
			}
		})
	}
}

func TestVerifiedTestRunCoverageRequiresCompleteShardGroups(t *testing.T) {
	first, second := testShard{Index: 1, Count: 2}, testShard{Index: 2, Count: 2}
	matrix := testMatrixSpec{Axes: []testAxis{{ID: "shards", Values: []testAxisValue{
		{ID: "one", Kind: "shard", Component: "runner", Shard: &first}, {ID: "two", Kind: "shard", Component: "runner", Shard: &second},
	}}}}
	finish := time.Now()
	cell := func(id string) testCell {
		return testCell{ID: id, PlanID: "plan-" + id, RunnerKey: "runner", Required: true, Selections: []testSelection{{Axis: "shards", Value: id}}}
	}
	job := func(cell testCell, shard testShard) testJob {
		return testJob{ID: "job-" + cell.ID, CellID: cell.ID, CellPlan: cell.PlanID, Required: true, State: "failed",
			Attempts: []testAttempt{{State: "failed", FinishedAt: &finish, Counts: testCounts{Total: 1, Failed: 1},
				Coverage: &testCoverage{Inventory: "fixed", FrameworkVersion: nativeSuiteVersion, Complete: true, Shard: shard}}}}
	}
	preview := testPreview{Cells: []testCell{cell("one"), cell("two")}}
	run := testRun{Jobs: []testJob{job(preview.Cells[0], first), job(preview.Cells[1], second)}, Summary: testRunSummary{Total: 2, Failed: 2}}
	assertCoverage := func(want bool) {
		t.Helper()
		if got, err := verifiedTestRunCoverage(run, preview, matrix); err != nil || got != want {
			t.Fatalf("coverage=%v, want %v, err=%v", got, want, err)
		}
	}
	assertCoverage(true)
	run.Jobs[1].Attempts = append(run.Jobs[1].Attempts, testAttempt{State: "failed", FinishedAt: &finish})
	assertCoverage(false)
	run.Jobs[1].Attempts = run.Jobs[1].Attempts[:1]
	run.Jobs[1].ID = run.Jobs[0].ID
	assertCoverage(false)
	run.Jobs[1].ID = "job-two"
	run.ProjectRevision = "another-revision"
	assertCoverage(false)
	run.ProjectRevision = ""
	assertCoverage(true)
	run.Jobs[1].Attempts[0].Coverage.Inventory = "other-input"
	assertCoverage(false)
	run.Jobs[1].Attempts[0].Coverage.Inventory = "fixed"
	run.Jobs[1].State = "cancelled"
	assertCoverage(false)
	preview.Cells = preview.Cells[:1]
	run.Jobs, run.Summary.Total = run.Jobs[:1], 1
	assertCoverage(false)
}
