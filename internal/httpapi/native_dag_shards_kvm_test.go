//go:build linux && amd64 && runisle_browser_fixture

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const dagShardInventory = `{"cases":[{"id":"first","file":"flaky.cjs"},{"id":"second","file":"expect-fail.cjs"}]}`

const dagFlakyCase = `module.exports = async (args) => {
  const {page, assert, baseURL, retry} = args;
  assert.equal(await page.evaluate(() => document.cookie), '');
  await require('./suite.cjs')(args);
  await new Promise(resolve => setTimeout(resolve, 4000));
  await page.context().addCookies([{ name: 'attempt', value: 'private', url: baseURL }]);
  assert.equal(retry, 1);
};`

const dagFailingCase = `module.exports = async (args) => {
  await require('./suite.cjs')(args);
  await new Promise(resolve => setTimeout(resolve, 4000));
  args.assert.equal(await args.page.locator('output').textContent(), 'deliberate assertion failure');
};`

func exerciseDAGShards(t *testing.T, ctx context.Context, server *testServer, client *mcp.ClientSession, db *pgx.Conn,
	token, outside, project, source, revision, target, browser, service string) {
	t.Helper()
	workspaces := map[string]bool{}
	for _, scenario := range []struct {
		name, outcome string
		count         int
		complete      bool
	}{{"parallel_shards", "failed", 2, true}, {"omitted_shard", "incomplete", 1, false}} {
		t.Run(scenario.name, func(t *testing.T) {
			for _, name := range []string{"dag-native-browser", "dag-native-services"} {
				current := requestJSON(t, server, "POST", "/api/v1/hosts/"+name+"/probe", token, scenario.name+"-probe-"+name, 0, map[string]any{}, 200)
				if current["capacity"].(map[string]any)["active_guests"] != float64(0) || current["reserved_guests"] != float64(0) {
					t.Fatal("Previous shard instances have not been released")
				}
			}
			spec := dagTestSpec(source, revision, target, browser, service, "dependency.cjs", 15, 1)
			spec["artifact_policy"].(map[string]any)["kinds"] = []string{"environment_proof", "screenshot", "junit", "html_report", "coverage"}
			spec["parallelism_limit"], spec["timeout_seconds"] = 2, 190
			spec["retry_policy"] = map[string]any{"max_platform_attempts": 1, "max_framework_retries": 1,
				"retry_on": []string{"assertion_failed"}, "preserve_failed_attempts": true}
			runner := spec["environments"].([]map[string]any)[0]
			runner["test_command"].(map[string]any)["args"] = []string{"/opt/runisle-browser/run.cjs", "/workspace/suite/inventory.json"}
			matrix := spec["matrix"].(map[string]any)
			axes := matrix["axes"].([]map[string]any)
			values := make([]map[string]any, 0, scenario.count)
			for i := 1; i <= scenario.count; i++ {
				values = append(values, map[string]any{"value_id": []string{"first", "second"}[i-1], "kind": "shard", "component_key": "runner",
					"shard": map[string]any{"index": i, "count": 2}})
			}
			matrix["axes"], matrix["max_cells"] = append(axes, map[string]any{"axis_id": "shard", "values": values}), scenario.count
			plan := requestJSON(t, server, "POST", "/api/v1/test-plans", token, scenario.name+"-plan", 0,
				map[string]any{"project_id": project, "name": scenario.name, "spec": spec}, 201)
			preview := callMCP(t, ctx, client, "test_matrix_preview", map[string]any{"project_id": project, "test_plan_id": plan["test_plan_id"],
				"test_plan_revision_id": plan["test_plan_revision_id"], "project_revision_manifest_id": revision,
				"expected_version": 1, "idempotency_key": scenario.name + "-preview"}, "ok", "")
			if preview["required_supported"] != float64(scenario.count) {
				t.Fatalf("sharded cells not executable: %v", preview["cells"])
			}
			started := requestJSON(t, server, "POST", "/api/v1/test-runs", token, scenario.name+"-start", 1, map[string]any{
				"project_id": project, "preview_id": preview["preview_id"], "expected_preview_sha256": preview["preview_sha256"],
				"execution_policy": "require_all_supported"}, 200)
			id := started["test_run_id"].(string)
			var finished map[string]any
			waitMatrixCondition(t, ctx, func() bool {
				finished = requestJSON(t, server, "GET", "/api/v1/test-runs/"+id+"?project_id="+project, token, "", 0, nil, 200)
				return finished["finished_at"] != nil
			})
			jobs := finished["jobs"].([]any)
			if finished["outcome"] != scenario.outcome || finished["coverage_complete"] != scenario.complete || finished["summary"].(map[string]any)["all_passed"] != false {
				for _, raw := range jobs {
					job := raw.(map[string]any)
					t.Logf("run=%s cell=%v state=%v error=%v", id, job["cell_id"], job["state"], job["error_code"])
				}
				t.Fatalf("run %s coverage=%v outcome=%v", id, finished["coverage_complete"], finished["outcome"])
			}
			assertDAGShardAttempts(t, ctx, db, id, scenario.count, jobs, workspaces)
			list := requestJSON(t, server, "GET", "/api/v1/test-runs?project_id="+project, token, "", 0, nil, 200)
			found := false
			for _, raw := range list["items"].([]any) {
				item := raw.(map[string]any)
				if item["test_run_id"] == id {
					found = item["coverage_complete"] == scenario.complete
				}
			}
			resource, err := client.ReadResource(ctx, &mcp.ReadResourceParams{URI: "microvm://test-runs/" + id})
			var view map[string]any
			if !found || err != nil || len(resource.Contents) != 1 || json.Unmarshal([]byte(resource.Contents[0].Text), &view) != nil ||
				view["coverage_complete"] != scenario.complete {
				t.Fatalf("coverage did not match the TestRun list and MCP resource: %v %v", err, view)
			}
			tool := callMCP(t, ctx, client, "test_run_get", map[string]any{"project_id": project, "test_run_id": id}, "ok", "")
			if tool["outcome"] != scenario.outcome {
				t.Fatalf("fixed MCP tool delivered a different outcome: %v", tool)
			}
			assertDAGArtifacts(t, ctx, server, client, token, outside, project, id, "", scenario.count)
			assertShardReports(t, ctx, server, client, db, token, outside, project, id, revision, scenario.complete, jobs)
			if scenario.count == 2 {
				var overlap bool
				err := db.QueryRow(ctx, `SELECT EXISTS (
					SELECT 1 FROM test_runs r JOIN operations a ON (r.tenant_id,r.operation_id)=(a.tenant_id,a.parent_test_operation_id)
					JOIN operations b ON (a.tenant_id,a.parent_test_operation_id)=(b.tenant_id,b.parent_test_operation_id)
					JOIN operation_attempts x ON (a.tenant_id,a.id)=(x.tenant_id,x.operation_id)
					JOIN operation_attempts y ON (b.tenant_id,b.id)=(y.tenant_id,y.operation_id)
					WHERE r.id=$1 AND a.kind='sandbox.exec' AND b.kind='sandbox.exec' AND a.test_job_id<>b.test_job_id
					AND x.outcome='succeeded' AND y.outcome='succeeded' AND x.started_at<y.finished_at AND y.started_at<x.finished_at)`, id).Scan(&overlap)
				if err != nil || !overlap {
					t.Fatalf("run %s showed no overlapping browser operations: %v", id, err)
				}
			}
			t.Logf("run=%s coverage_complete=%v outcome=%s shard_count=%d overlapping_browser_operations=%v", id,
				scenario.complete, scenario.outcome, scenario.count, scenario.count == 2)
		})
	}
}

func assertDAGShardAttempts(t *testing.T, ctx context.Context, db *pgx.Conn, run string, count int, jobs []any, workspaces map[string]bool) {
	t.Helper()
	seen, inventory := map[float64]bool{}, ""
	if len(jobs) != count {
		t.Fatalf("run %s returned %d shard jobs, wanted %d", run, len(jobs), count)
	}
	for _, raw := range jobs {
		job := raw.(map[string]any)
		attempts := job["attempts"].([]any)
		if len(attempts) != 1 {
			t.Fatalf("framework retries must preserve one platform attempt: %v", job)
		}
		attempt := attempts[0].(map[string]any)
		coverage, ok := attempt["coverage"].(map[string]any)
		if !ok || coverage["complete"] != true || attempt["framework_retry_count"] != float64(1) ||
			attempt["test_counts"].(map[string]any)["total"] != float64(1) {
			t.Fatalf("run %s did not verify a complete framework retry: %v", run, attempt)
		}
		sha := coverage["test_inventory_sha256"].(string)
		if inventory != "" && sha != inventory {
			t.Fatalf("run %s grouped different inventories", run)
		}
		inventory = sha
		shard := coverage["shard"].(map[string]any)
		index := shard["index"].(float64)
		if seen[index] || shard["count"] != float64(2) || index < 1 || index > float64(count) ||
			(index == 1 && (job["state"] != "passed" || job["flaky"] != true)) ||
			(index == 2 && (job["state"] != "failed" || job["error_code"] != "ASSERTION_FAILED")) {
			t.Fatalf("run %s has unexpected shard %v or result: %v", run, shard, job)
		}
		seen[index] = true
		assertDAGReclaimed(t, ctx, db, run, attempt, workspaces)
		t.Logf("run=%s shard=%v/2 cases=1 framework_retries=1 flaky=%v state=%v test_inventory_sha256=%s", run, index, job["flaky"], job["state"], sha)
	}
}

func assertShardReports(t *testing.T, ctx context.Context, server *testServer, client *mcp.ClientSession, db *pgx.Conn,
	token, outside, project, id, revision string, complete bool, jobs []any) {
	t.Helper()
	base := "/api/v1/test-runs/" + id + "/artifacts"
	list := requestJSON(t, server, "GET", base+"?project_id="+project, token, "", 0, nil, 200)
	merged, parts := map[string]int{}, map[string]int{}
	for _, row := range list["items"].([]any) {
		meta := row.(map[string]any)
		kind := meta["kind"].(string)
		if kind != "junit" && kind != "html_report" && kind != "coverage" {
			continue
		}
		item := meta["artifact_id"].(string)
		if !strings.HasPrefix(item, "merged-") {
			parts[kind]++
			continue
		}
		merged[kind]++
		path := base + "/" + item
		req := rawRequest(t, server, "GET", path, token, nil, 200)
		data, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil || !bytes.Contains(data, []byte(revision)) || !bytes.Contains(data, []byte("first")) || !bytes.Contains(data, []byte("second")) || bytes.Contains(data, []byte("<script")) {
			t.Fatalf("missing fixed revision or cases in merged %s", kind)
		}
		for _, entry := range jobs {
			job := entry.(map[string]any)
			attempt := job["attempts"].([]any)[0].(map[string]any)
			for _, reference := range []any{job["job_id"], job["cell_id"], job["cell_plan_id"], attempt["attempt_id"], attempt["coverage"].(map[string]any)["test_inventory_sha256"]} {
				if !bytes.Contains(data, []byte(reference.(string))) {
					t.Fatalf("missing shard ownership in merged %s", kind)
				}
			}
		}
		if kind == "coverage" {
			var report struct {
				Sources []any          `json:"sources"`
				Counts  map[string]int `json:"test_counts"`
			}
			if json.Unmarshal(data, &report) != nil || len(report.Sources) != 2 || report.Counts["total"] != 2 || report.Counts["passed"] != 1 || report.Counts["failed"] != 1 {
				t.Fatal("merged coverage counts are inconsistent")
			}
		}
		resource := &mcp.ReadResourceParams{URI: meta["resource_uri"].(string)}
		result, err := client.ReadResource(ctx, resource)
		if err != nil || len(result.Contents) != 1 || !bytes.Equal(result.Contents[0].Blob, data) && result.Contents[0].Text != string(data) {
			t.Fatalf("MCP and REST disagree for merged %s", kind)
		}
		rawRequest(t, server, "GET", path, outside, nil, 404).Body.Close()
		if _, err := db.Exec(ctx, `UPDATE test_artifacts SET expires_at=clock_timestamp()-interval '1 second' WHERE project_id=$1 AND run_id=$2 AND id=$3`, project, id, item); err != nil {
			t.Fatal(err)
		}
		rawRequest(t, server, "GET", path, token, nil, 404).Body.Close()
		if _, err := client.ReadResource(ctx, resource); err == nil {
			t.Fatalf("expired merged %s remained readable", kind)
		}
	}
	want := 0
	if complete {
		want = 1
	}
	for _, kind := range []string{"junit", "html_report", "coverage"} {
		if merged[kind] != want || parts[kind] != len(jobs) {
			t.Fatalf("unexpected report counts for %s: merged=%d individual=%d", kind, merged[kind], parts[kind])
		}
	}
	t.Logf("verified merged reports=%d individual reports=%d", want*3, len(jobs)*3)
}
