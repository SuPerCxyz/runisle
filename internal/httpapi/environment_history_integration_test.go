package httpapi

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func TestPostgresEnvironmentHistoryRanksVerifiedBuilds(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for environment history verification")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Environment history", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "history-project", 0, map[string]any{"name": "History"}, 201)
	projectID := project["project_id"].(string)
	projectPath := "/api/v1/projects/" + projectID
	revision := project["project_revision_manifest_id"].(string)
	var sourceID string
	updateSource := func(key string, version int, content string, paths ...string) {
		data := []byte(content)
		ref := object(data)
		upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, key+"-upload", 0,
			map[string]any{"project_id": projectID, "chunks": []platform.ObjectRef{ref}}, 201)
		rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, data, 204).Body.Close()
		var changes []platform.FileChange
		for _, name := range paths {
			changes = append(changes, platform.FileChange{Path: name, File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}})
		}
		source := requestJSON(t, server, "POST", projectPath+"/sync", token, key, version, platform.SyncSource{SourceID: sourceID,
			SourceType: "directory", Name: "Source", MountPath: "src", BaseRevisionID: &revision, Changes: changes}, 201)
		sourceID, revision = source["source_id"].(string), source["project_revision_manifest_id"].(string)
	}
	updateSource("initial", 1, "module example.invalid/history\n\ngo 1.26\n", "api/go.mod", "api-old/go.mod")
	intent := func(path, task string) platform.EnvironmentContext {
		return platform.EnvironmentContext{Scope: platform.EnvironmentScope{Kind: "path", SourceID: sourceID, Path: path}, TaskKind: task, Role: "workspace"}
	}
	resolve := func(key, pid, rev string, context platform.EnvironmentContext, template string) map[string]any {
		input := map[string]any{"project_id": pid, "project_revision_manifest_id": rev, "environment_context": context}
		if template != "" {
			input["template_id"] = template
		}
		return requestJSON(t, server, "POST", "/api/v1/environments/resolve", token, key, 0, input, 200)
	}
	launch := func(key string, fields map[string]any) string {
		fields["project_id"] = projectID
		operation := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, key, 0, fields, 202)
		requireRuntimeOperation(t, server, token, operation)
		return operation["resource_id"].(string)
	}
	stop := runFixtureWorker(ctx, server.Service)
	t.Cleanup(stop)
	var boxes []string
	register := func(template string) string {
		fixture := &providerFixture{sandboxes: make(map[string]string), probeGoVersion: "1.26.8", fixedCompute: true, computeCPU: 2, computeMemory: 768}
		remote := httptest.NewServer(http.HandlerFunc(fixture.serve))
		t.Cleanup(remote.Close)
		provider, err := runtime.NewE2B(runtime.E2BConfig{APIOrigin: remote.URL, ProxyOrigin: remote.URL, APIKey: "fixture-api", GuestUser: "agent", TeamID: testE2BTeamID})
		if err != nil {
			t.Fatal(err)
		}
		if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "instance-" + template, Provider: provider,
			TemplateRevisionID: template, BuildRef: testBuildRef, BuildMarkerSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(testBuildMarker)))}); err != nil {
			t.Fatal(err)
		}
		box := launch("probe-box-"+template, map[string]any{"template_id": template})
		boxes = append(boxes, box)
		operation := requestJSON(t, server, "POST", "/api/v1/sandboxes/"+box+"/image-probe", token, "probe-"+template, 0, map[string]any{}, 202)
		requireRuntimeOperation(t, server, token, operation)
		return box
	}
	first := register("history-a")
	debug := intent("api", "debug")
	build := intent("api", "build")
	auto := resolve("first-auto", projectID, revision, debug, "")["plan"].(map[string]any)
	firstBuild := resolve("build-auto", projectID, revision, build, "")["plan"].(map[string]any)
	liveMCP := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	lockInput := func(rev string, context platform.EnvironmentContext, planID any) map[string]any {
		return map[string]any{"project_id": projectID, "project_revision_manifest_id": rev, "environment_context": context,
			"environment_request": map[string]any{"mode": "locked_plan", "plan_id": planID}}
	}
	arguments := lockInput(revision, build, firstBuild["plan_id"])
	arguments["idempotency_key"] = "lock-build"
	locked := callMCP(t, ctx, liveMCP, "environment_resolve", arguments, "ok", "")["plan"].(map[string]any)
	if firstBuild["selection_origin"] != "automatic" || locked["selection_origin"] != "locked_plan" || locked["plan_id"] == firstBuild["plan_id"] {
		t.Fatalf("an explicit lock did not derive a separately identified locked plan: %v", locked)
	}
	for _, field := range []string{"artifact", "template_revision_id", "runtime_instance_id", "selected_tools", "dependency_fingerprint", "project_revision_manifest_id", "revalidate_after"} {
		if !reflect.DeepEqual(locked[field], firstBuild[field]) {
			t.Fatalf("an explicit lock modified the fixed input %s", field)
		}
	}
	same := requestJSON(t, server, "POST", "/api/v1/environments/resolve", token, "lock-build", 0,
		lockInput(revision, build, firstBuild["plan_id"]), 200)
	if !reflect.DeepEqual(same["plan"], locked) {
		t.Fatal("replaying the explicit lock over REST returned different provenance")
	}
	again := requestJSON(t, server, "POST", "/api/v1/environments/resolve", token, "reuse-locked-build", 0,
		lockInput(revision, build, locked["plan_id"]), 200)
	if !reflect.DeepEqual(again["plan"], locked) {
		t.Fatal("an existing explicit lock with the same context did not reuse its immutable plan")
	}
	original := requestJSON(t, server, "GET", "/api/v1/environments/plans/"+firstBuild["plan_id"].(string), token, "", 0, nil, 200)
	if !reflect.DeepEqual(original, firstBuild) {
		t.Fatal("locking a plan rewrote the original automatic plan")
	}
	boxes = append(boxes, launch("locked-run", map[string]any{"plan_id": locked["plan_id"]}))
	initial := launch("first-run", map[string]any{"plan_id": auto["plan_id"]})
	boxes = append(boxes, initial)
	if launch("first-run", map[string]any{"plan_id": auto["plan_id"]}) != initial {
		t.Fatal("replaying the launch created a different sandbox")
	}
	register("history-b")
	temporary := resolve("explicit-template", projectID, revision, debug, "history-b")["plan"].(map[string]any)
	boxes = append(boxes, launch("override-run", map[string]any{"plan_id": temporary["plan_id"]}))

	mcp := liveMCP
	rawRequest(t, server, "POST", projectPath+"/environment-history", token, []byte(`{"success":true}`), 404).Body.Close()
	history := callMCP(t, ctx, mcp, "project_environment_history", map[string]any{"project_id": projectID}, "ok", "")
	if len(history["items"].([]any)) != 6 {
		t.Fatalf("a replay or client write added an environment history record: %v", history)
	}
	result := callMCP(t, ctx, mcp, "environment_resolve", map[string]any{"project_id": projectID, "project_revision_manifest_id": revision,
		"environment_context": debug, "idempotency_key": "resolve-from-history"}, "ok", "")
	plan := result["plan"].(map[string]any)
	if plan["plan_id"] == auto["plan_id"] || plan["selection_origin"] != "automatic" || plan["template_revision_id"] != "history-a" {
		t.Fatalf("history did not select the verified automatic build for a new plan: %v", result)
	}
	opening := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "new-session", 0, map[string]any{"explicit_project_id": projectID,
		"resume_mode": "new_from_saved_revision", "baseline": map[string]string{"project_revision_manifest_id": revision}, "environment_context": debug}, 200)
	why := opening["environment_resolution"].(map[string]any)["reasons"].([]any)[0].(string)
	if opening["template_revision_id"] != "history-a" || !strings.Contains(why, "most recently verified") {
		t.Fatalf("a new session did not explain its recovered environment: %v", opening)
	}
	addBinding := func(template string, version int) (string, string) {
		profile := requestJSON(t, server, "POST", "/api/v1/environment-profiles", token, "pinned-"+template, 0,
			map[string]any{"name": "Pinned " + template, "spec": map[string]any{
				"selection":            map[string]any{"mode": "pinned_template", "template_revision_id": template},
				"runtime_instance_ids": []string{"instance-" + template}, "platform": map[string]any{"os": "linux", "architecture": "amd64"},
				"tool_requirements": []any{}, "required_capabilities": []any{}, "secret_refs": []any{},
				"resource_limits": map[string]int{"vcpu": 2, "memory_mb": 768}, "package_install_policy": "allow_declared",
				"fallback_policy": "none", "working_directory": ".",
			}}, 201)
		binding := callMCP(t, ctx, mcp, "project_environment_bind", map[string]any{"project_id": projectID, "scope": debug.Scope,
			"task_kind": debug.TaskKind, "role": debug.Role, "profile_id": profile["profile_id"], "profile_revision_id": profile["profile_revision_id"],
			"policy":           map[string]any{"selection": "pinned_revision", "fallback": "none", "revalidate_on_dependency_change": true},
			"expected_version": version, "idempotency_key": "binding-" + template}, "ok", "")
		return profile["profile_id"].(string), binding["binding_id"].(string)
	}
	archiveProfile := func(profile string) {
		requestJSON(t, server, "POST", "/api/v1/environment-profiles/"+profile+"/archive", token, "archive-"+profile, 1,
			map[string]any{"reason": "Profile lifecycle verification"}, 200)
	}
	profile, binding := addBinding("history-b", 0)
	bound := resolve("binding-first", projectID, revision, debug, "")["plan"].(map[string]any)
	if bound["selection_origin"] != "binding" || bound["template_revision_id"] != "history-b" {
		t.Fatalf("history overrode an active binding: %v", bound)
	}
	boxes = append(boxes, launch("binding-run", map[string]any{"plan_id": bound["plan_id"]}))
	secondProfile, secondBinding := addBinding("history-a", 1)
	bindingsBefore := requestJSON(t, server, "GET", projectPath+"/environment-bindings", token, "", 0, nil, 200)
	assertStatus := func(result map[string]any, expected string) {
		t.Helper()
		status := result["environment_resolution"].(map[string]any)["status"]
		if result["plan"] != nil || status != expected {
			t.Fatalf("wanted %s, got %v", expected, result)
		}
	}
	assertStatus(resolve("equal-bindings", projectID, revision, debug, ""), "needs_selection")
	assertStatus(resolve("path-boundary", projectID, revision, intent("api-old", "debug"), ""), "needs_selection")
	assertStatus(resolve("task-boundary", projectID, revision, build, ""), "needs_selection")
	bindingsAfter := requestJSON(t, server, "GET", projectPath+"/environment-bindings", token, "", 0, nil, 200)
	if bindingsBefore["bindings_version"] != bindingsAfter["bindings_version"] || len(bindingsAfter["items"].([]any)) != 2 {
		t.Fatal("resolving equal bindings modified the default configuration")
	}
	archiveProfile(secondProfile)
	updateSource("ordinary-change", 2, "package fixture\n", "api/source.go")
	newPlan := resolve("ordinary-change-plan", projectID, revision, debug, "")["plan"].(map[string]any)
	if newPlan["project_revision_manifest_id"] != revision || newPlan["profile_revision_id"] != bound["profile_revision_id"] ||
		newPlan["dependency_fingerprint"] != bound["dependency_fingerprint"] || newPlan["plan_id"] == bound["plan_id"] {
		t.Fatalf("ordinary source changes did not preserve the bound environment on a new plan: %v", newPlan)
	}
	preChangeRevision := revision
	updateSource("dependency-change", 3, "module example.invalid/history\n\ngo 1.26\n// changed tool configuration\n", "api/go.mod")
	assertStatus(resolve("binding-inputs-changed", projectID, revision, debug, ""), "needs_revalidation")
	assertStatus(requestJSON(t, server, "POST", "/api/v1/environments/resolve", token, "lock-changed-inputs", 0,
		lockInput(revision, build, locked["plan_id"]), 200), "needs_revalidation")
	archiveProfile(profile)
	assertStatus(resolve("archived-binding", projectID, preChangeRevision, debug, ""), "blocked")
	history = callMCP(t, ctx, mcp, "project_environment_history", map[string]any{"project_id": projectID}, "ok", "")
	if len(history["items"].([]any)) != 8 {
		t.Fatal("archiving a profile removed the authorized history")
	}
	for _, id := range []string{binding, secondBinding} {
		callMCP(t, ctx, mcp, "project_environment_unbind", map[string]any{"project_id": projectID, "binding_id": id,
			"expected_version": 1, "idempotency_key": "remove-" + id}, "ok", "")
	}
	assertStatus(resolve("changed-dependencies", projectID, revision, debug, ""), "needs_selection")
	operation := requestJSON(t, server, "POST", "/api/v1/sandboxes/"+first+"/image-probe", token, "updated-probe", 0, map[string]any{}, 202)
	requireRuntimeOperation(t, server, token, operation)
	assertStatus(resolve("new-probe", projectID, auto["project_revision_manifest_id"].(string), debug, ""), "needs_selection")
	assertStatus(requestJSON(t, server, "POST", "/api/v1/environments/resolve", token, "lock-invalidated-by-probe", 0,
		lockInput(firstBuild["project_revision_manifest_id"].(string), build, locked["plan_id"]), 200), "needs_revalidation")
	for _, box := range boxes {
		operation := requestJSON(t, server, "POST", "/api/v1/sandboxes/"+box+"/kill", token, "cleanup-"+box, 0, map[string]any{}, 202)
		requireRuntimeOperation(t, server, token, operation)
	}
}
