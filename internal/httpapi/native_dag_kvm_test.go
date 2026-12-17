//go:build linux && amd64 && runisle_browser_fixture

package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

const dagDependency = `
const http = require('node:http');
const fs = require('node:fs');
const assert = require('node:assert/strict');
assert.equal(fs.existsSync('/workspace/private-marker'), false);
fs.writeFileSync('/workspace/private-marker', 'dependency');
const marker = fs.readFileSync('/usr/local/share/runisle-build', 'utf8').trim();
http.createServer((request, response) => {
  if (request.url !== '/value') { response.writeHead(404); return response.end(); }
  response.end('dependency: ' + marker);
}).listen(Number(process.env.PORT), process.env.HOST);
`

const dagApp = `
const http = require('node:http');
const fs = require('node:fs');
const assert = require('node:assert/strict');
assert.equal(fs.existsSync('/workspace/private-marker'), false);
fs.writeFileSync('/workspace/private-marker', 'application');
const marker = fs.readFileSync('/usr/local/share/runisle-build', 'utf8').trim();
http.createServer(async (request, response) => {
  try {
    const service = await fetch(process.env.DEPENDENCY_URL, {signal: AbortSignal.timeout(2000)});
    if (!service.ok) throw new Error('dependency response');
    const value = await service.text();
    if (request.url === '/health') return response.end('ready');
    response.writeHead(200, {'Content-Type': 'text/html; charset=utf-8'});
    response.end('<h1>' + marker + '</h1><output>' + value + '</output>');
  } catch {
    response.writeHead(503); response.end('not ready');
  }
}).listen(Number(process.env.PORT), process.env.HOST);
`

const dagSuite = `module.exports = async ({ page, assert, baseURL }) => {
  const fs = require('node:fs');
  assert.equal(fs.existsSync('/workspace/private-marker'), false);
  assert.match(fs.readFileSync('/usr/local/share/runisle-build', 'utf8'), /Native browser fixture/);
  assert.equal(new URL(baseURL).origin, process.env.APP_ORIGIN);
  await page.goto(baseURL, {waitUntil: 'domcontentloaded', timeout: 8000});
  assert.equal(await page.locator('h1').textContent(), 'RunIsle Native service fixture');
  assert.equal(await page.locator('output').textContent(), 'dependency: RunIsle Native service fixture');
};`

func TestNativeServiceDAGKVM(t *testing.T) {
	exerciseNativeServiceDAG(t, "dag")
}

func TestNativeServiceDAGThreeBrowsersKVM(t *testing.T) {
	exerciseNativeServiceDAG(t, "dag-engines")
}

func TestNativeServiceDAGShardsKVM(t *testing.T) {
	exerciseNativeServiceDAG(t, "dag-shards")
}

func exerciseNativeServiceDAG(t *testing.T, mode string) {
	t.Helper()
	dsn, assets, state := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_ASSETS"), os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_STATE")
	if dsn == "" || assets == "" || state == "" {
		t.Skipf("run scripts/test-native-playwright.sh %s", mode)
	}
	slots, limit := 1, 6*time.Minute
	if mode == "dag-shards" {
		slots, limit = 2, 8*time.Minute
	}
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	t.Cleanup(cancel)
	browser := dagRuntimeBinding(t, ctx, assets, state, "browser", "root.ext4", "marker", slots, 1024)
	services := dagRuntimeBinding(t, ctx, assets, state, "services", "service.ext4", "service-marker", 2*slots, 512)
	if browser.BuildRef == services.BuildRef || browser.CatalogArtifact.RootFSDigest == services.CatalogArtifact.RootFSDigest {
		t.Fatal("DAG fixture requires two independently pinned guest images")
	}
	t.Logf("browser_build=%s browser_root=%s service_build=%s service_root=%s", browser.BuildRef,
		browser.CatalogArtifact.RootFSDigest, services.BuildRef, services.CatalogArtifact.RootFSDigest)

	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Private DAG", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Outside DAG", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	for _, binding := range []platform.RuntimeBinding{browser, services} {
		binding.TenantID = owner.TenantID
		if err := server.ConfigureRuntime(ctx, binding); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	paths, files := []string{"app.cjs", "dependency.cjs", "offline.cjs", "suite.cjs"}, []string{dagApp, dagDependency, "setInterval(() => {}, 1000);", dagSuite}
	if mode == "dag-shards" {
		paths, files = append(paths, "inventory.json", "flaky.cjs", "expect-fail.cjs"), append(files, dagShardInventory, dagFlakyCase, dagFailingCase)
	}
	project, source, revision := prepareNativeFixtureSource(t, server, token, paths, files)
	browserProfile := probeAndPinDAGImage(t, ctx, server, token, project, browser, 1024)
	serviceProfile := probeAndPinDAGImage(t, ctx, server, token, project, services, 512)
	target := requestJSON(t, server, "POST", "/api/v1/test-targets", token, "dag-target", 0,
		map[string]any{"project_id": project, "name": "Private application",
			"spec": map[string]any{"kind": "sandbox_service", "allowed_origins": []string{"http://127.0.0.1:3197"},
				"network_policy_id": matrixPolicy, "credential_secret_refs": []string{}, "health_path": "/health", "service_component_key": "app"}}, 201)
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	if mode == "dag-shards" {
		exerciseDAGShards(t, ctx, server, client, db, token, outside, project, source, revision, target["target_id"].(string), browserProfile, serviceProfile)
		return
	}
	checkDAGBudgetBeforeAllocation(t, ctx, server, client, db, token, project, source, revision, target["target_id"].(string), browserProfile, serviceProfile)
	allWorkspaces := map[string]bool{}
	type dagScenario struct {
		name, dependency, outcome, errorCode string
		wait, engines                        int
	}
	scenarios := []dagScenario{
		{"success", "dependency.cjs", "all_passed", "", 15, 1},
		{"dependency_unready", "offline.cjs", "failed", "APP_READINESS_FAILED", 4, 1},
		{"cancel_active_routes", "offline.cjs", "cancelled", "CANCELLED", 60, 1},
	}
	if mode == "dag-engines" {
		scenarios = []dagScenario{{"three_engines", "dependency.cjs", "all_passed", "", 15, len(matrixBrowsers)}}
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			spec := dagTestSpec(source, revision, target["target_id"].(string), browserProfile, serviceProfile, scenario.dependency, scenario.wait, scenario.engines)
			plan := requestJSON(t, server, "POST", "/api/v1/test-plans", token, scenario.name+"-plan", 0,
				map[string]any{"project_id": project, "name": scenario.name, "spec": spec}, 201)
			preview := callMCP(t, ctx, client, "test_matrix_preview", map[string]any{"project_id": project, "test_plan_id": plan["test_plan_id"],
				"test_plan_revision_id": plan["test_plan_revision_id"], "project_revision_manifest_id": revision, "expected_version": 1, "idempotency_key": scenario.name}, "ok", "")
			if preview["required_supported"] != float64(scenario.engines) {
				t.Fatalf("fixed DAG preview has no verified route: %v", preview["cells"])
			}
			for _, cell := range preview["cells"].([]any) {
				route := cell.(map[string]any)["target_route"]
				if route.(map[string]any)["kind"] != "managed_tunnel" {
					t.Fatalf("DAG preview does not describe the isolated route: %v", route)
				}
			}
			started := requestJSON(t, server, "POST", "/api/v1/test-runs", token, scenario.name+"-start", 1, map[string]any{
				"project_id": project, "preview_id": preview["preview_id"], "expected_preview_sha256": preview["preview_sha256"],
				"execution_policy": "require_all_supported"}, 200)
			id := started["test_run_id"].(string)
			t.Logf("run=%s queued", id)
			const runs = "/api/v1/test-runs/"
			get := func() map[string]any {
				return requestJSON(t, server, "GET", runs+id+"?project_id="+project, token, "", 0, nil, 200)
			}
			if scenario.outcome == "cancelled" {
				activeRoutes, stopWait := context.WithTimeout(ctx, 105*time.Second)
				t.Cleanup(stopWait)
				waitMatrixCondition(t, activeRoutes, func() bool {
					var active int
					err := db.QueryRow(ctx, `SELECT count(*) FROM test_service_bindings WHERE run_id=$1 AND state='active'`, id).Scan(&active)
					if err != nil {
						t.Fatal(err)
					}
					if active != 2 && get()["state"] == "completed" {
						t.Fatalf("Run %s finished before both private routes opened: %v", id, get()["jobs"])
					}
					return active == 2
				})
				requestJSON(t, server, "POST", runs+id+"/cancel", token, scenario.name+"-cancel", int(get()["version"].(float64)),
					map[string]any{"project_id": project}, 200)
			}
			var completed map[string]any
			waitMatrixCondition(t, ctx, func() bool {
				completed = get()
				switch completed["state"] {
				case "completed", "failed", "cancelled", "blocked":
					return true
				}
				return false
			})
			requestJSON(t, server, "GET", runs+id+"?project_id="+project, outside, "", 0, nil, 404)
			jobs := completed["jobs"].([]any)
			if completed["outcome"] != scenario.outcome {
				for _, raw := range jobs {
					job := raw.(map[string]any)
					t.Logf("run=%s cell=%v state=%v error=%v", id, job["cell_id"], job["state"], job["error_code"])
				}
				t.Fatalf("run %s returned outcome %v, want %s", id, completed["outcome"], scenario.outcome)
			}
			if len(jobs) != scenario.engines {
				t.Fatalf("run %s returned %d cells, want %d", id, len(jobs), scenario.engines)
			}
			expectedEngines := make(map[string]string)
			for _, requested := range matrixBrowsers[:scenario.engines] {
				expectedEngines[requested.engine] = requested.version
			}
			for _, raw := range jobs {
				job := raw.(map[string]any)
				attempts := job["attempts"].([]any)
				if len(attempts) != 1 {
					t.Fatalf("expected one attempt per fixed job: %v", job)
				}
				attempt := attempts[0].(map[string]any)
				if scenario.errorCode != "" && attempt["error_code"] != scenario.errorCode {
					t.Fatalf("run %s reported an unexpected component error: %v", id, attempt)
				}
				assertDAGReclaimed(t, ctx, db, id, attempt, allWorkspaces)
				if scenario.outcome == "all_passed" {
					engine, version := assertDAGImageEvidence(t, attempt, browser, services)
					if expectedEngines[engine] != version {
						t.Fatalf("unexpected or repeated browser engine and build %s %s", engine, version)
					}
					delete(expectedEngines, engine)
					t.Logf("run=%s attempt=%v engine=%s browser=%s", id, attempt["attempt_id"], engine, version)
				}
			}
			if scenario.outcome == "all_passed" && len(expectedEngines) != 0 {
				t.Fatalf("run %s did not execute these locked browsers: %v", id, expectedEngines)
			}
			expectedScreenshots := 0
			if scenario.outcome == "all_passed" {
				expectedScreenshots = scenario.engines
			}
			assertDAGArtifacts(t, ctx, server, client, token, outside, project, id, scenario.errorCode, expectedScreenshots)
		})
	}
}

func checkDAGBudgetBeforeAllocation(t *testing.T, ctx context.Context, server *testServer, client *mcp.ClientSession, db *pgx.Conn,
	token, project, source, revision, target, browser, services string) {
	t.Helper()
	spec := dagTestSpec(source, revision, target, browser, services, "dependency.cjs", 15, 1)
	spec["parallelism_limit"] = 2
	matrix := spec["matrix"].(map[string]any)
	axis := matrix["axes"].([]map[string]any)[0]
	values := axis["values"].([]any)
	// Distinct matrix IDs yield two cells with the same three-Guest allocation.
	repeat := map[string]any{"value_id": "second", "component_key": "runner", "kind": "browser",
		"browser": values[0].(map[string]any)["browser"]}
	axis["values"], matrix["max_cells"] = append(values, repeat), 2
	plan := requestJSON(t, server, "POST", "/api/v1/test-plans", token, "dag-budget", 0, map[string]any{
		"project_id": project, "name": "Capacity control", "spec": spec}, 201)
	callMCP(t, ctx, client, "test_matrix_preview", map[string]any{"project_id": project, "test_plan_id": plan["test_plan_id"],
		"test_plan_revision_id": plan["test_plan_revision_id"], "project_revision_manifest_id": revision,
		"expected_version": 1, "idempotency_key": "dag-budget"}, "error", "MATRIX_TOO_LARGE")
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM test_service_bindings WHERE project_id=$1`, project).Scan(&count); err != nil || count != 0 {
		t.Fatalf("over-capacity preview allocated private routes: %d, %v", count, err)
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM runtime_sandboxes WHERE project_id=$1 AND parent_test_operation_id IS NOT NULL`, project).
		Scan(&count); err != nil || count != 0 {
		t.Fatalf("over-capacity preview allocated Guests: %d, %v", count, err)
	}
	t.Log("two parallel cells exceeded the fixed Host Agent slot budget before runtime allocation")
}

func assertDAGArtifacts(t *testing.T, ctx context.Context, server *testServer, client *mcp.ClientSession, token, outside, project, run, code string, expectedScreenshots int) {
	t.Helper()
	base := "/api/v1/test-runs/" + run + "/artifacts"
	page := requestJSON(t, server, "GET", base+"?project_id="+project, token, "", 0, nil, 200)
	screenshots := make(map[string]bool)
	failedDependency := false
	for _, raw := range page["items"].([]any) {
		item := raw.(map[string]any)
		path := base + "/" + item["artifact_id"].(string)
		response := rawRequest(t, server, "GET", path, token, nil, 200)
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(body)) != item["sha256"] {
			t.Fatalf("DAG artifact digest mismatch: %v", err)
		}
		if item["kind"] == "screenshot" {
			attempt := item["attempt_id"].(string)
			if screenshots[attempt] {
				t.Fatalf("run %s repeated the attempt screenshot %s", run, attempt)
			}
			screenshots[attempt] = true
			rawRequest(t, server, "GET", path, outside, nil, 404).Body.Close()
			res, err := client.ReadResource(ctx, &mcp.ReadResourceParams{URI: item["resource_uri"].(string)})
			if err != nil || len(res.Contents) != 1 || string(res.Contents[0].Blob) != string(body) {
				t.Fatalf("DAG screenshot bytes differ between REST and MCP: %v", err)
			}
			t.Logf("run=%s attempt=%s screenshot_bytes=%d sha256=%v", run, attempt, len(body), item["sha256"])
		} else if code == "APP_READINESS_FAILED" {
			var proof map[string]any
			if json.Unmarshal(body, &proof) == nil && proof["component_key"] == "origin" && proof["error_code"] == code {
				failedDependency = true
			}
		}
	}
	if len(screenshots) != expectedScreenshots || code == "APP_READINESS_FAILED" && !failedDependency {
		t.Fatalf("Run %s expected %d screenshots and evidence for %s, got %d and dependency_failure=%v", run,
			expectedScreenshots, code, len(screenshots), failedDependency)
	}
}

func dagRuntimeBinding(t *testing.T, ctx context.Context, assets, state, kind, rootAsset, markerAsset string, slots, memory int) platform.RuntimeBinding {
	t.Helper()
	asset := func(name string) runtime.NativeAsset {
		t.Helper()
		path := filepath.Join(assets, name)
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		hash := sha256.New()
		if _, err := io.Copy(hash, file); err != nil {
			t.Fatal(err)
		}
		return runtime.NativeAsset{Path: path, SHA256: fmt.Sprintf("%x", hash.Sum(nil))}
	}
	root, err := os.MkdirTemp(state, "dag-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	native, err := runtime.NewNativeBrowserFixture(ctx, runtime.NativeConfig{Root: root, Firecracker: asset("firecracker"),
		Kernel: asset("vmlinux"), RootFS: asset(rootAsset), Scratch: asset("work.ext4"), MarkerSHA256: asset(markerAsset).SHA256,
		MaxVMs: slots, MaxCPUCount: 1, MaxMemoryMB: memory, PrivateTestPorts: true})
	if err != nil {
		t.Fatal(err)
	}
	monitor, stopMonitor := context.WithCancel(ctx)
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		seen := map[string]bool{}
		for {
			select {
			case <-monitor.Done():
				return
			case <-ticker.C:
				for _, message := range runtime.NativeBrowserFixtureBootFailures(native) {
					if !seen[message] {
						t.Logf("%s image: %s", kind, message)
						seen[message] = true
					}
				}
			}
		}
	}()
	t.Cleanup(func() { stopMonitor(); <-monitorDone })
	t.Cleanup(func() {
		left, err := os.ReadDir(filepath.Join(root, "vms"))
		if err != nil || len(left) != 0 {
			t.Errorf("%s Native VMMs remain after TestRun: %v (%v)", kind, left, err)
		}
		stop, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := native.Close(stop); err != nil {
			t.Error(err)
		}
	})
	hostCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	socket := filepath.Join(root, "native.sock")
	go func() { done <- native.ServeHost(hostCtx, socket, os.Getuid(), os.Getgid()) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	var provider *runtime.NativeClient
	var info runtime.NativeDescription
	ready, stopReady := context.WithTimeout(ctx, 4*time.Second)
	defer stopReady()
	waitMatrixCondition(t, ready, func() bool {
		provider, info, err = runtime.ConnectNativeBrowserFixture(ready, socket)
		return err == nil
	})
	return platform.RuntimeBinding{InstanceID: "dag-native-" + kind, TemplateRevisionID: "dag-image-" + kind, BuildRef: info.BuildRef,
		BuildMarkerSHA256: info.MarkerSHA256, Provider: provider, NativePlaywrightPolicy: matrixPolicy,
		CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: "sha256:" + info.KernelSHA256,
			RootFSDigest: "sha256:" + info.RootFSSHA256, GuestAgentDigest: "sha256:" + asset("guest-agent").SHA256,
			FirecrackerVersion: runtime.NativeFirecrackerVersion}}
}

func probeAndPinDAGImage(t *testing.T, ctx context.Context, server *testServer, token, project string, binding platform.RuntimeBinding, memory int) string {
	t.Helper()
	name := binding.InstanceID
	op := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, name+"-inspection-box", 0, map[string]any{
		"project_id": project, "template_id": binding.TemplateRevisionID, "vcpu": 1, "memory_mb": memory}, 202)
	waitMatrixOperation(t, ctx, server, token, op)
	sandbox := "/api/v1/sandboxes/" + op["resource_id"].(string)
	waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "POST", sandbox+"/image-probe", token, name+"-inspection", 0, map[string]any{}, 202))
	waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "DELETE", sandbox, token, name+"-inspection-stop", 0, map[string]any{}, 202))
	profile := requestJSON(t, server, "POST", "/api/v1/environment-profiles", token, name+"-profile", 0, map[string]any{
		"name": name, "spec": map[string]any{"selection": map[string]any{"mode": "pinned_template", "template_revision_id": binding.TemplateRevisionID},
			"runtime_instance_ids": []string{binding.InstanceID}, "platform": map[string]any{"os": "linux", "architecture": "amd64"},
			"tool_requirements": []any{}, "required_capabilities": []string{"process_exec"}, "secret_refs": []string{},
			"resource_limits": map[string]int{"vcpu": 1, "memory_mb": memory}, "working_directory": ".",
			"package_install_policy": "allow_declared", "fallback_policy": "none"}}, 201)
	return profile["profile_id"].(string)
}

func dagTestSpec(source, revision, target, browserProfile, serviceProfile, dependency string, probeWait, engines int) map[string]any {
	scope := map[string]any{"kind": "project"}
	env := func(profile string) map[string]any { return map[string]any{"mode": "profile", "profile_id": profile} }
	command := func(args ...string) map[string]any {
		return map[string]any{"executable": "/usr/bin/node", "args": args, "working_dir": "/workspace", "timeout_seconds": 120}
	}
	browsers := make([]any, 0, engines)
	for _, locked := range matrixBrowsers[:engines] {
		browser := map[string]any{"engine": locked.engine, "brand": locked.brand, "version": locked.version, "os": map[string]any{"family": "linux", "architecture": "amd64"}}
		browsers = append(browsers, map[string]any{"value_id": locked.engine, "component_key": "runner", "kind": "browser", "browser": browser})
	}
	return map[string]any{
		"suite":     map[string]any{"kind": "project_source", "source_id": source, "project_revision_manifest_id": revision, "path": "."},
		"target_id": target, "expected_target_version": 1, "parallelism_limit": 1, "timeout_seconds": 160 + 40*(engines-1), "fail_fast": false,
		"environments": []map[string]any{
			{"component_key": "runner", "role": "test_runner", "scope": scope, "environment_request": env(browserProfile),
				"depends_on": []string{"app"}, "test_command": command("/opt/runisle-browser/run.cjs", "/workspace/suite/suite.cjs"),
				"target_binding": map[string]any{"env_name": "APP_ORIGIN", "value_kind": "base_url"}},
			{"component_key": "app", "role": "app_under_test", "scope": scope, "environment_request": env(serviceProfile),
				"depends_on": []string{"origin"}, "expose_ports": []int{3197}, "start_command": command("/workspace/suite/app.cjs"),
				"service_bindings": []any{map[string]any{"env_name": "DEPENDENCY_URL", "component_key": "origin", "port": 4197, "scheme": "http",
					"value_kind": "uri", "path": "/value"}}},
			{"component_key": "origin", "role": "dependency", "scope": scope, "environment_request": env(serviceProfile),
				"depends_on": []string{}, "expose_ports": []int{4197}, "start_command": command("/workspace/suite/" + dependency),
				"readiness_probe": map[string]any{"kind": "http", "port": 4197, "path": "/value", "timeout_seconds": probeWait}},
		},
		"browser_execution": map[string]any{"location": "local", "framework": "playwright", "protocol": "playwright", "browser": browsers[0].(map[string]any)["browser"]},
		"matrix": map[string]any{"axes": []map[string]any{{"axis_id": "browser", "values": browsers}},
			"exclude": []any{}, "optional_combinations": []any{}, "max_cells": engines},
		"test_data_isolation": map[string]any{"mode": "per_attempt_namespace"},
		"artifact_policy":     map[string]any{"collect_on": "always", "kinds": []string{"environment_proof", "screenshot"}, "retention_seconds": 3600, "redact_secrets": true},
	}
}

func assertDAGReclaimed(t *testing.T, ctx context.Context, db *pgx.Conn, run string, attempt map[string]any, all map[string]bool) {
	t.Helper()
	workspaces := attempt["component_workspaces"].([]any)
	if len(workspaces) != 3 || len(attempt["checkpoint_ids"].([]any)) != 3 || attempt["cleanup"].(map[string]any)["state"] != "completed" {
		t.Fatalf("Run %s did not retain three workspaces and cleanup evidence: %v", run, attempt)
	}
	for _, raw := range workspaces {
		work := raw.(map[string]any)
		id, sandbox := work["workspace_id"].(string), work["sandbox_id"].(string)
		if all[id] {
			t.Fatalf("Run %s component %v reused a writable workspace", run, work["component_key"])
		}
		all[id] = true
		var state string
		var released bool
		err := db.QueryRow(ctx, `SELECT b.state,w.writer_lease_id IS NULL FROM runtime_sandboxes b
			JOIN workspaces w ON (w.tenant_id,w.id)=(b.tenant_id,b.workspace_id) WHERE b.id=$1 AND w.id=$2`, sandbox, id).Scan(&state, &released)
		if err != nil || state != "DELETED" || !released {
			t.Fatalf("Run %s component %v cleanup did not release the Guest and lease: %s %v %v", run, work["component_key"], state, released, err)
		}
	}
	var routes, closed int
	err := db.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE state='closed') FROM test_service_bindings WHERE run_id=$1 AND attempt_id=$2`,
		run, attempt["attempt_id"]).Scan(&routes, &closed)
	if err != nil || routes != 2 || closed != 2 {
		t.Fatalf("Run %s retained private routes: total=%d, closed=%d (%v)", run, routes, closed, err)
	}
	t.Logf("run=%s component_workspaces=%d private_routes_closed=%d", run, len(workspaces), closed)
}

func assertDAGImageEvidence(t *testing.T, attempt map[string]any, browser, services platform.RuntimeBinding) (string, string) {
	t.Helper()
	observed := attempt["observed_components"].([]any)
	if len(observed) != 3 || attempt["coverage"].(map[string]any)["complete"] != true {
		t.Fatalf("Native run did not verify all three component images and coverage: %v", attempt)
	}
	for _, raw := range observed {
		item := raw.(map[string]any)
		expected := services
		if item["component_key"] == "runner" {
			expected = browser
		}
		if item["template_revision_id"] != expected.TemplateRevisionID || item["runtime_instance_id"] != expected.InstanceID ||
			len(item["verification_artifact_ids"].([]any)) == 0 {
			t.Fatalf("Native component did not verify its pinned runtime and image: %v", item)
		}
	}
	browsers := attempt["observed_browsers"].([]any)
	if len(browsers) != 1 || browsers[0].(map[string]any)["location"] != "local" ||
		browsers[0].(map[string]any)["browser_os"].(map[string]any)["family"] != "linux" {
		t.Fatalf("Native runner did not verify a local Linux browser: %v", browsers)
	}
	verified := browsers[0].(map[string]any)
	return verified["engine"].(string), verified["version"].(string)
}
