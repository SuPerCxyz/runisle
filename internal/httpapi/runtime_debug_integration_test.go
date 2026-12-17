package httpapi

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"runisle/internal/guestdebug"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type debugGuestFixture struct {
	*sessionRuntimeFixture
	starts, actions, stops atomic.Int32
}

func (*debugGuestFixture) DebugAdapters() []string {
	return []string{guestdebug.Delve, guestdebug.Debugpy}
}
func (f *debugGuestFixture) Probe(ctx context.Context, ref runtime.Ref, marker string) (runtime.Readiness, error) {
	verified, err := f.sessionRuntimeFixture.Probe(ctx, ref, marker)
	verified.DebugAdapters = []string{guestdebug.Debugpy}
	return verified, err
}

func (f *debugGuestFixture) GuestDebug(ctx context.Context, ref runtime.Ref, q guestdebug.Request) (guestdebug.View, error) {
	if _, err := f.Get(ctx, ref); err != nil {
		return guestdebug.View{}, err
	}
	switch q.Action {
	case "start":
		f.starts.Add(1)
		if q.Start.Program != "program.py" {
			return guestdebug.View{}, &runtime.Error{Status: 422, Code: "INVALID_DEBUG_PATH", Message: "Unverified program path."}
		}
	case "get":
		if q.IncludeVars {
			return guestdebug.View{State: "paused", Event: "breakpoint", Variables: []guestdebug.Variable{{Name: "answer", Value: "27"}}}, nil
		}
	case "next":
		f.actions.Add(1)
		return guestdebug.View{State: "paused", Event: "step"}, nil
	case "stop":
		f.stops.Add(1)
		return guestdebug.View{State: "stopped", Event: "released"}, nil
	default:
		return guestdebug.View{}, &runtime.Error{Status: 400, Code: "INVALID_ARGUMENT"}
	}
	return guestdebug.View{State: "paused", Event: "breakpoint"}, nil
}

func TestPostgresDebugRESTMCP(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires the isolated PostgreSQL test database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("debug"), "Debug adapter", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	guest := &debugGuestFixture{sessionRuntimeFixture: &sessionRuntimeFixture{&taskGuestFixture{
		instances: make(map[string]runtime.Instance), roots: make(map[string]*os.Root), staging: t.TempDir(),
	}}}
	defer func() {
		for _, root := range guest.roots {
			if err := root.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "debug-host",
		TemplateRevisionID: "debug-template", BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: guest}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]string{"name": "Debug project"}, 201)
	ws := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "workspace", 0, map[string]any{
		"project_id": project["project_id"], "name": "Debugger", "base_revision": project["project_revision_manifest_id"],
	}, 201)
	created := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "sandbox", 0, map[string]any{
		"project_id": project["project_id"], "workspace_ids": []any{ws["workspace_id"]}, "template_id": "debug-template",
	}, 202)
	requireRuntimeOperation(t, server, token, created)
	sandbox := created["resource_id"].(string)
	path := "/api/v1/sandboxes/" + sandbox + "/debug-sessions"
	app := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.LegacyProtocol)
	input := map[string]any{"workspace_id": ws["workspace_id"], "program": "invalid.py", "working_dir": ".", "adapter": "debugpy"}
	for i := 0; i < 2; i++ {
		reply := requestJSON(t, server, "POST", path, token, "invalid-path", 0, input, 422)
		if reply["code"] != "INVALID_DEBUG_PATH" {
			t.Fatalf("unexpected rejection %v", reply)
		}
	}
	if guest.starts.Load() != 1 {
		t.Fatal("rejected program launched twice")
	}
	input["program"] = "program.py"
	requestJSON(t, server, "POST", path, token, "invalid-path", 0, input, 409)
	requestJSON(t, server, "POST", path, token, "stale", 999999, input, 409)
	input["adapter"] = "delve"
	requestJSON(t, server, "POST", path, token, "mismatch", 0, input, 422)
	input["adapter"] = "debugpy"
	args := map[string]any{"sandbox_id": sandbox, "workspace_id": ws["workspace_id"], "program": "program.py",
		"working_dir": ".", "adapter": "debugpy", "idempotency_key": "launch"}
	started := callMCP(t, ctx, app, "debug_session_start", args, "ok", "")
	id := started["debug_session_id"].(string)
	session := "/api/v1/debug-sessions/" + id
	if replay := requestJSON(t, server, "POST", path, token, "launch", 0, input, 201); replay["debug_session_id"] != id || guest.starts.Load() != 2 {
		t.Fatal("REST and MCP must reuse the same launch receipt")
	}
	requestJSON(t, server, "POST", path, token, "overlap", 0, input, 409)
	second := requestJSON(t, server, "POST", "/api/v1/users", token, "second", 0, map[string]any{"name": "Other admin", "role": "admin"}, 201)
	other := requestJSON(t, server, "POST", "/api/v1/api-keys", token, "other-key", 0, map[string]any{
		"user_id": second["user_id"], "name": "debug ownership", "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}, 201)["token"].(string)
	requestJSON(t, server, "GET", session+"?include_variables=true", other, "", 0, nil, 404)
	requestJSON(t, server, "DELETE", session, other, "denied", 0, nil, 404)
	requestJSON(t, server, "POST", session+"/actions", other, "denied", 0, map[string]any{"action": "next"}, 404)
	params := map[string]any{"debug_session_id": id, "include_variables": true}
	denied := connectMCP(t, ctx, mcpHTTP(server, other), mcpapi.LegacyProtocol)
	callMCP(t, ctx, denied, "debug_session_get", params, "error", "NOT_FOUND")
	if read := callMCP(t, ctx, app, "debug_session_get", params, "ok", ""); len(read["variables"].([]any)) != 1 {
		t.Fatal("authorized variables missing")
	}
	callMCP(t, ctx, app, "debug_session_action", map[string]any{"debug_session_id": id, "idempotency_key": "advance", "action": "next"}, "ok", "")
	requestJSON(t, server, "POST", session+"/actions", token, "advance", 0, map[string]any{"action": "next"}, 200)
	if guest.actions.Load() != 1 {
		t.Fatal("step was not idempotent")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `UPDATE runtime_debug_sessions SET deadline_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, owner.TenantID, id); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		ended := requestJSON(t, server, "GET", session, token, "", 0, nil, 200)
		if ended["state"] != "failed" || ended["last_event"] != "expired" || ended["variables"] != nil {
			t.Fatal("expired debugger reported live or cleaned")
		}
	}
	requestJSON(t, server, "POST", session+"/actions", token, "expired", 0, map[string]any{"action": "next"}, 409)
	next := requestJSON(t, server, "POST", path, token, "fresh", 0, input, 201)
	if next["debug_session_id"] == id || guest.starts.Load() != 3 || guest.actions.Load() != 1 {
		t.Fatal("expiry did not fence the old debugger")
	}
	op := callMCP(t, ctx, app, "debug_session_stop", map[string]any{"debug_session_id": id, "idempotency_key": "stop"}, "accepted", "")
	requireRuntimeOperation(t, server, token, op)
	end := requestJSON(t, server, "DELETE", session, token, "stop-replay", 0, nil, 202)
	if end["operation_id"] != op["operation_id"] || guest.stops.Load() != 1 {
		t.Fatal("cleanup was not idempotent")
	}
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", "/api/v1/debug-sessions/"+next["debug_session_id"].(string), token, "stop-second", 0, nil, 202))
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", "/api/v1/sandboxes/"+sandbox, token, "sandbox-cleanup", 0, map[string]any{}, 202))
}
