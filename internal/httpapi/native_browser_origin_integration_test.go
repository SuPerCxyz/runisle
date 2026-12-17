package httpapi

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresNativeBrowserGuard(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL instance")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	guest := newMatrixGuest(t)
	binding := fixtureMatrixBinding()
	binding.Provider, binding.NativePlaywrightPolicy = guest, matrixPolicy
	exerciseBrowserGuard(t, ctx, dsn, binding, guest)
}

// The real KVM case supplies a dedicated root disk and the normal Host
// transport. The PG-only case also models a re-registration of an older image.
func exerciseBrowserGuard(t *testing.T, ctx context.Context, dsn string, binding platform.RuntimeBinding, fixture *matrixGuestFixture) {
	t.Helper()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Navigation scope", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	binding.TenantID = owner.TenantID
	if err := server.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	project, source, revision := prepareNativeFixtureSource(t, server, token, []string{"app.cjs", "blocked.cjs", "failing.cjs"},
		[]string{guardApp, guardSuite, matrixFail})
	probe := func(key string) {
		t.Helper()
		op := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, key+"-test", 0,
			schema{"project_id": project, "template_id": binding.TemplateRevisionID, "vcpu": 1, "memory_mb": 1024}, 202)
		waitMatrixOperation(t, ctx, server, token, op)
		path := "/api/v1/sandboxes/" + op["resource_id"].(string)
		waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "POST", path+"/image-probe", token, key+"-probe", 0, schema{}, 202))
		waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "DELETE", path, token, key+"-delete", 0, schema{}, 202))
	}
	probe("current")
	target := requestJSON(t, server, "POST", "/api/v1/test-targets", token, "origin-target", 0, schema{"project_id": project, "name": "Application", "spec": schema{
		"kind": "sandbox_service", "service_component_key": "runner", "allowed_origins": []string{"http://127.0.0.1:3197"}, "credential_secret_refs": []string{},
		"health_path": "/health", "network_policy_id": matrixPolicy}}, 201)
	preview := func(key, suite string, index int) schema {
		t.Helper()
		if fixture == nil {
			host := requestJSON(t, server, "POST", "/api/v1/hosts/"+binding.InstanceID+"/probe", token, key+"-host", 0, schema{}, 200)
			if host["reserved_guests"] != float64(0) || host["capacity"].(schema)["active_guests"] != float64(0) {
				t.Fatal("unclean dedicated host")
			}
		}
		engine := matrixBrowsers[index]
		command := func(args ...string) schema {
			return schema{"executable": "/usr/bin/node", "args": args, "working_dir": "/workspace", "timeout_seconds": 40}
		}
		spec := schema{
			"suite":     schema{"kind": "project_source", "source_id": source, "project_revision_manifest_id": revision, "path": "."},
			"target_id": target["target_id"], "expected_target_version": 1, "parallelism_limit": 1, "timeout_seconds": 120, "fail_fast": false,
			"environments": []schema{{"component_key": "runner", "role": "test_runner", "scope": schema{"kind": "project"},
				"environment_request": schema{"mode": "auto"}, "depends_on": []string{}, "expose_ports": []int{3197},
				"start_command": command("/workspace/suite/app.cjs"), "test_command": command("/opt/runisle-browser/run.cjs", "/workspace/suite/"+suite)}},
			"browser_execution": schema{"location": "local", "framework": "playwright", "protocol": "playwright",
				"browser": schema{"engine": engine.engine, "brand": engine.brand, "version": engine.version, "os": schema{"family": "linux"}}},
			"matrix":              schema{"axes": []any{}, "exclude": []any{}, "optional_combinations": []any{}, "max_cells": 1},
			"test_data_isolation": schema{"mode": "per_attempt_namespace"},
			"artifact_policy":     schema{"collect_on": "always", "kinds": []string{"environment_proof", "screenshot"}, "retention_seconds": 3600, "redact_secrets": true},
		}
		if suite == "blocked.cjs" {
			retries := 0
			if fixture == nil {
				retries = 1
			}
			spec["retry_policy"] = schema{"max_platform_attempts": 2, "max_framework_retries": retries,
				"retry_on": []string{"assertion_failed", "environment_error"}, "preserve_failed_attempts": true}
		}
		plan := requestJSON(t, server, "POST", "/api/v1/test-plans", token, key+"-plan", 0, schema{"project_id": project, "name": key, "spec": spec}, 201)
		return callMCP(t, ctx, client, "test_matrix_preview", schema{"project_id": project, "test_plan_id": plan["test_plan_id"],
			"test_plan_revision_id": plan["test_plan_revision_id"], "project_revision_manifest_id": revision, "expected_version": 1,
			"idempotency_key": key + "-preview"}, "ok", "")
	}
	const base = "/api/v1/test-runs"
	start := func(key string, fixed schema, status int) schema {
		t.Helper()
		return requestJSON(t, server, "POST", base, token, key+"-start", 1, schema{"project_id": project, "preview_id": fixed["preview_id"],
			"expected_preview_sha256": fixed["preview_sha256"], "execution_policy": "require_all_supported"}, status)
	}
	finish := func(key string, fixed schema) schema {
		t.Helper()
		if fixed["required_supported"] != float64(1) {
			t.Fatalf("current browser lacks verified route: %s", key)
		}
		run := start(key, fixed, 200)
		waitMatrixCondition(t, ctx, func() bool {
			run = requestJSON(t, server, "GET", base+"/"+run["test_run_id"].(string)+"?project_id="+project, token, "", 0, nil, 200)
			switch run["state"] {
			case "completed", "cancelled", "failed", "blocked":
				return true
			}
			return false
		})
		return run
	}
	for index, engine := range matrixBrowsers {
		if fixture != nil {
			fixture.blockOrigin.Store(true)
		}
		run := finish(engine.engine, preview(engine.engine, "blocked.cjs", index))
		checkDeniedJob(t, ctx, client, project, run)
		if again := requestJSON(t, server, "POST", base+"/"+run["test_run_id"].(string)+"/retry-previews", token,
			engine.engine+"-retry", int(run["version"].(float64)), nil, 409); again["code"] != "NO_FAILED_CELLS" {
			t.Fatal("blocked scope became eligible for a failed-cell replay")
		}
		var one bool
		if err := db.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(e.state='exited' AND e.exit_code=3 AND e.stderr='' AND e.stdout='') FROM runtime_executions e JOIN operations o ON (e.tenant_id,e.operation_id)=(o.tenant_id,o.id) JOIN test_runs r ON (r.tenant_id,r.operation_id)=(o.tenant_id,o.parent_test_operation_id) WHERE r.tenant_id=$1 AND r.id=$2`, owner.TenantID, run["test_run_id"]).Scan(&one); err != nil || !one {
			t.Fatalf("unexpected dispatch, missing cleanup, or retained Guest output: %v", err)
		}
		t.Logf("PE-036 %s %s state=blocked code=TARGET_ORIGIN_DENIED attempts=1 cleanup=completed", engine.engine, engine.version)
	}
	if fixture == nil {
		return
	}
	// Simulate a new probe on an old image. Never modify old observations,
	// previews, or TestRuns to arrange this case.
	failed := finish("failure", preview("failure", "failing.cjs", 0))
	stale := preview("stale", "failing.cjs", 0)
	if failed["outcome"] != "failed" || stale["required_supported"] != float64(1) {
		t.Fatal("expected a failed job and an unused supported preview")
	}
	fixture.legacyOrigin.Store(true)
	probe("legacy")
	observation := preview("legacy", "failing.cjs", 0)
	if observation["required_unverified"] != float64(1) || observation["required_supported"] != float64(0) {
		t.Fatal("legacy probe was treated as current")
	}
	if result := start("legacy", observation, 200); result["state"] != "blocked" || len(result["jobs"].([]any)[0].(schema)["attempts"].([]any)) != 0 {
		t.Fatal("legacy runner was dispatched")
	}
	if staleResult := start("stale", stale, 409); staleResult["code"] != "ENVIRONMENT_REVALIDATION_REQUIRED" {
		t.Fatal("a new probe did not invalidate an unused preview")
	}
	path := base + "/" + failed["test_run_id"].(string)
	retry := requestJSON(t, server, "POST", path+"/retry-previews", token, "legacy-retry", int(failed["version"].(float64)), nil, 409)
	if retry["code"] != "ENVIRONMENT_REVALIDATION_REQUIRED" {
		t.Fatal("retry on obsolete browser image was not rejected")
	}
	if original := requestJSON(t, server, "GET", path+"?project_id="+project, token, "", 0, nil, 200); original["outcome"] != "failed" || original["version"] != failed["version"] {
		t.Fatal("legacy run was changed or hidden")
	}
}

func checkDeniedJob(t *testing.T, ctx context.Context, client *mcp.ClientSession, project string, run schema) {
	t.Helper()
	copy := callMCP(t, ctx, client, "test_run_get", schema{"project_id": project, "test_run_id": run["test_run_id"]}, "ok", "")
	for _, current := range []schema{run, copy} {
		job := current["jobs"].([]any)[0].(schema)
		attempts := job["attempts"].([]any)
		if current["outcome"] != "incomplete" || current["summary"].(schema)["all_passed"] != false || job["state"] != "blocked" ||
			job["error_code"] != "TARGET_ORIGIN_DENIED" || len(attempts) != 1 {
			t.Fatalf("scope denial became green, lost its classification, or retried: state=%v error=%v attempts=%d", job["state"], job["error_code"], len(attempts))
		}
		a := attempts[0].(schema)
		if a["cleanup"].(schema)["state"] != "completed" || a["framework_retry_count"] != float64(0) ||
			len(a["execution_ids"].([]any)) != 1 || a["exit_code"] != float64(3) || a["state"] != "blocked" || a["error_code"] != "TARGET_ORIGIN_DENIED" {
			t.Fatal("inconsistent scope refusal or incomplete cleanup")
		}
	}
}

// Both listeners are inside this one isolated Guest. A suite deliberately
// swallowing the navigation error must not be able to report success.
const guardApp = `
const http = require('node:http');
const fs = require('node:fs');
const stats = { redirected: 0, escaped: 0 };
const persist = () => fs.writeFileSync('/workspace/guard-observation.json', JSON.stringify(stats), { mode: 0o600 });
const separate = http.createServer((req,res) => {
  stats.escaped++;
  persist();
  res.end('other');
});
separate.listen(0, '127.0.0.1', () => {
  persist();
  http.createServer((req, res) => {
    if (req.url === '/redirect') {
      stats.redirected++;
      persist();
      return res.writeHead(302, {location: 'http://127.0.0.1:' + separate.address().port + '/other'}).end();
    }
    res.writeHead(200, { 'content-type':'text/html' }).end('<button>Save</button><output>pending</output>');
  }).listen(Number(process.env.PORT), '127.0.0.1');
});
`
const guardSuite = `
module.exports = async ({page, baseURL}) => {
  await page.goto(baseURL + '/redirect', {timeout: 5000}).catch(() => undefined);
};
`
