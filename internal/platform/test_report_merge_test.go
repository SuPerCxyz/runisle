package platform

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestShardReportsRequireCompleteOrderedEvidence(t *testing.T) {
	var spec testPlanSpec
	spec.Artifacts.Kinds = []string{"junit", "html_report", "coverage"}
	spec.Artifacts.Collect = "always"
	expected := []nativeSuiteCase{{ID: "first", File: "one.cjs", SHA: strings.Repeat("a", 64)}, {ID: "second", File: "two.cjs", SHA: strings.Repeat("b", 64)}}
	digest, err := contentDigest(expected)
	if err != nil {
		t.Fatal(err)
	}
	base := func() shardGroup {
		t.Helper()
		var group shardGroup
		for i, item := range expected {
			attempt := newTestAttempt()
			attempt.Coverage = &testCoverage{Inventory: digest, Shard: testShard{Index: i + 1, Count: 2}, FrameworkVersion: nativeSuiteVersion, Complete: true}
			attempt.Browsers = []observedTestBrowser{{Brand: "firefox", Engine: "firefox", Version: "153.0"}}
			attempt.Counts.Total = 1
			if i == 0 {
				attempt.Counts.Passed = 1
			} else {
				attempt.Counts.Failed = 1
			}
			job := testJob{ID: NewID("job"), CellID: NewID("cell"), CellPlan: NewID("plan"), Attempts: []testAttempt{attempt}}
			source := sourceForReport(&testRun{ID: "run", ProjectRevision: "revision", PlanRevision: "plan", PreviewHash: "preview"}, &job, &attempt, NewID("proof"))
			shard := shardProof{Source: source, Cases: []nativeSuiteCase{item}, Guest: nativeRunResult{AppSHA: digest, SuiteSHA: digest, Cases: []nativeSuiteCaseResult{{ID: item.ID, Outcomes: []bool{false, i == 0}}}}}
			if err := group.add(&job, shard, time.Now().Add(2*time.Hour-time.Duration(i)*time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
		return group
	}
	g := base()
	for name, edit := range map[string]func(*shardProof){
		"run":               func(p *shardProof) { p.Source.Run = "another-run" },
		"cell":              func(p *shardProof) { p.Source.Cell = "another-cell" },
		"attempt":           func(p *shardProof) { p.Source.Attempt = "another-attempt" },
		"revision":          func(p *shardProof) { p.Source.Revision = "another-revision" },
		"plan":              func(p *shardProof) { p.Source.Plan = "another-plan" },
		"preview":           func(p *shardProof) { p.Source.Preview = "another-preview" },
		"application_bytes": func(p *shardProof) { p.Guest.AppSHA = strings.Repeat("c", 64) },
		"suite_bytes":       func(p *shardProof) { p.Guest.SuiteSHA = strings.Repeat("d", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			g := base()
			last := g.parts[1]
			part := shardProof{Source: g.report.Sources[1], Guest: nativeRunResult{AppSHA: digest, SuiteSHA: digest}}
			g.parts = g.parts[:1]
			g.report.Sources = g.report.Sources[:1]
			edit(&part)
			if err := g.add(last, part, g.expires); err == nil {
				t.Fatal("mixed shard evidence accepted")
			}
		})
	}
	output, err := g.render(spec)
	if err != nil || len(output) != 3 || g.expires.After(time.Now().Add(time.Hour)) {
		t.Fatalf("invalid merged reports %d %v", len(output), err)
	}
	for _, item := range output {
		if !strings.HasPrefix(item.id, "merged-") || !bytes.Contains(item.body, []byte(g.report.Sources[1].Attempt)) || !bytes.Contains(item.body, []byte(digest)) {
			t.Fatalf("incomplete %s provenance", item.kind)
		}
	}
	var parsed testReport
	if json.Unmarshal(output[2].body, &parsed) != nil || parsed.Counts.Total != 2 || parsed.Counts.Failed != 1 || len(parsed.Cases) != 2 ||
		len(parsed.Sources) != 2 || parsed.Cases[0].Retries != 1 || parsed.Cases[1].Result != "failed" {
		t.Fatal("incomplete case coverage")
	}
	for name, change := range map[string]func(*shardGroup){
		"missing_member":   func(g *shardGroup) { g.parts = g.parts[:1] },
		"wrong_count":      func(g *shardGroup) { g.report.Sources[0].Shard.Count++ },
		"wrong_assignment": func(g *shardGroup) { g.report.Cases[0].Shard = 2 },
		"duplicate_case":   func(g *shardGroup) { g.inventory[0].ID = g.inventory[1].ID },
		"changed_file":     func(g *shardGroup) { g.inventory[0].SHA = strings.Repeat("f", 64) },
		"expired":          func(g *shardGroup) { g.expires = time.Now().Add(-time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			g := base()
			change(&g)
			if output, err := g.render(spec); err == nil || len(output) != 0 {
				t.Fatal("partial or mixed reports accepted")
			}
		})
	}
}
