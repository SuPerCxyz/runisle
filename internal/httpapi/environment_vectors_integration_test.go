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

	"github.com/jackc/pgx/v5"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func TestPostgresEnvironmentSelectionVectors(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Profile evidence", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	type row = map[string]any
	call := func(method, path, key string, body any, status int) row {
		t.Helper()
		return requestJSON(t, server, method, "/api/v1"+path, token, key, 0, body, status)
	}
	p := call("POST", "/projects", "project", row{"name": "Assigned tasks"}, 201)
	pid, version := p["project_id"].(string), 1
	project := "/projects/" + pid
	get := func(suffix string) row { return call("GET", project+suffix, "", nil, 200) }
	revision := p["project_revision_manifest_id"].(string)
	source := ""
	syncLock := func(filename, value string) {
		body := []byte(value)
		ref := object(body)
		key := fmt.Sprintf("source-%d", version)
		upload := call("POST", "/uploads", key+"-upload", row{"project_id": pid, "chunks": []platform.ObjectRef{ref}}, 201)
		rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, body, 204).Body.Close()
		got := requestJSON(t, server, "POST", "/api/v1"+project+"/sync", token, key, version, platform.SyncSource{SourceID: source, SourceType: "directory", Name: "Source", MountPath: "src", BaseRevisionID: &revision, Changes: []platform.FileChange{{Path: filename, File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}}}}, 201)
		source, revision = got["source_id"].(string), got["project_revision_manifest_id"].(string)
		version++
	}
	syncLock("pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	var boxes []string
	launch := func(key string, v row) string {
		v["project_id"] = pid
		op := call("POST", "/sandboxes", key, v, 202)
		requireRuntimeOperation(t, server, token, op)
		id := op["resource_id"].(string)
		boxes = append(boxes, id)
		return id
	}
	const template = "verified-tools"
	fixture := &providerFixture{sandboxes: make(map[string]string), probeGoVersion: "1.26.8", fixedCompute: true, computeCPU: 2, computeMemory: 768, probeVersions: map[string]string{
		"/usr/bin/node --version": "v22.0.0", "/usr/bin/pnpm --version": "10.0.0", "/usr/bin/node /usr/bin/pnpm --version": "10.0.0", "/usr/bin/python3 --version": "Python 3.13.0",
	}}
	remote := httptest.NewServer(http.HandlerFunc(fixture.serve))
	defer remote.Close()
	provider, err := runtime.NewE2B(runtime.E2BConfig{APIOrigin: remote.URL, ProxyOrigin: remote.URL, APIKey: "fixture-api", GuestUser: "agent", TeamID: testE2BTeamID})
	if err != nil {
		t.Fatal(err)
	}
	binding := platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "instance-profile", Provider: provider, TemplateRevisionID: template, BuildRef: testBuildRef, BuildMarkerSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(testBuildMarker)))}
	if err = server.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	probe := launch("probe-box", row{"template_id": template})
	requireRuntimeOperation(t, server, token, call("POST", "/sandboxes/"+probe+"/image-probe", "probe", row{}, 202))
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	scope := row{"kind": "project"}
	task := func(kind, role string) row { return row{"scope": scope, "task_kind": kind, "role": role} }
	unit, browser, analysis := task("unit_test", "workspace"), task("e2e", "test_runner"), task("analysis", "workspace")
	tool := func(name, version, purpose string) row {
		return row{"name": name, "version_constraint": version, "required": true, "purpose": purpose}
	}
	profile := func(key string, requirements ...row) row {
		return call("POST", "/environment-profiles", "profile-"+key, row{"name": key, "spec": row{"selection": row{"mode": "pinned_template", "template_revision_id": template},
			"runtime_instance_ids": []string{binding.InstanceID}, "platform": row{"os": "linux", "architecture": "amd64"}, "tool_requirements": requirements, "required_capabilities": []string{"process_exec"}, "secret_refs": []string{},
			"resource_limits": map[string]int{"vcpu": 2, "memory_mb": 768}, "package_install_policy": "allow_declared", "fallback_policy": "none", "working_directory": "."}}, 201)
	}
	goProfile := profile("Go", tool("go", "1.26.8", "compiler"))
	nodeTool := tool("node", "22.0.0", "runtime")
	nodeProfile := profile("Node", nodeTool)
	pythonTool := tool("python3", "3.13.0", "runtime")
	pyProfile := profile("Python", pythonTool)
	bind := func(intent, profile row, version int) string {
		r := callMCP(t, ctx, mcp, "project_environment_bind", row{"project_id": pid, "scope": scope, "task_kind": intent["task_kind"], "role": intent["role"], "profile_id": profile["profile_id"], "profile_revision_id": profile["profile_revision_id"],
			"policy": row{"selection": "pinned_revision", "fallback": "none", "revalidate_on_dependency_change": true}, "expected_version": version, "idempotency_key": fmt.Sprintf("bind-%d", version)}, "ok", "")
		return r["binding_id"].(string)
	}
	goBind, nodeBind := bind(unit, goProfile, 0), bind(browser, nodeProfile, 1)
	bindings := get("/environment-bindings")
	resolve := func(key string, intent, profile row) row {
		request := row{"mode": "auto"}
		if profile != nil {
			request = row{"mode": "profile", "profile_id": profile["profile_id"], "profile_revision_id": profile["profile_revision_id"]}
		}
		return call("POST", "/environments/resolve", key, row{"project_id": pid, "project_revision_manifest_id": revision, "environment_context": intent, "environment_request": request}, 200)
	}
	plan := func(key string, intent, profile row) row {
		t.Helper()
		r := resolve(key, intent, profile)
		if p, ok := r["plan"].(row); ok {
			return p
		}
		t.Fatalf("expected resolved %s, got %v", key, r["environment_resolution"])
		return nil
	}
	run := func(key string, intent, profile row) row {
		p := plan(key, intent, profile)
		launch(key+"-start", row{"plan_id": p["plan_id"]})
		return p
	}
	first := run("unit-first", unit, nil)
	next := run("browser-first", browser, nil)
	py := run("analysis-history", analysis, pyProfile)
	for i, check := range []struct {
		intent, profile row
		id, name        string
	}{{unit, goProfile, goBind, "go"}, {browser, nodeProfile, nodeBind, "node"}} {
		p := plan("binding-"+check.name, check.intent, nil)
		tools := p["selected_tools"].([]any)
		if p["binding_id"] != check.id || p["profile_id"] != check.profile["profile_id"] || p["profile_id"] == py["profile_id"] || p["selection_origin"] != "binding" || len(tools) != 1 || tools[0].(row)["name"] != check.name {
			t.Fatal("PE-016 mixed binding", i)
		}
	}
	if !reflect.DeepEqual(bindings, get("/environment-bindings")) || len(get("/environment-history")["items"].([]any)) != 6 {
		t.Fatal("PE-016 defaults or history mutated")
	}
	t.Log("PE-016 Go unit test and Node runner retain different bindings after Python success")
	verifyLockedSessionACL(t, ctx, server, db, token, owner, pid, revision, unit, first["plan_id"].(string))
	version = int(get("")["version"].(float64))
	both := profile("Node package manager", nodeTool, tool("pnpm", "10.0.0", "package_manager"))
	checked := plan("checked", browser, both)
	if len(checked["selected_tools"].([]any)) != 2 {
		t.Fatal("PE-029 missing tested pair")
	}
	unknown := profile("Unknown pair", nodeTool, pythonTool)
	blocked := resolve("unknown", browser, unknown)
	details := blocked["environment_resolution"].(row)
	if blocked["plan"] != nil || details["status"] != "needs_revalidation" || len(details["evidence"].([]any)) != 1 {
		t.Fatal("PE-029 untested programs became a supported combination", details)
	}
	t.Log("PE-029 bounded Node/pnpm probe verified; independently measured Node/Python blocked")
	for i, name := range []string{"pnpm-lock.yaml", "package-lock.json", "yarn.lock", "go.sum", "uv.lock", "poetry.lock", "Pipfile.lock", "npm-shrinkwrap.json"} {
		syncLock(name, "lock change "+name)
		r := resolve(fmt.Sprintf("changed-%d", i), browser, nil)
		detail := r["environment_resolution"].(row)
		if r["plan"] != nil || detail["status"] != "needs_revalidation" || !strings.Contains(fmt.Sprint(detail["reasons"]), "dependency fingerprint") {
			t.Fatal("PE-021 stale lock", name)
		}
		fresh := call("POST", "/environments/analyze", "lock-"+name, row{"project_id": pid, "project_revision_manifest_id": revision, "environment_context": browser}, 200)
		if fresh["dependency_fingerprint"] == next["dependency_fingerprint"] {
			t.Fatal("PE-021 unchanged fingerprint", name)
		}
		next = fresh
	}
	if !reflect.DeepEqual(bindings, get("/environment-bindings")) || len(get("/environment-history")["items"].([]any)) != 6 {
		t.Fatal("PE-021 unexpected execution")
	}
	t.Log("PE-021 eight lockfile edits changed the observed fingerprint; no new history")
	for _, id := range boxes {
		requireRuntimeOperation(t, server, token, call("POST", "/sandboxes/"+id+"/kill", "kill-"+id, row{}, 202))
	}
}

func verifyLockedSessionACL(t *testing.T, ctx context.Context, server *testServer, db *pgx.Conn, token string, owner platform.Actor, pid, revision string, task map[string]any, id string) {
	t.Helper()
	type row = map[string]any
	actor, err := server.CreateUser(ctx, platform.Command{Actor: owner, RequestID: "member", Key: "member"}, "Limited", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, key, err := server.IssueKey(ctx, platform.Command{Actor: owner, RequestID: "member-key", Key: "member-key"}, actor.ID, "Once", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	changeTestGrant(t, server, token, pid, actor.ID, "editor", "locked-add")
	mcp := connectMCP(t, ctx, mcpHTTP(server, key), mcpapi.ModernProtocol)
	request := row{"mode": "locked_plan", "plan_id": id}
	lock := requestJSON(t, server, "POST", "/api/v1/environments/resolve", key, "member-lock", 0, row{"project_id": pid, "project_revision_manifest_id": revision, "environment_context": task, "environment_request": request}, 200)
	locked := lock["plan"].(row)["plan_id"].(string)
	open := func(plan string) row {
		return row{"explicit_project_id": pid, "resume_mode": "new_from_saved_revision", "baseline": row{"revision_id": revision}, "environment_context": task, "environment_request": row{"mode": "locked_plan", "plan_id": plan}}
	}
	prior := requestJSON(t, server, "POST", "/api/v1/sessions/open", key, "baseline", 0, open(locked), 200)
	if prior["plan_id"] == nil || len(prior["workspace_ids"].([]any)) != 1 {
		t.Fatal("PE-024 could not prepare authorized plan")
	}
	changeTestGrant(t, server, token, pid, actor.ID, "", "locked-remove")
	count := func() string {
		var c string
		err := db.QueryRow(ctx, `SELECT concat_ws('/',
		 (SELECT count(*) FROM operations WHERE tenant_id=$1),
		 (SELECT count(*) FROM runtime_sandboxes WHERE tenant_id=$1),
		 (SELECT count(*) FROM resolved_environment_plans WHERE tenant_id=$1),
		 (SELECT count(*) FROM workspaces WHERE tenant_id=$1))`, owner.TenantID).Scan(&c)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	before := count()
	requestJSON(t, server, "GET", "/api/v1/environments/plans/"+locked, key, "", 0, nil, 404)
	var expected row
	verify := func(v row) {
		t.Helper()
		if v["environment_resolution"].(row)["status"] != "blocked" || v["stage"] != "needs_environment_selection" || v["plan_id"] != nil || v["operation_id"] != nil || v["sandbox_id"] != nil || len(v["workspace_ids"].([]any)) != 0 {
			t.Fatal("PE-024 leaked blocked plan")
		}
		res := v["resolution"].(row)
		if len(res["candidates"].([]any)) != 0 || res["selected_project_id"] != nil || res["status"] != "not_found" {
			t.Fatal("PE-024 exposed project")
		}
		delete(v, "session_id")
		delete(res, "resolution_id")
		if expected == nil {
			expected = v
		} else if !reflect.DeepEqual(v, expected) {
			t.Fatal("PE-024 absent and revoked plan responses differ")
		}
	}
	for _, tc := range []struct{ key, plan string }{{"baseline", locked}, {"revoked", locked}, {"missing", platform.NewID("env-plan")}} {
		verify(requestJSON(t, server, "POST", "/api/v1/sessions/open", key, tc.key, 0, open(tc.plan), 200))
		args := open(tc.plan)
		args["idempotency_key"] = tc.key
		verify(callMCP(t, ctx, mcp, "session_open", args, "needs_selection", ""))
	}
	if count() != before {
		t.Fatal("PE-024 blocked launch had side effects")
	}
	t.Log("PE-024 original key, revoked and nonexistent plans blocked with the same REST/MCP response, no new runtime or workspace")
}
