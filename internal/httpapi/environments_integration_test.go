package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresEnvironmentDirectoryExecutionAndRevocation(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for environment verification")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Environment", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Another tenant", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &providerFixture{sandboxes: make(map[string]string), probeGoVersion: "1.26.8",
		fixedCompute: true, computeCPU: 2, computeMemory: 768}
	remote := httptest.NewServer(http.HandlerFunc(fixture.serve))
	t.Cleanup(remote.Close)
	if err := configureFixtureE2B(ctx, server.Service, owner.TenantID, remote.URL, "fixture-api"); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	t.Cleanup(stop)
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)

	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "environment-project", 0, map[string]any{"name": "Environment project"}, 201)
	pid := project["project_id"].(string)
	root := "/api/v1/projects/" + pid
	revision := project["project_revision_manifest_id"].(string)
	data := []byte("module example.invalid/fixture\n\ngo 1.26\n")
	ref := object(data)
	upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "module-upload", 0,
		map[string]any{"project_id": pid, "chunks": []platform.ObjectRef{ref}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, data, 204).Body.Close()
	source := requestJSON(t, server, "POST", root+"/sync", token, "module-source", 1, platform.SyncSource{SourceType: "directory",
		Name: "Backend", MountPath: "backend", BaseRevisionID: &revision, Changes: []platform.FileChange{
			{Path: "api/go.mod", File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}},
		}}, 201)
	revision = source["project_revision_manifest_id"].(string)
	scope := map[string]any{"kind": "path", "source_id": source["source_id"], "path": "api"}
	intent := map[string]any{"scope": scope, "task_kind": "develop", "role": "workspace"}
	analysisInput := map[string]any{"project_id": pid, "project_revision_manifest_id": revision, "environment_context": intent}
	mcpAnalysis := callMCP(t, ctx, mcp, "environment_analyze", map[string]any{"project_id": pid, "project_revision_manifest_id": revision, "environment_context": intent, "idempotency_key": "analyze"}, "ok", "")
	analysis := requestJSON(t, server, "POST", "/api/v1/environments/analyze", token, "analyze", 0, analysisInput, 200)
	if mcpAnalysis["analysis_id"] != analysis["analysis_id"] {
		t.Fatal("analysis was recreated across transports")
	}
	requirement := analysis["tool_requirements"].([]any)[0].(map[string]any)
	if requirement["name"] != "go" || requirement["version_constraint"] != ">=1.26" {
		t.Fatal("static analysis did not extract the Go module's constraint")
	}
	wrong := map[string]any{"kind": "path", "source_id": source["source_id"], "path": "api2"}
	requestJSON(t, server, "POST", "/api/v1/environments/analyze", token, "wrong-path", 0, map[string]any{"project_id": pid,
		"project_revision_manifest_id": revision, "environment_context": map[string]any{"scope": wrong, "task_kind": "develop", "role": "workspace"}}, 404)

	registered := requestJSON(t, server, "GET", "/api/v1/image-catalog/template-1", token, "", 0, nil, 200)
	catalog := registered["revisions"].([]any)[0].(map[string]any)
	if catalog["verification_state"] != "unverified" || catalog["verified_at"] != nil ||
		catalog["artifact"].(map[string]any)["build_id"] != strings.Split(testBuildRef, ":")[1] {
		t.Fatal("server configuration claimed a verified image before a Guest probe")
	}
	analyzeResolve := map[string]any{"project_id": pid, "project_revision_manifest_id": revision, "environment_context": intent,
		"analysis_id": analysis["analysis_id"]}
	unverified := requestJSON(t, server, "POST", "/api/v1/environments/resolve", token, "unverified", 0, analyzeResolve, 200)
	if unverified["plan"] != nil || unverified["environment_resolution"].(map[string]any)["status"] != "needs_revalidation" {
		t.Fatal("a plan was generated from configuration alone")
	}
	legacy := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "bootstrap-probe", 0, map[string]any{
		"project_id": pid, "template_id": "template-1"}, 202)
	requireRuntimeOperation(t, server, token, legacy)
	probe := func(key string) string {
		op := requestJSON(t, server, "POST", "/api/v1/sandboxes/"+legacy["resource_id"].(string)+"/image-probe", token, key, 0, map[string]any{}, 202)
		requireRuntimeOperation(t, server, token, op)
		result := requestJSON(t, server, "GET", "/api/v1/image-catalog/template-1", token, "", 0, nil, 200)
		data := result["revisions"].([]any)[0].(map[string]any)
		if data["verification_state"] != "verified" || len(data["measured_tools"].([]any)) == 0 {
			t.Fatal("successful runtime probe did not record measured tools")
		}
		return data["verification_artifact_ids"].([]any)[0].(string)
	}
	evidenceID := probe("probe-v1")
	demand := map[string]any{"explicit_project_id": pid, "resume_mode": "new_from_saved_revision",
		"baseline": map[string]string{"project_revision_manifest_id": revision}, "requested_vcpu": 1,
		"environment_context": intent}
	unsupported := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "incompatible-size", 0, demand, 200)
	if unsupported["operation_id"] != nil || unsupported["sandbox_id"] != nil ||
		unsupported["environment_resolution"].(map[string]any)["status"] != "incompatible" {
		t.Fatalf("an incompatible E2B shape reached dispatch: %v", unsupported)
	}
	requestJSON(t, server, "GET", "/api/v1/environments/evidence/"+evidenceID, token, "", 0, nil, 200)
	requestJSON(t, server, "GET", "/api/v1/environments/evidence/"+evidenceID, outside, "", 0, nil, 404)
	callMCP(t, ctx, mcp, "runtime_provider_get", map[string]any{"runtime_instance_id": "fixture-" + owner.TenantID}, "ok", "")

	spec := map[string]any{"selection": map[string]any{"mode": "pinned_template", "template_revision_id": "template-1"},
		"runtime_instance_ids": []string{"fixture-" + owner.TenantID}, "platform": map[string]any{"os": "linux", "architecture": "amd64"},
		"tool_requirements":     []map[string]any{{"name": "go", "version_constraint": "1.26.8", "required": true, "purpose": "compiler"}},
		"required_capabilities": []string{"process_exec"}, "secret_refs": []string{}, "resource_limits": map[string]int{"vcpu": 2, "memory_mb": 768},
		"package_install_policy": "allow_declared", "fallback_policy": "none", "working_directory": "."}
	mcpProfile := callMCP(t, ctx, mcp, "environment_profile_create", map[string]any{"name": "Backend", "spec": spec, "idempotency_key": "profile"}, "ok", "")
	profile := requestJSON(t, server, "POST", "/api/v1/environment-profiles", token, "profile", 0,
		map[string]any{"name": "Backend", "spec": spec}, 201)
	profilePath := "/api/v1/environment-profiles/" + profile["profile_id"].(string)
	mcpProfile2 := callMCP(t, ctx, mcp, "environment_profile_update", map[string]any{"profile_id": profile["profile_id"], "name": "Backend next", "spec": spec, "expected_version": 1, "idempotency_key": "profile-update"}, "ok", "")
	profile2 := requestJSON(t, server, "PATCH", profilePath, token, "profile-update", 1, map[string]any{"name": "Backend next", "spec": spec}, 200)
	old := requestJSON(t, server, "GET", profilePath+"?profile_revision_id="+profile["profile_revision_id"].(string), token, "", 0, nil, 200)
	mcpOld := callMCP(t, ctx, mcp, "environment_profile_get", map[string]any{"profile_id": profile["profile_id"], "profile_revision_id": profile["profile_revision_id"]}, "ok", "")
	profiles := callMCP(t, ctx, mcp, "environment_profile_list", map[string]any{}, "ok", "")
	if mcpProfile["profile_id"] != profile["profile_id"] || mcpProfile2["profile_revision_id"] != profile2["profile_revision_id"] || mcpOld["name"] != old["name"] || len(profiles["items"].([]any)) != 1 {
		t.Fatal("the pinned profile or its history differs across transports")
	}
	if old["name"] != "Backend" || profile2["profile_revision_id"] == old["profile_revision_id"] {
		t.Fatal("profile update rewrote its historical revision")
	}
	policy := map[string]any{"selection": "pinned_revision", "fallback": "none", "revalidate_on_dependency_change": true}
	binding := callMCP(t, ctx, mcp, "project_environment_bind", map[string]any{"project_id": pid, "scope": scope,
		"task_kind": "develop", "role": "workspace", "profile_id": profile["profile_id"], "profile_revision_id": old["profile_revision_id"],
		"policy": policy, "expected_version": 0, "idempotency_key": "bind"}, "ok", "")
	bindPath := root + "/environment-bindings"
	page := requestJSON(t, server, "GET", bindPath, token, "", 0, nil, 200)
	mcpBindings := callMCP(t, ctx, mcp, "project_environment_list", map[string]any{"project_id": pid}, "ok", "")
	if mcpBindings["bindings_version"] != page["bindings_version"] || len(mcpBindings["items"].([]any)) != 1 {
		t.Fatal("MCP did not report the same active binding")
	}
	if page["bindings_version"] != float64(1) || len(page["items"].([]any)) != 1 {
		t.Fatal("binding collection did not record one persisted CAS mutation")
	}
	stale := requestJSON(t, server, "DELETE", bindPath+"/"+binding["binding_id"].(string), token, "stale-unbind", 2, nil, 409)
	if stale["code"] != "STALE_VERSION" {
		t.Fatal("unbind did not enforce the binding object's version")
	}
	resolved := requestJSON(t, server, "POST", "/api/v1/environments/resolve", token, "resolve", 0, analyzeResolve, 200)
	plan := resolved["plan"].(map[string]any)
	tools := plan["selected_tools"].([]any)
	if plan["profile_revision_id"] != old["profile_revision_id"] || plan["dependency_fingerprint"] != analysis["dependency_fingerprint"] ||
		plan["selection_origin"] != "binding" || len(tools) != 1 || tools[0].(map[string]any)["version"] != "1.26.8" {
		t.Fatal("plan failed to fix the bound profile, dependency evidence and exact Guest installation")
	}
	id := plan["plan_id"].(string)
	callMCP(t, ctx, mcp, "environment_plan_get", map[string]any{"plan_id": id}, "ok", "")
	requestJSON(t, server, "GET", "/api/v1/environments/plans/"+id, outside, "", 0, nil, 404)
	for _, p := range []map[string]any{{"project_id": pid, "plan_id": id, "vcpu": 1}, {"project_id": pid, "plan_id": id, "memory_mb": 256}} {
		result := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, fmt.Sprint("resource-override-", p["vcpu"], p["memory_mb"]), 0, p, 409)
		if result["code"] != "PLAN_STALE" {
			t.Fatal("request changed the plan's compute allocation")
		}
	}
	launch := callMCP(t, ctx, mcp, "sandbox_create", map[string]any{"project_id": pid, "plan_id": id, "idempotency_key": "launch"}, "accepted", "")
	requireRuntimeOperation(t, server, token, launch)
	box := "/api/v1/sandboxes/" + launch["resource_id"].(string)
	ready := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	if ready["tools_ready"] != true || ready["workspace_ready"] != false || ready["build_verified"] != true {
		t.Fatal("plan-backed launch did not independently observe build, tools, and workspace readiness")
	}
	shape := requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
	if shape["vcpu"] != float64(2) || shape["memory_mb"] != float64(768) {
		t.Fatalf("the plan did not preserve observed default compute: %v", shape)
	}
	history := callMCP(t, ctx, mcp, "project_environment_history", map[string]any{"project_id": pid}, "ok", "")
	if len(history["items"].([]any)) != 2 {
		t.Fatal("history must contain a requested and observed attempt")
	}
	badCwd := requestJSON(t, server, "POST", box+"/exec", token, "wrong-cwd", 0, map[string]any{
		"executable": "/usr/local/go/bin/go", "args": []string{"version"}, "working_dir": "/workspace/other", "timeout_seconds": 3,
	}, 409)
	if badCwd["code"] != "GUEST_WORKDIR_MISMATCH" {
		t.Fatal("planned execution ignored the working-directory policy")
	}
	session := callMCP(t, ctx, mcp, "session_open", map[string]any{"explicit_project_id": pid, "idempotency_key": "session",
		"resume_mode": "new_from_saved_revision", "baseline": map[string]string{"revision_id": revision}, "environment_context": intent}, "unavailable", "")
	if session["plan_id"] == nil || session["stage"] != "needs_revalidation" || session["workspace_ready"] != false {
		t.Fatal("session did not retain its resolved environment while workspace materialization is unavailable")
	}
	sid := session["session_id"].(string)
	reopened := callMCP(t, ctx, mcp, "session_open", map[string]any{"session_id": sid, "idempotency_key": "reopen",
		"resume_mode": "continue_workspace", "workspace_id": session["workspace_ids"].([]any)[0]}, "unavailable", "")
	if reopened["environment_context"].(map[string]any)["scope"].(map[string]any)["path"] != "api" || reopened["plan_id"] == nil {
		t.Fatal("a repeated open omitted the persisted environment context")
	}
	fixture.mu.Lock()
	fixture.probeGoVersion = "1.27.0"
	fixture.mu.Unlock()
	mismatch := callMCP(t, ctx, mcp, "sandbox_create", map[string]any{"project_id": pid, "plan_id": id, "idempotency_key": "mismatch"}, "accepted", "")
	waitRuntimeOperation(t, server, token, mismatch, "failed")
	history = callMCP(t, ctx, mcp, "project_environment_history", map[string]any{"project_id": pid}, "ok", "")
	recordedMismatch := false
	for _, item := range history["items"].([]any) {
		event := item.(map[string]any)
		tools := event["observed_tools"].([]any)
		if event["outcome"] == "failed" && len(tools) == 1 && tools[0].(map[string]any)["version"] == "1.27.0" {
			recordedMismatch = true
		}
	}
	if !recordedMismatch {
		t.Fatal("a runtime version mismatch did not retain the observed version")
	}
	if probe("probe-v2") == evidenceID {
		t.Fatal("new build evidence overwrote the previous observation")
	}
	stalePlan := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "stale-plan", 0, map[string]any{"project_id": pid, "plan_id": id}, 409)
	if stalePlan["code"] != "PLAN_STALE" {
		t.Fatal("a plan from different observation evidence remained executable")
	}
	callMCP(t, ctx, mcp, "image_catalog_set_status", map[string]any{"image_id": registered["image_id"], "catalog_status": "quarantined",
		"reason": "revocation test", "expected_version": 1, "idempotency_key": "image-revoke"}, "error", "UNSUPPORTED_CAPABILITY")
	revoked := requestJSON(t, server, "PATCH", "/api/v1/image-catalog/"+registered["image_id"].(string)+"/status", token, "image-revoke", 1,
		map[string]any{"catalog_status": "quarantined", "reason": "revocation test"}, 200)
	if revoked["catalog_status"] != "quarantined" {
		t.Fatal("catalog state did not persist")
	}
	requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "quarantined", 0, map[string]any{"project_id": pid, "template_id": "template-1"}, 409)
	for i, sandboxID := range []any{legacy["resource_id"], launch["resource_id"], mismatch["resource_id"]} {
		op := requestJSON(t, server, "POST", "/api/v1/sandboxes/"+sandboxID.(string)+"/kill", token, fmt.Sprintf("cleanup-%d", i), 0, map[string]any{}, 202)
		requireRuntimeOperation(t, server, token, op)
	}
	callMCP(t, ctx, mcp, "project_environment_unbind", map[string]any{"project_id": pid, "binding_id": binding["binding_id"], "expected_version": 1, "idempotency_key": "remove-binding"}, "ok", "")
	bindings := requestJSON(t, server, "GET", bindPath, token, "", 0, nil, 200)
	if len(bindings["items"].([]any)) != 0 || bindings["bindings_version"] != float64(2) {
		t.Fatal("binding persisted after removal")
	}
	callMCP(t, ctx, mcp, "environment_profile_archive", map[string]any{"profile_id": profile["profile_id"], "expected_version": 2, "idempotency_key": "archive"}, "ok", "")
	if archived := requestJSON(t, server, "GET", profilePath, token, "", 0, nil, 200); archived["state"] != "archived" {
		t.Fatal("MCP did not archive the profile")
	}
	rawImage := map[string]any{"name": "Offline image", "platform": spec["platform"],
		"artifact":              map[string]any{"kind": "oci", "image_ref": "fixture.invalid/example", "image_digest": "sha256:" + strings.Repeat("a", 64)},
		"declared_capabilities": []string{"process_exec"}}
	callMCP(t, ctx, mcp, "image_catalog_register", rawImage, "error", "FEATURE_DISABLED")
	image := requestJSON(t, server, "POST", "/api/v1/image-catalog", token, "image", 0, rawImage, 201)
	fromCatalog := callMCP(t, ctx, mcp, "image_catalog_get", map[string]any{"image_id": image["image_id"]}, "ok", "")
	images := callMCP(t, ctx, mcp, "image_catalog_list", map[string]any{}, "ok", "")
	if fromCatalog["name"] != "Offline image" || len(images["items"].([]any)) != 2 || fromCatalog["revisions"].([]any)[0].(map[string]any)["verification_state"] != "unverified" {
		t.Fatal("image registration lost its identity or claimed verification")
	}
}
