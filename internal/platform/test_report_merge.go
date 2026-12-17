package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// A merged report belongs to shard 1 for the existing artifact API. Every
// member, including the first, is identified by its immutable result proof.
type reportSource struct {
	Run      string    `json:"test_run_id"`
	Revision string    `json:"project_revision_manifest_id"`
	Plan     string    `json:"test_plan_revision_id"`
	Preview  string    `json:"preview_sha256"`
	Job      string    `json:"job_id"`
	Cell     string    `json:"cell_id"`
	CellPlan string    `json:"cell_plan_id"`
	Attempt  string    `json:"attempt_id"`
	Proof    string    `json:"proof_id"`
	Shard    testShard `json:"shard"`
	Exit     int       `json:"exit_code"`
}

func (s reportSource) String() string {
	return fmt.Sprintf("run=%s revision=%s plan=%s preview=%s job=%s cell=%s cell_plan=%s attempt=%s proof=%s exit=%d",
		s.Run, s.Revision, s.Plan, s.Preview, s.Job, s.Cell, s.CellPlan, s.Attempt, s.Proof, s.Exit)
}

func sourceForReport(run *testRun, job *testJob, attempt *testAttempt, id string) reportSource {
	exit := -1
	if attempt.ExitCode != nil {
		exit = *attempt.ExitCode
	}
	return reportSource{Run: run.ID, Revision: run.ProjectRevision, Plan: run.PlanRevision, Preview: run.PreviewHash, Job: job.ID, Cell: job.CellID,
		CellPlan: job.CellPlan, Attempt: attempt.ID, Proof: id, Shard: attempt.Coverage.Shard, Exit: exit}
}

type shardProof struct {
	Source    reportSource      `json:"source"`
	Cases     []nativeSuiteCase `json:"selected_cases"`
	Guest     nativeRunResult   `json:"guest_result"`
	Execution string            `json:"execution_id"`
}

func unverifiedShard() *Error {
	return conflicts("BROWSER_ARTIFACT_UNVERIFIED", "A shard lacks current, matching and complete browser evidence. No merged report was published.")
}

func loadShardProof(ctx context.Context, tx pgx.Tx, tenant string, run *testRun, job *testJob, spec testPlanSpec) (shardProof, time.Time, error) {
	var out shardProof
	var expiry time.Time
	attempt := job.lastAttempt()
	if coveredAttempt(*job) == nil || attempt.StartedAt == nil || attempt.Cleanup.State != "completed" || len(attempt.Browsers) != 1 ||
		len(attempt.Executions) != 1 || attempt.ExitCode == nil || *attempt.ExitCode < 0 || *attempt.ExitCode > 1 {
		return out, expiry, unverifiedShard()
	}
	browser := attempt.Browsers[0]
	if browser.Location != "local" || browser.Framework != "playwright" || len(browser.Evidence) != 1 || !slices.Contains(attempt.Artifacts, browser.Evidence[0]) {
		return out, expiry, unverifiedShard()
	}
	source := sourceForReport(run, job, attempt, browser.Evidence[0])
	var artifact testArtifact
	var body []byte
	err := tx.QueryRow(ctx, `SELECT result,body,expires_at FROM test_artifacts
		WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND cell_id=$4 AND id=$5
		AND expires_at>clock_timestamp() AND body IS NOT NULL FOR SHARE`, tenant, run.ProjectID, run.ID, job.CellID, source.Proof).Scan(&artifact, &body, &expiry)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, expiry, unverifiedShard()
	}
	if err != nil {
		return out, expiry, err
	}
	if artifact.ID != source.Proof || artifact.Run != run.ID || artifact.Project != run.ProjectID || artifact.Job != source.Job || artifact.Cell != source.Cell ||
		artifact.Attempt != source.Attempt || artifact.Kind != "environment_proof" || artifact.MediaType != "application/json" ||
		artifact.SHA256 != artifactSHA(body) || artifact.Size != len(body) || !artifact.Expires.After(time.Now()) ||
		json.Unmarshal(body, &out) != nil || out.Source != source || out.Execution != attempt.Executions[0] ||
		out.Guest.Tag != source.Attempt || out.Guest.Engine != browser.Engine || out.Guest.Version != browser.Version || out.Guest.Framework != nativePlaywrightVersion {
		return out, expiry, unverifiedShard()
	}
	if artifact.Expires.Before(expiry) {
		expiry = artifact.Expires
	}
	settings := nativeSuiteSettings{Shard: &source.Shard, Inventory: attempt.Coverage.Inventory, Cases: out.Cases}
	if spec.Retry != nil {
		settings.Retries = spec.Retry.Framework
	}
	var measured testAttempt
	if measureNativeSuiteCoverage(nativeRunInput{nativeSuiteSettings: settings}, out.Guest, &measured) != nil ||
		measured.Counts != attempt.Counts || measured.Retries != attempt.Retries || *measured.Coverage != *attempt.Coverage ||
		*out.Guest.Passed != (source.Exit == 0) || (source.Exit == 0) != (job.State == "passed") {
		return out, expiry, unverifiedShard()
	}
	return out, expiry, nil
}

type shardGroup struct {
	parts              []*testJob
	expires            time.Time
	report             testReport
	inventory          []nativeSuiteCase
	engine, app, suite string
	retried            bool
}

func (g *shardGroup) add(job *testJob, part shardProof, expires time.Time) error {
	attempt := job.lastAttempt()
	observed := attempt.Browsers[0]
	browser := observed.Brand + " " + observed.Version
	c := attempt.Coverage
	s := part.Source
	if s.Attempt != attempt.ID || s.Job != job.ID || s.Cell != job.CellID || s.CellPlan != job.CellPlan || s.Shard != c.Shard ||
		!digestPattern.MatchString(part.Guest.SuiteSHA) || !digestPattern.MatchString(part.Guest.AppSHA) {
		return unverifiedShard()
	}
	if len(g.parts) > 0 {
		anchor := g.report.Sources[0]
		if s.Run != anchor.Run || s.Plan != anchor.Plan || s.Revision != anchor.Revision || s.Preview != anchor.Preview {
			return unverifiedShard()
		}
		for _, other := range g.report.Sources {
			if s.Job == other.Job || s.Cell == other.Cell || s.Attempt == other.Attempt || s.Proof == other.Proof {
				return unverifiedShard()
			}
		}
	}
	if len(g.parts) == 0 {
		g.report = testReport{Attempt: attempt.ID, Browser: browser, Framework: c.FrameworkVersion, Inventory: c.Inventory, Started: attempt.StartedAt.UTC().Format(time.RFC3339),
			Shard: fmt.Sprintf("%d/%d", c.Shard.Count, c.Shard.Count)}
		g.engine, g.app, g.suite = observed.Engine, part.Guest.AppSHA, part.Guest.SuiteSHA
		g.expires = expires
	}
	r := &g.report
	if c.Inventory != r.Inventory || c.FrameworkVersion != r.Framework || g.engine != observed.Engine || browser != r.Browser ||
		g.app != part.Guest.AppSHA || g.suite != part.Guest.SuiteSHA || c.Shard.Index != len(g.parts)+1 ||
		c.Shard.Count < 2 || c.Shard.Count != part.Source.Shard.Count || len(g.inventory)+len(part.Cases) > maxNativeSuiteCases {
		return unverifiedShard()
	}
	if expires.Before(g.expires) {
		g.expires = expires
	}
	if err := r.addCases(part.Guest.Cases, c.Shard.Index); err != nil {
		return err
	}
	g.inventory = append(g.inventory, part.Cases...)
	g.parts = append(g.parts, job)
	g.retried = g.retried || attempt.Retries != 0
	r.Sources = append(r.Sources, part.Source)
	r.Counts.Total += attempt.Counts.Total
	r.Counts.Failed += attempt.Counts.Failed
	r.Counts.Passed += attempt.Counts.Passed
	return nil
}

func (g *shardGroup) render(spec testPlanSpec) ([]testArtifactData, error) {
	r := &g.report
	if len(g.parts) < 2 || len(r.Cases) != len(g.inventory) || len(r.Sources) != len(g.parts) {
		return nil, unverifiedShard()
	}
	for _, source := range r.Sources {
		if source.Shard.Count != len(g.parts) {
			return nil, unverifiedShard()
		}
	}
	slices.SortFunc(g.inventory, func(a, b nativeSuiteCase) int { return strings.Compare(a.ID, b.ID) })
	slices.SortFunc(r.Cases, func(a, b testReportCase) int { return strings.Compare(a.Name, b.Name) })
	for i, item := range g.inventory {
		if (i > 0 && g.inventory[i-1].ID == item.ID) || item.ID != r.Cases[i].Name || r.Cases[i].Shard != i%len(g.parts)+1 {
			return nil, unverifiedShard()
		}
	}
	digest, err := contentDigest(g.inventory)
	if err != nil || digest != r.Inventory || !g.expires.After(time.Now()) {
		return nil, unverifiedShard()
	}
	if spec.Artifacts.Collect == "failure" && r.Counts.Failed == 0 && !g.retried {
		return nil, nil
	}
	return renderTestReports(nil, spec, *r)
}

// Group only complete, non-overlapping shards of this one TestRun. Prepare all
// bytes before the first insert, then commit them with the terminal projection.
func mergeTestReports(ctx context.Context, tx pgx.Tx, actor Actor, run *testRun, preview testPreview, spec testPlanSpec) error {
	if !reportsRequested(spec) || !slices.ContainsFunc(run.Jobs, func(job testJob) bool {
		c := coveredAttempt(job)
		return c != nil && c.Shard.Count > 1
	}) {
		return nil
	}
	// A run can outlive its API key or the caller's project privileges.
	// Derive new reports only while the current authority is held alongside
	// this terminal projection. Cleanup and prior evidence remain intact.
	current, err := currentActor(ctx, tx, actor)
	if err != nil {
		return err
	}
	if err = requireAdmin(tx, current); err != nil {
		return err
	}
	if err = authorizeProject(ctx, tx, current, run.ProjectID, " FOR SHARE OF p"); err != nil {
		return err
	}
	tenant := current.TenantID
	covered, err := readTestRunCoverage(ctx, tx, tenant, *run)
	if err != nil || !covered {
		return err
	}
	digest, err := preview.digest()
	if err != nil || digest != run.PreviewHash {
		return unverifiedShard()
	}
	groups := map[string][]*testJob{}
	for i := range run.Jobs {
		job := &run.Jobs[i]
		if c := coveredAttempt(*job); c == nil || c.Shard.Count <= 1 {
			continue
		}
		n := slices.IndexFunc(preview.Cells, func(cell testCell) bool { return cell.ID == job.CellID && cell.PlanID == job.CellPlan })
		if n < 0 {
			return unverifiedShard()
		}
		key, err := shardGroupKey(spec.Matrix, preview.Cells[n])
		if err != nil {
			return err
		}
		groups[key] = append(groups[key], job)
	}
	type merged struct {
		job    *testJob
		data   []testArtifactData
		expiry time.Time
	}
	var pending []merged
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		jobs := groups[key]
		// An optional group can be incomplete.
		if len(jobs) != coveredAttempt(*jobs[0]).Shard.Count {
			continue
		}
		slices.SortFunc(jobs, func(a, b *testJob) int { return coveredAttempt(*a).Shard.Index - coveredAttempt(*b).Shard.Index })
		var group shardGroup
		for _, job := range jobs {
			part, expires, err := loadShardProof(ctx, tx, tenant, run, job, spec)
			if err != nil {
				return err
			}
			if err = group.add(job, part, expires); err != nil {
				return err
			}
		}
		data, err := group.render(spec)
		if err != nil {
			return err
		}
		if len(data) > 0 {
			pending = append(pending, merged{jobs[0], data, group.expires})
		}
	}
	now := time.Now().UTC()
	for _, part := range pending {
		if !part.expiry.After(now) {
			return unverifiedShard()
		}
	}
	for _, part := range pending {
		job := part.job
		attempt := job.lastAttempt()
		if err := insertTestArtifacts(ctx, tx, tenant, run, job, attempt, part.data, now, part.expiry); err != nil {
			return err
		}
		job.setAttempt(*attempt)
		if _, err := tx.Exec(ctx, `UPDATE test_jobs SET result=$5 WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND cell_id=$4`,
			tenant, run.ProjectID, run.ID, job.CellID, job); err != nil {
			return err
		}
	}
	return nil
}
