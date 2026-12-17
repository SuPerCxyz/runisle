package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresSandboxEnvironmentPlacement(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("an isolated PostgreSQL database is required")
	}
	ctx, stop := context.WithTimeout(t.Context(), 65*time.Second)
	defer stop()
	server, _ := startMCPTest(t, ctx, dsn)
	a, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Host placement", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Other", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	first, hostA := nativeHostIntegrationBinding("a", "node-a", "placement-a", 1)
	second, hostB := nativeHostIntegrationBinding("a", "node-b", "placement-b", 1)
	hostA.identity = platform.NewID("placement-owner")
	hostB.identity = platform.NewID("placement-owner")
	for _, cfg := range []platform.RuntimeBinding{first, second} {
		cfg.TenantID = a.TenantID
		if err := server.ConfigureRuntime(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	const base = "/api/v1/sandboxes"
	const host = "/api/v1/hosts/node-"
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "env-project", 0, map[string]any{"name": "Placement"}, 201)
	pid := project["project_id"].(string)
	send := func(key string, data map[string]any, status int) map[string]any {
		data["project_id"] = pid
		return requestJSON(t, server, "POST", base, token, key, 0, data, status)
	}
	probe := func(name, key string) map[string]any {
		return requestJSON(t, server, "POST", host+name+"/probe", token, key, 0, map[string]any{}, 200)
	}
	destroy := func(op map[string]any, key string) {
		waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "DELETE", base+"/"+op["resource_id"].(string), token, key, 0, map[string]any{}, 202))
	}
	run := func(op map[string]any, target string) map[string]any {
		waitMatrixOperation(t, ctx, server, token, op)
		box := requestJSON(t, server, "GET", base+"/"+op["resource_id"].(string), token, "", 0, nil, 200)
		if box["state"] != "RUNNING" || box["runtime_instance_id"] != "node-"+target || box["template_revision_id"] != "placement-"+target {
			t.Fatalf("unexpected placement state=%v host=%v revision=%v", box["state"], box["runtime_instance_id"], box["template_revision_id"])
		}
		return box
	}
	auto := func() map[string]any {
		return map[string]any{"environment_request": map[string]any{"mode": "auto"}, "lifecycle_policy": map[string]any{"max_runtime_seconds": 120}}
	}
	if code := send("no-probe", auto(), 409)["code"]; code != "PLAN_STALE" {
		t.Fatal(code)
	}
	send("none", map[string]any{}, 400)
	send("both", map[string]any{"template_id": "placement-a", "plan_id": "invalid"}, 400)
	send("mixed", map[string]any{"template_id": "placement-a", "environment_request": map[string]any{"mode": "auto"}}, 400)
	for _, suffix := range []string{"a", "b"} {
		seed := send("seed-"+suffix, map[string]any{"template_id": "placement-" + suffix, "vcpu": 1, "memory_mb": 512}, 202)
		box := run(seed, suffix)
		waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "POST", base+"/"+box["sandbox_id"].(string)+"/image-probe", token, "probe-"+suffix, 0, map[string]any{}, 202))
		destroy(seed, "remove-"+suffix)
		probe(suffix, "refresh-"+suffix)
	}
	empty := requestJSON(t, server, "POST", "/api/v1/projects", token, "unpublished", 0, map[string]any{"name": "Unpublished", "project_kind": "directory"}, 201)
	missing := auto()
	missing["project_id"] = empty["project_id"]
	if code := requestJSON(t, server, "POST", base, token, "missing", 0, missing, 409)["code"]; code != "REVISION_MISSING" {
		t.Fatal(code)
	}
	one := send("pick", auto(), 202)
	pinned := run(one, "a")["plan_id"].(string)
	replay := send("pick", auto(), 202)
	if replay["operation_id"] != one["operation_id"] {
		t.Fatal("replay selected a new runtime")
	}
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	next := callMCP(t, ctx, client, "sandbox_create", map[string]any{"project_id": pid, "environment_request": map[string]any{"mode": "auto"}, "idempotency_key": "mcp-auto"}, "accepted", "")
	run(next, "b")
	if code := send("full", auto(), 503)["code"]; code != "NATIVE_CAPACITY_UNAVAILABLE" {
		t.Fatal(code)
	}
	destroy(one, "free-a")
	destroy(next, "free-b")
	probe("a", "free-a-probe")
	probe("b", "free-b-probe")
	requestJSON(t, server, "PATCH", host+"a/scheduling", token, "drain", 1, map[string]any{"scheduling": "draining"}, 200)
	direct := map[string]any{"plan_id": pinned}
	locked := map[string]any{"environment_request": map[string]any{"mode": "locked_plan", "plan_id": pinned}}
	for name, choice := range map[string]map[string]any{"fixed-template": {"template_id": "placement-a"}, "fixed-plan": direct, "lock": locked} {
		if code := send(name, choice, 409)["code"]; code != "NATIVE_HOST_UNSCHEDULABLE" {
			t.Fatalf("%s changed pinned owner: %v", name, code)
		}
	}
	profile := requestJSON(t, server, "POST", "/api/v1/environment-profiles", token, "fixed-profile", 0, map[string]any{
		"name": "Pinned A", "spec": map[string]any{
			"selection":            map[string]any{"mode": "pinned_template", "template_revision_id": "placement-a"},
			"runtime_instance_ids": []string{"node-a"}, "platform": map[string]any{"os": "linux", "architecture": "amd64"},
			"tool_requirements": []any{}, "required_capabilities": []any{}, "secret_refs": []any{},
			"resource_limits": map[string]int{"vcpu": 1, "memory_mb": 512}, "package_install_policy": "allow_declared",
			"fallback_policy": "none", "working_directory": ".",
		}}, 201)
	choice := map[string]any{"environment_request": map[string]any{"mode": "profile", "profile_id": profile["profile_id"], "profile_revision_id": profile["profile_revision_id"]}}
	if code := send("drained-profile", choice, 409)["code"]; code != "NATIVE_HOST_UNSCHEDULABLE" {
		t.Fatal(code)
	}
	mismatch := map[string]any{"plan_id": pinned, "environment_context": map[string]any{"scope": map[string]any{"kind": "project"}, "task_kind": "build", "role": "workspace"}}
	if code := send("context-mismatch", mismatch, 409)["code"]; code != "PLAN_STALE" {
		t.Fatal(code)
	}
	if os.Getenv("RUNISLE_TEST_PLACEMENT_UI") == "1" {
		verifyPlacementConsole(t, ctx, server, pid, pinned, token)
		probe("b", "after-console")
	}
	op := send("drain-auto", auto(), 202)
	run(op, "b")
	destroy(op, "remove-drained")
	probe("b", "refresh-b-free")
	hostA.online.Store(false)
	if probe("a", "unreachable")["health"] != "unknown" {
		t.Fatal("unexpected heartbeat")
	}
	send("offline-pin", direct, 503)
	if replay = send("pick", auto(), 202); replay["operation_id"] != one["operation_id"] {
		t.Fatal("old receipt was replaced")
	}
	op = send("lost-auto", auto(), 202)
	run(op, "b")
	destroy(op, "remove-lost")
	hostA.online.Store(true)
	probe("a", "returned")
	requestJSON(t, server, "PATCH", host+"a/scheduling", token, "enable", 2, map[string]any{"scheduling": "active"}, 200)
	op = send("recovered", direct, 202)
	if run(op, "a")["plan_id"] != pinned {
		t.Fatal("changed fixed plan after recovery")
	}
	destroy(op, "cleanup")
	probe("a", "after-pinned")
	selected := send("profile-ok", choice, 202)
	profilePlan := run(selected, "a")["plan_id"].(string)
	if item := requestJSON(t, server, "GET", "/api/v1/environments/plans/"+profilePlan, token, "", 0, nil, 200); item["profile_revision_id"] != profile["profile_revision_id"] || item["selection_origin"] != "profile" {
		t.Fatal("profile or revision changed")
	}
	destroy(selected, "profile-cleanup")
	probe("a", "free-profile")
	checkPlanWhileWaitingForHost(t, ctx, server, dsn, token, a.TenantID, pid, pinned)
	requestJSON(t, server, "GET", "/api/v1/environments/plans/"+pinned, outsider, "", 0, nil, 404)
}

func verifyPlacementConsole(t *testing.T, ctx context.Context, s *testServer, project, plan, token string) {
	t.Helper()
	const frontend = "../../frontend"
	root, err := filepath.Abs(frontend + "/dist")
	if err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(root, "index.html")
	if _, err := os.Stat(index); err != nil {
		t.Fatal("build the frontend before enabling the sandbox placement UI test")
	}
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", s.Config.Handler)
	mux.Handle("/assets/", http.FileServer(http.Dir(root)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, index) })
	console := httptest.NewServer(mux)
	defer console.Close()
	dir := t.TempDir()
	writeToken := func(name, value string) string {
		encoded, err := json.Marshal(map[string]string{"token": value})
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, encoded, 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	cmd := exec.CommandContext(ctx, "node", "node_modules/@playwright/test/cli.js", "test", "tests/sandbox-placement.spec.ts", "--reporter", "line", "--output", filepath.Join(dir, "artifacts"))
	cmd.Dir = frontend
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "RUNISLE_UI_TEST_URL=" + console.URL,
		"RUNISLE_UI_TEST_PLACEMENT_PROJECT=" + project, "RUNISLE_UI_TEST_PLACEMENT_PLAN=" + plan, "RUNISLE_UI_TEST_ADMIN_FILE=" + writeToken("admin", token)}
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("1 passed")) {
		loc := regexp.MustCompile(`sandbox-placement\.spec\.ts:[0-9]+:[0-9]+`).FindAll(out, 5)
		t.Fatalf("placement console did not pass, locations %s", loc)
	}
	t.Log("Placement Chromium 390px fixed owner rejection, automatic equivalent copy and resource release verified")
}

// Lock the exact Host chosen by a fixed plan. The initial validation sees
// a verified probe. Invalidate it while admission waits for its reservation.
func checkPlanWhileWaitingForHost(t *testing.T, ctx context.Context, server *testServer, dsn, token, tenant, project, plan string) {
	t.Helper()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	counts := func() [5]int {
		var n [5]int
		err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM operations WHERE tenant_id=$1),
				(SELECT count(*) FROM runtime_sandboxes WHERE tenant_id=$1),
				(SELECT count(*) FROM environment_history WHERE tenant_id=$1),
				(SELECT count(*) FROM resolved_environment_plans WHERE tenant_id=$1),
				(SELECT count(*) FROM idempotency_keys WHERE tenant_id=$1 AND idempotency_key='expired-host-lock')`, tenant).Scan(&n[0], &n[1], &n[2], &n[3], &n[4])
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := counts()
	// Use a separate, autocommit view. The holder's transaction would
	// retain the pg_stat_activity snapshot from before admission started.
	observer, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(ctx)
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var pid int
	if err = tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM native_hosts WHERE tenant_id=$1 AND runtime_instance_id='node-a' FOR UPDATE`, tenant).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/sandboxes"
	input := map[string]string{"project_id": project, "plan_id": plan}
	b, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", server.URL+path, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", "expired-host-lock")
	req.Header.Set("Content-Type", "application/json")
	result := make(chan error, 1)
	go func() {
		resp, err := server.Client().Do(req)
		if err != nil {
			result <- err
			return
		}
		defer resp.Body.Close()
		var payload map[string]any
		if err = json.NewDecoder(resp.Body).Decode(&payload); err == nil && (resp.StatusCode != 409 || payload["code"] != "PLAN_STALE") {
			err = fmt.Errorf("stale admission after host wait: status %d, code %v", resp.StatusCode, payload["code"])
		}
		result <- err
	}()
	lockCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	waitMatrixCondition(t, lockCtx, func() bool {
		var blocked bool
		if err := observer.QueryRow(lockCtx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid))
			AND query LIKE '%FOR NO KEY UPDATE OF h%')`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			t.Fatalf("admission did not wait for the selected host: %v", err)
		default:
		}
		return blocked
	})
	tag, err := tx.Exec(ctx, `UPDATE environment_image_probes p SET expires_at=clock_timestamp()-interval '1ms'
		FROM resolved_environment_plans r WHERE p.tenant_id=$1 AND r.tenant_id=p.tenant_id AND r.id=$2 AND r.probe_id=p.id`, tenant, plan)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("unable to expire the probe: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	again := requestJSON(t, server, "POST", path, token, "expired-host-lock", 0, input, 409)
	if again["code"] != "PLAN_STALE" {
		t.Fatal("replay admitted a stale plan")
	}
	if after := counts(); after != before {
		t.Fatalf("stale plan committed admission rows: %v -> %v", before, after)
	}
	host := requestJSON(t, server, "GET", "/api/v1/hosts/node-a", token, "", 0, nil, 200)
	if host["reserved_guests"] != float64(0) {
		t.Fatal("stale request retained a host reservation")
	}
}
