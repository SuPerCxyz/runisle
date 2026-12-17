package httpapi

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresBrowserEnvironmentDiagnostics(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL instance")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Browser diagnostics", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Other project", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	guest := newMatrixGuest(t)
	binding := fixtureMatrixBinding()
	binding.TenantID, binding.Provider, binding.NativePlaywrightPolicy = owner.TenantID, guest, matrixPolicy
	if err := server.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	t.Cleanup(stop)
	project, source, revision := prepareNativeMatrixSource(t, server, token)
	probe := func(key string) {
		t.Helper()
		op := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, key+"-create", 0,
			schema{"project_id": project, "template_id": binding.TemplateRevisionID, "vcpu": 1, "memory_mb": 1024}, 202)
		waitMatrixOperation(t, ctx, server, token, op)
		path := "/api/v1/sandboxes/" + op["resource_id"].(string)
		waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "POST", path+"/image-probe", token, key+"-probe", 0, schema{}, 202))
		waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "DELETE", path, token, key+"-cleanup", 0, schema{}, 202))
	}
	probe("match")
	target := func(key string, spec schema) string {
		t.Helper()
		return requestJSON(t, server, "POST", "/api/v1/test-targets", token, key, 0, schema{"project_id": project, "name": key, "spec": spec}, 201)["target_id"].(string)
	}
	remote := target("remote", schema{"kind": "external_url", "base_url": "https://diagnostic.invalid", "allowed_origins": []string{"https://diagnostic.invalid"},
		"network_policy_id": "synthetic-egress", "ownership_proof_ref": "unconfirmed", "credential_secret_refs": []string{}})
	local := target("local", schema{"kind": "sandbox_service", "allowed_origins": []string{"http://127.0.0.1:3197"},
		"network_policy_id": matrixPolicy, "credential_secret_refs": []string{}, "health_path": "/health", "service_component_key": "runner"})
	editor := requestJSON(t, server, "POST", "/api/v1/users", token, "diagnostics-editor", 0, schema{"name": "Diagnostics", "role": "member"}, 201)["user_id"].(string)
	user := requestJSON(t, server, "POST", "/api/v1/api-keys", token, "diagnostics-access", 0, schema{"name": "Browser tests", "user_id": editor,
		"expires_at": time.Now().UTC().Add(time.Hour)}, 201)["token"].(string)
	changeTestGrant(t, server, token, project, editor, "editor", "grant-editor")
	client := connectMCP(t, ctx, mcpHTTP(server, user), mcpapi.ModernProtocol)
	input := func(name, id string, browser schema) schema {
		t.Helper()
		spec := schema{"selection": schema{"mode": "pinned_template", "template_revision_id": binding.TemplateRevisionID},
			"runtime_instance_ids": []string{binding.InstanceID}, "platform": schema{"os": "linux", "architecture": "amd64"},
			"tool_requirements": []schema{}, "required_capabilities": []string{"process_exec"}, "secret_refs": []string{},
			"resource_limits": schema{"vcpu": 1, "memory_mb": 1024}, "package_install_policy": "allow_declared", "fallback_policy": "none",
			"browser_execution": browser}
		saved := requestJSON(t, server, "POST", "/api/v1/environment-profiles", token, "profile-"+name, 0, schema{"name": name, "spec": spec}, 201)
		return schema{"project_id": project, "project_revision_manifest_id": revision,
			"environment_context": schema{"task_kind": "e2e", "role": "test_runner", "target_id": id, "scope": schema{"kind": "source", "source_id": source}},
			"environment_request": schema{"mode": "profile", "profile_id": saved["profile_id"], "profile_revision_id": saved["profile_revision_id"]}}
	}
	safari := input("Safari", remote, schema{"location": "remote", "protocol": "webdriver", "framework": "webdriver", "provider_id": "no-safari",
		"browser": schema{"engine": "webkit", "brand": "safari", "version": "26.5", "os": schema{"family": "macos"}}})
	chromium := input("Chromium", local, schema{"location": "local", "protocol": "playwright", "framework": "playwright",
		"browser": schema{"engine": "chromium", "brand": "chromium", "version": matrixBrowsers[0].version, "os": schema{"family": "linux"}}})
	const route = "/api/v1/environments/resolve"
	count := func() [4]int {
		t.Helper()
		var result [4]int
		for i, table := range []string{"resolved_environment_plans", "workspaces", "runtime_sandboxes", "test_runs"} {
			if err := db.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE tenant_id=$1", owner.TenantID).Scan(&result[i]); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	verify := func(args schema, key, status, missing string) {
		t.Helper()
		before := count()
		rest := requestJSON(t, server, "POST", route, user, key, 0, args, 200)
		requestJSON(t, server, "POST", route, outside, key, 0, args, 404)
		mcpArgs := schema{}
		for k, v := range args {
			mcpArgs[k] = v
		}
		mcpArgs["idempotency_key"] = key + "-mcp"
		for _, reply := range []schema{rest, callMCP(t, ctx, client, "environment_resolve", mcpArgs, "unavailable", "")} {
			resolution := reply["environment_resolution"].(map[string]any)
			absent := resolution["missing_capabilities"].([]any)
			if reply["plan"] != nil || resolution["selected_plan_id"] != nil || resolution["status"] != status ||
				(missing == "" && len(absent) != 0) || (missing != "" && (len(absent) != 1 || absent[0] != missing)) {
				t.Fatalf("diagnostic %s did not preserve the expected refusal: %v", key, resolution)
			}
			if status == "needs_revalidation" && (resolution["required_action"] != "revalidate" || len(resolution["evidence"].([]any)) != 1) {
				t.Fatal("runner mismatch was not tied to a Guest probe")
			}
		}
		if count() != before {
			t.Fatal("browser diagnostics issued an executable plan or resources")
		}
	}
	verify(safari, "absent-safari", "blocked", "BROWSER_ENDPOINT_NOT_CONFIGURED")
	verify(chromium, "match-needs-matrix", "blocked", "")
	guest.legacyChromium.Store(true)
	probe("mismatch")
	var chrome, webkit bool
	if err := db.QueryRow(ctx, "SELECT details ? 'browser:chromium', details ? 'browser:webkit' FROM environment_image_probes WHERE tenant_id=$1 ORDER BY observed_at DESC,id DESC LIMIT 1", owner.TenantID).Scan(&chrome, &webkit); err != nil || chrome || !webkit {
		t.Fatalf("expected only the incompatible Chromium observation to be rejected: %v", err)
	}
	verify(chromium, "mismatched-runner", "needs_revalidation", "BROWSER_RUNNER_COMPATIBILITY")
	verify(safari, "still-no-safari", "blocked", "BROWSER_ENDPOINT_NOT_CONFIGURED")
	changeTestGrant(t, server, token, project, editor, "", "revoke-editor")
	requestJSON(t, server, "POST", route, user, "mismatched-runner", 0, chromium, 404)
	safari["idempotency_key"] = "absent-safari-mcp"
	callMCP(t, ctx, client, "environment_resolve", safari, "error", "NOT_FOUND")
	t.Log("PE-033 Safari/macOS endpoint absent with Linux WebKit available; PE-034 old Chromium runner rejected; diagnostics dispatched no workload and rechecked ACL")
}
