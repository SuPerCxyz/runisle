package httpapi

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

// A valid V3 dependency graph remains readable and is never dispatched,
// including when execution is allowed for other, independent cells.
func TestPostgresRetiredBrowserTopology(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires dedicated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Retired routes", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	binding := fixtureMatrixBinding()
	binding.TenantID, binding.Provider, binding.NativePlaywrightPolicy = owner.TenantID, newMatrixGuest(t), matrixPolicy
	if err := server.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	project, source, revision := prepareNativeFixtureSource(t, server, token, []string{"app.cjs", "dependency.cjs", "suite.cjs"}, []string{matrixApp, matrixApp + "\n", matrixFail})
	target := requestJSON(t, server, "POST", "/api/v1/test-targets", token, "old-target", 0, schema{"project_id": project, "name": "Prior application", "spec": schema{
		"kind": "sandbox_service", "service_component_key": "app", "allowed_origins": []string{"http://127.0.0.1:3197"}, "credential_secret_refs": []string{},
		"health_path": "/health", "network_policy_id": matrixPolicy}}, 201)
	spec := retiredDAGTestSpec(source, revision, target["target_id"].(string), "", "", "dependency.cjs", 15, 1)
	plan := requestJSON(t, server, "POST", "/api/v1/test-plans", token, "old-plan", 0, schema{"project_id": project, "name": "Retired topology", "spec": spec}, 201)
	for index, policy := range []string{"require_all_supported", "run_supported_and_report_blocked"} {
		protocol := mcpapi.ModernProtocol
		if index == 1 {
			protocol = mcpapi.LegacyProtocol
		}
		client := connectMCP(t, ctx, mcpHTTP(server, token), protocol)
		fixed := callMCP(t, ctx, client, "test_matrix_preview", schema{"project_id": project, "test_plan_id": plan["test_plan_id"], "test_plan_revision_id": plan["test_plan_revision_id"],
			"project_revision_manifest_id": revision, "expected_version": 1, "idempotency_key": policy + "-preview"}, "ok", "")
		cell := fixed["cells"].([]any)[0].(schema)
		if fixed["required_unsupported"] != float64(1) || cell["target_route"] != nil || cell["capability_status"] != "unsupported" ||
			!strings.Contains(cell["reasons"].([]any)[0].(string), "Cross-VM") {
			t.Fatal("retired plan received a route or lost the reason for denial")
		}
		args := schema{"project_id": project, "preview_id": fixed["preview_id"], "expected_preview_sha256": fixed["preview_sha256"], "execution_policy": policy}
		var run schema
		if index == 0 {
			run = requestJSON(t, server, "POST", "/api/v1/test-runs", token, policy+"-start", 1, args, 200)
		} else {
			args["expected_version"], args["idempotency_key"] = 1, policy+"-start"
			run = callMCP(t, ctx, client, "test_run_start", args, "ok", "")
		}
		id := run["test_run_id"].(string)
		check := requestJSON(t, server, "GET", "/api/v1/test-runs/"+id+"?project_id="+project, token, "", 0, nil, 200)
		job := check["jobs"].([]any)[0].(schema)
		if run["state"] != "blocked" || check["outcome"] != "blocked" || job["error_code"] != "UNSUPPORTED_CAPABILITY" || len(job["attempts"].([]any)) != 0 {
			t.Fatal("blocked run changed state or dispatched work")
		}
		if receipt := requestJSON(t, server, "POST", "/api/v1/test-runs/"+id+"/retry-previews", token, policy+"-retry", int(check["version"].(float64)), nil, 409); receipt["code"] != "INVALID_STATE" {
			t.Fatal("retired route became retryable")
		}
	}
	stored := requestJSON(t, server, "GET", "/api/v1/test-plans/"+plan["test_plan_id"].(string)+"?project_id="+project, token, "", 0, nil, 200)
	if len(stored["spec"].(schema)["environments"].([]any)) != 3 {
		t.Fatal("historical graph was rewritten")
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	var clean bool
	err = db.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM runtime_sandboxes WHERE tenant_id=$1 AND project_id=$2)
		AND NOT EXISTS(SELECT 1 FROM test_service_bindings WHERE tenant_id=$1 AND project_id=$2)
		AND NOT EXISTS(SELECT 1 FROM operations WHERE tenant_id=$1 AND project_id=$2 AND (kind='test.run' OR parent_test_operation_id IS NOT NULL))
		AND NOT EXISTS(SELECT 1 FROM workspaces WHERE tenant_id=$1 AND project_id=$2)`, owner.TenantID, project).Scan(&clean)
	if err != nil || !clean {
		t.Fatalf("blocked graph allocated resources: %v", err)
	}
}

func retiredDAGTestSpec(source, revision, target, browserProfile, serviceProfile, dependency string, probeWait, engines int) map[string]any {
	scope := map[string]any{"kind": "project"}
	env := func(profile string) map[string]any {
		if profile == "" {
			return map[string]any{"mode": "auto"}
		}
		return map[string]any{"mode": "profile", "profile_id": profile}
	}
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
