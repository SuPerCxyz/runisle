//go:build linux && amd64 && runisle_browser_fixture

package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestNativeBrowserCapturesKVM(t *testing.T) {
	dsn, assets, state := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_ASSETS"), os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_STATE")
	if dsn == "" || assets == "" || state == "" {
		t.Skip("run scripts/test-native-playwright.sh captures")
	}
	ctx, stop := context.WithTimeout(t.Context(), 7*time.Minute)
	defer stop()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Browser capture", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Other tenant", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	binding := dagRuntimeBinding(t, ctx, assets, state, "capture", "root.ext4", "marker", 1, 1024)
	binding.TenantID = owner.TenantID
	if err := server.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	const secret = "credential-fixture-123456"
	passing := `module.exports = async ({page, assert}) => {
		await page.evaluate(() => { console.log('browser-save-start'); console.warn('browser-save-warning'); });
		await page.getByRole('button', {name: 'Save'}).click();
		assert.equal(await page.locator('output').textContent(), 'saved');
	};`
	failing := `module.exports = async ({page, assert, baseURL}) => {
		await page.context().setExtraHTTPHeaders({ Authorization: 'Basic ` + secret + `', 'X-Test-Session': '` + secret + `' });
		await page.context().addCookies([{ name: 'fixture-session', value: '` + secret + `', url: baseURL }]);
		await page.goto(baseURL + '/?fixture=` + secret + `');
		await page.evaluate(() => { console.log('browser-save-start'); console.warn('password=` + secret + `'); console.warn('Cookie: first=1; second=` + secret + `'); console.log('https://example.test/?q=` + secret + `'); });
		await page.getByRole('button', {name: 'Save'}).click();
		assert.equal(await page.locator('output').textContent(), 'not saved');
	};`
	project, source, revision := prepareNativeFixtureSource(t, server, token,
		[]string{"app.cjs", "passing.cjs", "failing.cjs"}, []string{matrixApp, passing, failing})
	probeVM := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "capture-probe-vm", 0,
		map[string]any{"project_id": project, "template_id": binding.TemplateRevisionID, "vcpu": 1, "memory_mb": 1024}, 202)
	waitMatrixOperation(t, ctx, server, token, probeVM)
	vm := "/api/v1/sandboxes/" + probeVM["resource_id"].(string)
	waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "POST", vm+"/image-probe", token, "capture-probe", 0, map[string]any{}, 202))
	waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "DELETE", vm, token, "capture-probe-remove", 0, map[string]any{}, 202))
	target := requestJSON(t, server, "POST", "/api/v1/test-targets", token, "capture-target", 0, map[string]any{
		"project_id": project, "name": "Browser capture target", "spec": map[string]any{"kind": "sandbox_service", "service_component_key": "runner",
			"allowed_origins": []string{"http://127.0.0.1:3197"}, "credential_secret_refs": []string{}, "health_path": "/health", "network_policy_id": matrixPolicy},
	}, 201)
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	for _, scenario := range []struct {
		name, suite, collect, outcome string
		kinds, browser                int
	}{{"capture", "passing.cjs", "always", "all_passed", 4, 0}, {"skip-success", "passing.cjs", "failure", "all_passed", 0, 0},
		{"capture-failure", "failing.cjs", "failure", "failed", 4, 0},
		{"firefox-failure", "failing.cjs", "failure", "failed", 4, 1},
		{"webkit-failure", "failing.cjs", "failure", "failed", 4, 2}} {
		t.Run(scenario.name, func(t *testing.T) {
			// The previous runner has exited, but the latest heartbeat can
			// still reserve the only slot. Reprobe through the operator API.
			host := "/api/v1/hosts/" + binding.InstanceID
			prior := requestJSON(t, server, "GET", host, token, "", 0, nil, 200)
			current := requestJSON(t, server, "POST", host+"/probe", token, scenario.name+"-host", 0, map[string]any{}, 200)
			t.Logf("verified host active guests before=%v after=%v reserved=%v", prior["capacity"].(map[string]any)["active_guests"], current["capacity"].(map[string]any)["active_guests"], current["reserved_guests"])
			if current["capacity"].(map[string]any)["active_guests"] != float64(0) || current["reserved_guests"] != float64(0) {
				t.Fatal("Native host capacity has not been released")
			}
			locked := matrixBrowsers[scenario.browser]
			cmd := func(args ...string) map[string]any {
				return map[string]any{"executable": "/usr/bin/node", "args": args, "working_dir": "/workspace", "timeout_seconds": 40}
			}
			spec := map[string]any{
				"suite":     map[string]any{"kind": "project_source", "source_id": source, "project_revision_manifest_id": revision, "path": "."},
				"target_id": target["target_id"], "expected_target_version": 1, "parallelism_limit": 1, "timeout_seconds": 85, "fail_fast": false,
				"environments": []map[string]any{{"component_key": "runner", "role": "test_runner", "scope": map[string]any{"kind": "project"},
					"environment_request": map[string]any{"mode": "auto"}, "depends_on": []string{}, "expose_ports": []int{3197},
					"start_command": cmd("/workspace/suite/app.cjs"), "test_command": cmd("/opt/runisle-browser/run.cjs", "/workspace/suite/"+scenario.suite)}},
				"browser_execution": map[string]any{"location": "local", "framework": "playwright", "protocol": "playwright",
					"browser": map[string]any{"engine": locked.engine, "brand": locked.brand, "version": locked.version, "os": map[string]any{"family": "linux"}}},
				"matrix":              map[string]any{"axes": []any{}, "exclude": []any{}, "optional_combinations": []any{}, "max_cells": 1},
				"test_data_isolation": map[string]any{"mode": "per_attempt_namespace"},
				"artifact_policy": map[string]any{"collect_on": scenario.collect, "kinds": []string{"stdout", "stderr", "trace", "video"},
					"retention_seconds": 3600, "redact_secrets": true},
			}
			plan := requestJSON(t, server, "POST", "/api/v1/test-plans", token, scenario.name+"-plan", 0,
				map[string]any{"project_id": project, "name": scenario.name, "spec": spec}, 201)
			preview := callMCP(t, ctx, client, "test_matrix_preview", map[string]any{"project_id": project, "test_plan_id": plan["test_plan_id"],
				"test_plan_revision_id": plan["test_plan_revision_id"], "project_revision_manifest_id": revision, "expected_version": 1,
				"idempotency_key": scenario.name + "-preview"}, "ok", "")
			if preview["required_supported"] != float64(1) {
				t.Fatalf("capture capability was not verified: %v", preview["cells"])
			}
			run := requestJSON(t, server, "POST", "/api/v1/test-runs", token, scenario.name+"-start", 1,
				map[string]any{"project_id": project, "preview_id": preview["preview_id"], "expected_preview_sha256": preview["preview_sha256"],
					"execution_policy": "require_all_supported"}, 200)
			runPath := "/api/v1/test-runs/" + run["test_run_id"].(string)
			waitMatrixCondition(t, ctx, func() bool {
				run = requestJSON(t, server, "GET", runPath+"?project_id="+project, token, "", 0, nil, 200)
				return run["state"] == "completed" || run["state"] == "blocked" || run["state"] == "failed"
			})
			jobs := run["jobs"].([]any)
			if run["outcome"] != scenario.outcome {
				t.Fatalf("browser capture outcome=%v jobs=%v", run["outcome"], jobs)
			}
			attempt := jobs[0].(map[string]any)["attempts"].([]any)[0].(map[string]any)
			observed := attempt["observed_browsers"].([]any)[0].(map[string]any)
			if observed["engine"] != locked.engine || observed["brand"] != locked.brand || observed["version"] != locked.version {
				t.Fatal("captured the wrong browser")
			}
			t.Logf("verified engine=%s version=%s", locked.engine, locked.version)
			if attempt["cleanup"].(map[string]any)["state"] != "completed" {
				t.Fatal("the browser capture runner did not release its resources")
			}
			list := requestJSON(t, server, "GET", runPath+"/artifacts?project_id="+project, token, "", 0, nil, 200)
			seen := map[string]bool{}
			for _, raw := range list["items"].([]any) {
				artifact := raw.(map[string]any)
				kind, id := artifact["kind"].(string), artifact["artifact_id"].(string)
				if kind == "environment_proof" {
					continue
				}
				resp := rawRequest(t, server, "GET", runPath+"/artifacts/"+id, token, nil, 200)
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil || artifact["sha256"] != fmt.Sprintf("%x", sha256.Sum256(body)) ||
					resp.Header.Get("Content-Disposition") != "attachment" || resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
					artifact["attempt_id"] != attempt["attempt_id"] || bytes.Contains(body, []byte(secret)) {
					t.Fatalf("unverified or unredacted %s bytes: %v", kind, err)
				}
				switch kind {
				case "stdout":
					if !bytes.Contains(body, []byte("browser-save-start")) {
						t.Fatal("missing browser console event")
					}
				case "stderr":
					text := "browser-save-warning"
					if scenario.outcome == "failed" {
						text = "[REDACTED]"
					}
					if !bytes.Contains(body, []byte(text)) {
						t.Fatal("missing browser diagnostic")
					}
				case "trace":
					archive, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
					if err != nil || len(archive.File) != 1 || archive.File[0].Name != "trace.trace" || artifact["redaction_state"] != "redacted" {
						t.Fatalf("invalid Playwright trace: %v", err)
					}
					events, err := archive.Open("trace.trace")
					if err != nil {
						t.Fatal(err)
					}
					timeline, err := io.ReadAll(events)
					events.Close()
					if err != nil || bytes.Contains(timeline, []byte(secret)) || !bytes.Contains(timeline, []byte(`"method":"click"`)) ||
						!bytes.Contains(timeline, []byte(`"browserName":"`+locked.engine+`"`)) {
						t.Fatal("the saved Playwright trace lost its action timeline or retained a credential")
					}
				case "video":
					if !bytes.HasPrefix(body, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
						t.Fatal("missing browser WebM video")
					}
				default:
					t.Fatalf("unexpected browser capture %s", kind)
				}
				rawRequest(t, server, "GET", runPath+"/artifacts/"+id, outside, nil, 404).Body.Close()
				if !seen[kind] && kind == "trace" {
					result, err := client.ReadResource(ctx, &mcp.ReadResourceParams{URI: artifact["resource_uri"].(string)})
					if err != nil || len(result.Contents) != 1 || !bytes.Equal(result.Contents[0].Blob, body) {
						t.Fatalf("MCP trace download disagrees with REST: %v", err)
					}
				}
				seen[kind] = true
				t.Logf("verified kind=%s bytes=%d sha256=%s", kind, len(body), artifact["sha256"])
			}
			if len(seen) != scenario.kinds {
				t.Fatalf("unexpected captures: %v for %s", seen, strings.Join([]string{scenario.outcome, scenario.collect}, "/"))
			}
		})
	}
}
