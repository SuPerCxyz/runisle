package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func TestPostgresRuntimeBudgetRESTAndMCPSharePolicy(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use the PostgreSQL test runner")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 26*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Service.Bootstrap(ctx, platform.NewID("runtime-budget"), "Runtime budget", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &providerFixture{sandboxes: make(map[string]string)}
	provider := httptest.NewServer(http.HandlerFunc(fixture.serve))
	defer provider.Close()
	if err := configureFixtureE2B(ctx, server.Service, owner.TenantID, provider.URL, "fixture-api"); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()

	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "Budget"}, 201)
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	created := callMCP(t, ctx, mcp, "sandbox_create", map[string]any{"project_id": project["project_id"],
		"idempotency_key": "from-mcp", "template_id": "template-1", "lifecycle_policy": map[string]any{"max_runtime_seconds": 500}}, "accepted", "")
	requireRuntimeOperation(t, server, token, created)
	id := created["resource_id"].(string)
	path := "/api/v1/sandboxes/" + id
	get := func() map[string]any {
		return requestJSON(t, server, "GET", path, token, "", 0, nil, 200)
	}
	budget := func() map[string]any {
		return requestJSON(t, server, "GET", path+"/readiness", token, "", 0, nil, 200)["runtime_budget"].(map[string]any)
	}
	initial := budget()
	if initial["max_runtime_seconds"] != float64(500) || initial["idle_timeout_seconds"] != nil {
		t.Fatalf("readiness did not project the MCP create policy: %v", initial)
	}
	box := get()
	version := int(box["version"].(float64))
	fixture.mu.Lock()
	fixture.loseTimeoutReceipt = true
	fixture.mu.Unlock()
	requestJSON(t, server, "PATCH", path+"/lifecycle-policy", token, "shorten-budget", version,
		map[string]any{"policy": map[string]any{"max_runtime_seconds": 60}}, 200)
	readDeadline := func(key string, readiness map[string]any) time.Time {
		t.Helper()
		raw, ok := readiness[key].(string)
		deadline, err := time.Parse(time.RFC3339Nano, raw)
		if !ok || err != nil {
			t.Fatalf("missing %s: %v", key, readiness)
		}
		return deadline
	}
	readReady := func() map[string]any {
		return requestJSON(t, server, "GET", path+"/readiness", token, "", 0, nil, 200)
	}
	var tightened time.Time
	synchronize, cancelSync := context.WithTimeout(ctx, 6*time.Second)
	defer cancelSync()
	for {
		readiness := readReady()
		tightened = readDeadline("provider_end_at", readiness)
		platform := readiness["runtime_budget"].(map[string]any)
		if !tightened.After(readDeadline("runtime_limit_at", platform)) {
			break
		}
		select {
		case <-synchronize.Done():
			events := requestJSON(t, server, "GET", path+"/events", token, "", 0, nil, 200)["items"].([]any)
			fixture.mu.Lock()
			count := fixture.timeoutCalls
			fixture.mu.Unlock()
			for _, event := range events {
				item := event.(map[string]any)
				if item["type"] == "sandbox.lifecycle_policy" && item["operation_id"] != nil {
					op := requestJSON(t, server, "GET", "/api/v1/operations/"+item["operation_id"].(string), token, "", 0, nil, 200)
					t.Errorf("TTL operation state=%v error=%v", op["state"], op["error_code"])
				}
			}
			t.Fatalf("TTL synchronization ended with %d sends and deadline %s", count, tightened)
		case <-time.After(150 * time.Millisecond):
		}
	}
	fixture.mu.Lock()
	dispatches := fixture.timeoutCalls
	fixture.mu.Unlock()
	if dispatches != 1 {
		t.Fatalf("lost TTL receipt was not reconciled: %d requests", dispatches)
	}
	initial = budget()
	version = int(get()["version"].(float64))
	bad := requestJSON(t, server, "PATCH", path+"/lifecycle-policy", token, "unsupported", version,
		map[string]any{"policy": map[string]any{"idle_timeout_seconds": 60, "idle_action": "stop"}}, 422)
	if bad["code"] != "UNSUPPORTED_CAPABILITY" {
		t.Fatalf("unsupported E2B stop: %v", bad)
	}
	args := map[string]any{"sandbox_id": id, "expected_version": version, "idempotency_key": "from-mcp-policy",
		"policy": map[string]any{"idle_timeout_seconds": json.Number("30.0"), "idle_action": "pause"}}
	updated := callMCP(t, ctx, mcp, "sandbox_set_lifecycle_policy", args, "ok", "")
	args["policy"].(map[string]any)["idle_timeout_seconds"] = 30
	replay := callMCP(t, ctx, mcp, "sandbox_set_lifecycle_policy", args, "ok", "")
	if replay["version"] != updated["version"] {
		t.Fatal("equivalent integral policy inputs did not replay")
	}
	version = int(updated["version"].(float64))
	idle := budget()
	if idle["idle_timeout_seconds"] != float64(30) || idle["idle_action"] != "pause" ||
		idle["last_activity_at"] != initial["last_activity_at"] || idle["runtime_limit_at"] != initial["runtime_limit_at"] {
		t.Fatalf("policy update changed unrelated clocks: %v", idle)
	}
	callMCP(t, ctx, mcp, "sandbox_health_check", map[string]any{"sandbox_id": id}, "ok", "")
	get()
	if value := budget(); value["last_activity_at"] != idle["last_activity_at"] {
		t.Fatal("readiness or health reads were counted as activity")
	}

	extend := func(key string, seconds, status int) map[string]any {
		t.Helper()
		return requestJSON(t, server, "POST", path+"/extend-ttl", token, key, version,
			map[string]any{"extend_seconds": seconds}, status)
	}
	if extend("over-hard", 315359910, 409)["code"] != "DEADLINE_EXCEEDED" {
		t.Fatal("extension exceeded the absolute cutoff")
	}
	extension := extend("run-longer", 25, 200)
	same := callMCP(t, ctx, mcp, "sandbox_extend_ttl", map[string]any{"sandbox_id": id, "expected_version": version,
		"idempotency_key": "run-longer", "extend_seconds": 25}, "ok", "")
	if same["version"] != extension["version"] || extend("run-longer", 27, 409)["code"] != "IDEMPOTENCY_CONFLICT" ||
		extend("wrong-version", 3, 409)["code"] != "STALE_VERSION" {
		t.Fatal("TTL replay, payload conflict or stale version was not enforced")
	}
	waitMatrixCondition(t, ctx, func() bool {
		ready := readReady()
		current := ready["runtime_budget"].(map[string]any)
		end := readDeadline("provider_end_at", ready)
		return end.After(tightened.Add(20*time.Second)) && !end.After(readDeadline("runtime_limit_at", current))
	})
	if current := budget(); current["max_runtime_seconds"] != float64(85) || current["last_activity_at"] != idle["last_activity_at"] ||
		current["idle_deadline_at"] != idle["idle_deadline_at"] || get()["hard_expires_at"] != box["hard_expires_at"] ||
		readDeadline("runtime_limit_at", current).Sub(readDeadline("runtime_limit_at", idle)) != 25*time.Second {
		t.Fatal("extension changed unrelated clocks or was applied more than once")
	}
	version = int(get()["version"].(float64))
	released := requestJSON(t, server, "PATCH", path+"/lifecycle-policy", token, "clear-budget", version,
		map[string]any{"policy": map[string]any{"idle_timeout_seconds": nil, "max_runtime_seconds": nil}}, 200)
	if got := budget(); got["idle_deadline_at"] != nil || got["runtime_limit_at"] != nil || got["max_runtime_seconds"] != nil {
		t.Fatalf("null did not disable policy limits: %v", got)
	}
	waitMatrixCondition(t, ctx, func() bool {
		end := readDeadline("provider_end_at", readReady())
		return end.After(tightened.Add(30*time.Second)) && !end.After(readDeadline("hard_expires_at", get()))
	})
	stale := requestJSON(t, server, "PATCH", path+"/lifecycle-policy", token, "stale-budget", version,
		map[string]any{"policy": map[string]any{"idle_timeout_seconds": 30}}, 409)
	if stale["code"] != "STALE_VERSION" || released["version"] == box["version"] {
		t.Fatalf("missing compare and set: %v", stale)
	}
	version = int(get()["version"].(float64))
	if extend("no-finite-limit", 1, 409)["code"] != "NO_RUNNING_LIMIT" {
		t.Fatal("an unlimited runtime cannot be extended")
	}
}

func TestPostgresLiveE2BIdleRuntimeBudget(t *testing.T) {
	origin := os.Getenv("RUNISLE_TEST_E2B_API_ORIGIN")
	if origin == "" {
		t.Skip("requires isolated E2B Embed")
	}
	keyPath := os.Getenv("RUNISLE_TEST_E2B_API_KEY_FILE")
	info, err := os.Lstat(keyPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() < 1 || info.Size() > 4096 {
		t.Fatal("E2B acceptance key must be supplied in a private regular file")
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal("cannot open the E2B acceptance key")
	}
	provider, err := runtime.NewE2B(runtime.E2BConfig{APIOrigin: origin, ProxyOrigin: os.Getenv("RUNISLE_TEST_E2B_PROXY_ORIGIN"),
		APIKey: strings.TrimSpace(string(key)), TeamID: os.Getenv("RUNISLE_TEST_E2B_TEAM_ID"), GuestUser: os.Getenv("RUNISLE_TEST_E2B_GUEST_USER")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, os.Getenv("RUNISLE_TEST_DATABASE_URL"))
	owner, token, err := server.Service.Bootstrap(ctx, platform.NewID("live-budget"), "E2B budget", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Service.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "budget-embed",
		TemplateRevisionID: "budget-template", Provider: provider, BuildRef: os.Getenv("RUNISLE_TEST_E2B_BUILD_REF"),
		BuildMarkerSHA256: os.Getenv("RUNISLE_TEST_E2B_MARKER_SHA")}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "Budget"}, 201)
	create := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "live-create", 0, map[string]any{
		"project_id": project["project_id"], "template_id": "budget-template",
		"lifecycle_policy": map[string]any{"max_runtime_seconds": 60},
	}, 202)
	ownerKey := strings.ReplaceAll(create["operation_id"].(string), "_", "-")
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		found, err := provider.FindCreation(cleanup, ownerKey)
		if err == nil {
			err = provider.Kill(cleanup, runtime.Ref{ID: found.ID, CreationKey: ownerKey})
		}
		if err != nil && !runtime.IsMissing(err) {
			t.Error("could not settle the owned runtime fixture", err)
		}
	}()
	waitE2BWorkspaceOperation(t, ctx, server, token, create)
	path := "/api/v1/sandboxes/" + create["resource_id"].(string)
	sandbox := func() map[string]any {
		return requestJSON(t, server, "GET", path, token, "", 0, nil, 200)
	}
	ready := func() map[string]any {
		return requestJSON(t, server, "GET", path+"/readiness", token, "", 0, nil, 200)
	}
	start := ready()
	budget := func(record map[string]any) map[string]any { return record["runtime_budget"].(map[string]any) }
	version := func(box map[string]any) int { return int(box["version"].(float64)) }
	cutoff := func(value any) time.Time {
		t.Helper()
		instant, err := time.Parse(time.RFC3339Nano, value.(string))
		if err != nil {
			t.Fatal(err)
		}
		return instant
	}
	applyRuntimeLimit := func(key string, limit any, valid func(map[string]any) bool) {
		t.Helper()
		requestJSON(t, server, "PATCH", path+"/lifecycle-policy", token, key, version(sandbox()),
			map[string]any{"policy": map[string]any{"max_runtime_seconds": limit}}, 200)
		sync, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		waitMatrixCondition(t, sync, func() bool { return valid(ready()) })
	}
	initialEnd := cutoff(start["provider_end_at"])
	requestJSON(t, server, "POST", path+"/extend-ttl", token, "extend-budget", version(sandbox()), map[string]any{"extend_seconds": 40}, 200)
	sync, cancelSync := context.WithTimeout(ctx, 6*time.Second)
	defer cancelSync()
	waitMatrixCondition(t, sync, func() bool {
		state := ready()
		return budget(state)["max_runtime_seconds"] == float64(100) && cutoff(state["provider_end_at"]).After(initialEnd.Add(25*time.Second)) &&
			!cutoff(state["provider_end_at"]).After(cutoff(budget(state)["runtime_limit_at"]))
	})
	current := ready()
	extended := cutoff(current["provider_end_at"])
	hard := cutoff(sandbox()["hard_expires_at"])
	applyRuntimeLimit("remove-budget", nil, func(state map[string]any) bool {
		end := cutoff(state["provider_end_at"])
		return budget(state)["runtime_limit_at"] == nil && end.After(extended.Add(time.Minute)) && !end.After(hard)
	})
	applyRuntimeLimit("restore-budget", 60, func(state map[string]any) bool {
		return !cutoff(state["provider_end_at"]).After(cutoff(budget(state)["runtime_limit_at"]))
	})
	start = ready()
	requestJSON(t, server, "PATCH", path+"/lifecycle-policy", token, "idle", version(sandbox()),
		map[string]any{"policy": map[string]any{"idle_timeout_seconds": 4, "idle_action": "pause"}}, 200)
	waitMatrixCondition(t, ctx, func() bool { return sandbox()["state"] == "HIBERNATED" })
	paused := ready()
	receipt, _ := paused["hard_expiry"].(map[string]any)
	if receipt["reason"] != "idle_timeout_seconds" || receipt["idle_action"] != "pause" ||
		sandbox()["provider_state"] != "paused" || budget(paused)["runtime_limit_at"] != nil {
		t.Fatalf("E2B idle pause did not produce a verified hibernation: %v %v", receipt, paused)
	}
	requestJSON(t, server, "PATCH", path+"/lifecycle-policy", token, "turn-off-idle", version(sandbox()),
		map[string]any{"policy": map[string]any{"idle_timeout_seconds": nil}}, 200)
	waitE2BWorkspaceOperation(t, ctx, server, token,
		requestJSON(t, server, "POST", path+"/unhibernate", token, "live-resume", 0, map[string]any{}, 202))
	running := ready()
	if running["incarnation_id"] == paused["incarnation_id"] ||
		budget(running)["running_elapsed_seconds"].(float64) < budget(paused)["running_elapsed_seconds"].(float64) ||
		!cutoff(budget(running)["runtime_limit_at"]).After(cutoff(budget(start)["runtime_limit_at"])) ||
		cutoff(running["provider_end_at"]).After(cutoff(budget(running)["runtime_limit_at"])) {
		t.Fatalf("E2B resume did not preserve or obey the remaining running budget: %v", running)
	}
	waitE2BWorkspaceOperation(t, ctx, server, token,
		requestJSON(t, server, "POST", path+"/kill", token, "live-kill", 0, map[string]any{}, 202))
	waitE2BWorkspaceOperation(t, ctx, server, token,
		requestJSON(t, server, "POST", path+"/reconcile", token, "live-reconcile", 0, map[string]any{}, 202))
	if sandbox()["state"] != "KILLED" {
		t.Fatal("E2B accepted termination without a settled state")
	}
}
