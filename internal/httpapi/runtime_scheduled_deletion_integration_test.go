package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresScheduledDeletionRESTMCP(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use the PostgreSQL test runner")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 28*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Service.Bootstrap(ctx, platform.NewID("deadline"), "Deletion", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Service.Bootstrap(ctx, platform.NewID("deadline"), "Foreign", "Outsider")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &providerFixture{sandboxes: make(map[string]string)}
	provider := httptest.NewServer(http.HandlerFunc(fixture.serve))
	defer provider.Close()
	if err := configureFixtureE2B(ctx, server.Service, owner.TenantID, provider.URL, "fixture-api"); err != nil {
		t.Fatal(err)
	}
	stopWorker := runFixtureWorker(ctx, server.Service)
	defer stopWorker()
	subject := requestJSON(t, server, "POST", "/api/v1/users", token, "member", 0,
		map[string]any{"name": "Member", "role": "member"}, 201)
	memberKey := requestJSON(t, server, "POST", "/api/v1/api-keys", token, "member-key", 0, map[string]any{
		"user_id": subject["user_id"], "name": "test", "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}, 201)["token"].(string)
	project := requestJSON(t, server, "POST", "/api/v1/projects", memberKey, "project", 0, map[string]any{"name": "Scheduled deletion"}, 201)
	hard := time.Now().Add(7 * time.Minute).UTC().Truncate(time.Microsecond)
	initialDelete := time.Now().Add(time.Minute).UTC().Truncate(time.Microsecond)
	create := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "sandbox", 0,
		map[string]any{"project_id": project["project_id"], "template_id": "template-1",
			"lifecycle_policy": map[string]any{"hard_expires_at": hard, "delete_at": initialDelete}}, 202)
	requireRuntimeOperation(t, server, token, create)
	id := create["resource_id"].(string)
	sandbox := "/api/v1/sandboxes/" + id
	current := requestJSON(t, server, "GET", sandbox, token, "", 0, nil, 200)
	observed := requestJSON(t, server, "GET", sandbox+"/readiness", token, "", 0, nil, 200)
	readTime := func(response map[string]any, key string, expected time.Time) {
		t.Helper()
		value, _ := response[key].(string)
		got, err := time.Parse(time.RFC3339Nano, value)
		if err != nil || !got.Equal(expected) {
			t.Fatalf("%s=%v, want %s", key, response[key], expected)
		}
	}
	readTime(observed, "delete_at", initialDelete)
	version := int(current["version"].(float64))
	requestJSON(t, server, "PATCH", sandbox+"/lifecycle-policy", outsider, "other", version,
		map[string]any{"policy": map[string]any{"delete_at": nil}}, 404)
	requestJSON(t, server, "PATCH", sandbox+"/lifecycle-policy", memberKey, "member", version,
		map[string]any{"policy": map[string]any{"delete_at": nil}}, 403)
	requestJSON(t, server, "PATCH", sandbox+"/lifecycle-policy", token, "invalid", version,
		map[string]any{"policy": map[string]any{"delete_at": time.Now().Add(-time.Minute).UTC()}}, 400)
	removed := requestJSON(t, server, "PATCH", sandbox+"/lifecycle-policy", token, "clear", version,
		map[string]any{"policy": map[string]any{"delete_at": nil}}, 200)
	if observed := requestJSON(t, server, "GET", sandbox+"/readiness", token, "", 0, nil, 200); observed["delete_at"] != nil {
		t.Fatalf("deletion could not be cleared: %v", observed)
	}
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	deadline := time.Now().Add(7 * time.Second).UTC().Truncate(time.Microsecond)
	args := map[string]any{"sandbox_id": id, "idempotency_key": "new-delete", "expected_version": removed["version"],
		"policy": map[string]any{"delete_at": deadline, "warning_before_seconds": 10}}
	set := callMCP(t, ctx, mcp, "sandbox_set_lifecycle_policy", args, "ok", "")
	readTime(set, "hard_expires_at", hard)
	replay := callMCP(t, ctx, mcp, "sandbox_set_lifecycle_policy", args, "ok", "")
	if replay["version"] != set["version"] {
		t.Fatal("a duplicate policy update changed the persisted version")
	}
	stale := requestJSON(t, server, "PATCH", sandbox+"/lifecycle-policy", token, "old-version", version,
		map[string]any{"policy": map[string]any{"delete_at": nil}}, 409)
	if stale["code"] != "STALE_VERSION" {
		t.Fatalf("stale policy version returned %v", stale)
	}

	readiness, stopReadiness := context.WithTimeout(ctx, 5*time.Second)
	waitMatrixCondition(t, readiness, func() bool {
		state := requestJSON(t, server, "GET", sandbox+"/readiness", token, "", 0, nil, 200)
		readTime(state, "delete_at", deadline)
		return state["warned_at"] != nil
	})
	stopReadiness()
	requestJSON(t, server, "GET", sandbox+"/events", outsider, "", 0, nil, 404)
	if state := requestJSON(t, server, "GET", sandbox, token, "", 0, nil, 200); state["state"] != "RUNNING" {
		t.Fatalf("expiry warning changed compute state: %v", state)
	}
	waitMatrixCondition(t, ctx, func() bool {
		return requestJSON(t, server, "GET", sandbox, token, "", 0, nil, 200)["state"] == "DELETED"
	})
	result := requestJSON(t, server, "GET", sandbox+"/readiness", token, "", 0, nil, 200)
	evidence, ok := result["hard_expiry"].(map[string]any)
	if !ok || evidence["reason"] != "delete_at" || evidence["state"] != "DELETED" {
		t.Fatalf("missing scheduled deletion receipt: %v", result)
	}
	readTime(evidence, "deadline", deadline)
	events := requestJSON(t, server, "GET", sandbox+"/events?limit=50", token, "", 0, nil, 200)["items"].([]any)
	warnings, deletions := 0, 0
	for _, raw := range events {
		event := raw.(map[string]any)
		switch event["type"] {
		case "sandbox.expiration_warning":
			warnings++
		case "sandbox.scheduled_delete_due":
			deletions++
		}
	}
	if warnings != 1 || deletions != 1 {
		t.Fatalf("wanted one warning and one deletion, found %d and %d", warnings, deletions)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.deleteCalls != 1 || len(fixture.sandboxes) != 0 {
		t.Fatalf("provider deletion did not settle once: %d calls, %d resources", fixture.deleteCalls, len(fixture.sandboxes))
	}
}
