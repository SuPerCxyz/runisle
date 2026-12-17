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
	"runisle/internal/runtime"
)

type inactivityFixture struct{ *savedFileFixture }

func (*inactivityFixture) AllowsGracefulStop() bool { return true }
func (f *inactivityFixture) GracefulStop(ctx context.Context, ref runtime.Ref) error {
	if err := f.Kill(ctx, ref); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.instances[ref.ID]
	b.GracefulShutdown = true
	f.instances[ref.ID] = b
	return nil
}
func (f *inactivityFixture) Exec(ctx context.Context, ref runtime.Ref, in runtime.Command) (runtime.Exit, error) {
	if in.Executable != "/bin/sleep" {
		return f.taskGuestFixture.Exec(ctx, ref, in)
	}
	select {
	case <-ctx.Done():
		return runtime.Exit{}, ctx.Err()
	case <-time.After(3200 * time.Millisecond):
		return runtime.Exit{Stdout: "done"}, nil
	}
}
func TestPostgresSandboxInactivity(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, admin, err := server.Bootstrap(ctx, platform.NewID("dual"), "Timers", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	guest := &inactivityFixture{&savedFileFixture{&protectedFileGuest{taskGuestFixture: &taskGuestFixture{instances: map[string]runtime.Instance{}}, root: root}}}
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "timer-host", TemplateRevisionID: "timer-template", BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: guest}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	sql := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", admin, "project", 0, map[string]any{"name": "Timers"}, 201)["project_id"].(string)
	editor := func(name string) (string, string) {
		user := requestJSON(t, server, "POST", "/api/v1/users", admin, name, 0, map[string]any{"name": name, "role": "member"}, 201)["user_id"].(string)
		sql("INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,'editor')", owner.TenantID, project, user)
		return user, requestJSON(t, server, "POST", "/api/v1/api-keys", admin, name+"key", 0, map[string]any{"user_id": user, "name": name, "expires_at": time.Now().Add(time.Hour)}, 201)["token"].(string)
	}
	user, token := editor("creator")
	_, other := editor("editor")
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	create := callMCP(t, ctx, client, "sandbox_create", map[string]any{"project_id": project, "template_id": "timer-template", "idempotency_key": "create", "lifecycle_policy": map[string]any{"max_runtime_seconds": 120, "idle_timeout_seconds": nil}}, "accepted", "")
	requireRuntimeOperation(t, server, token, create)
	id := create["resource_id"].(string)
	path := "/api/v1/sandboxes/" + id
	view := func(key string) map[string]any { return requestJSON(t, server, "GET", path, key, "", 0, nil, 200) }
	ver := func() int { return int(view(admin)["version"].(float64)) }
	budget := func(key string) map[string]any { return view(key)["runtime_budget"].(map[string]any) }
	patch := func(key, idem string, version int, settings map[string]any, status int) map[string]any {
		t.Helper()
		return requestJSON(t, server, "PATCH", path+"/lifecycle-policy", key, idem, version, map[string]any{"policy": settings}, status)
	}
	initial := budget(token)
	if initial["idle_shutdown_seconds"] != float64(1800) || initial["idle_delete_seconds"] != float64(259200) || initial["can_manage_inactivity"] != true {
		t.Fatal(initial)
	}
	list := requestJSON(t, server, "GET", "/api/v1/sandboxes", token, "", 0, nil, 200)["items"].([]any)
	if list[0].(map[string]any)["runtime_budget"].(map[string]any)["idle_delete_at"] != initial["idle_delete_at"] {
		t.Fatal("list mismatch")
	}
	off := map[string]any{"idle_shutdown_seconds": nil, "idle_delete_seconds": nil}
	v := ver()
	requestJSON(t, server, "GET", path, other, "", 0, nil, 404)
	patch(other, "other", v, off, 404)
	patch(token, "absolute", v, map[string]any{"delete_at": time.Now().Add(time.Hour)}, 403)
	requestJSON(t, server, "DELETE", path, token, "forbidden", v, map[string]any{}, 403)
	patch(admin, "admin", v, off, 200)
	patch(token, "stale", v, off, 409)
	patch(token, "conflict", ver(), map[string]any{"idle_shutdown_seconds": 3, "idle_delete_seconds": 2}, 400)
	legacy := map[string]any{"idle_action": "stop", "idle_timeout_seconds": 600}
	patch(other, "legacy-denied", ver(), legacy, 404)
	patch(token, "legacy", ver(), legacy, 200)
	if got := budget(token); got["inactivity_policy_enabled"] != false || got["idle_delete_seconds"] != nil || got["idle_action"] != "stop" {
		t.Fatal("legacy transition failed")
	}
	patch(admin, "legacy-delete", ver(), map[string]any{"idle_action": "delete", "idle_timeout_seconds": 600}, 200)
	patch(token, "cannot-cancel-admin-delete", ver(), off, 403)
	patch(admin, "restore-dual", ver(), map[string]any{"idle_delete_seconds": 259200}, 200)
	patch(token, "empty-old-form", ver(), map[string]any{"idle_timeout_seconds": nil}, 200)
	if got := budget(token); got["inactivity_policy_enabled"] != true || got["idle_shutdown_seconds"] != float64(1800) || got["idle_delete_seconds"] != float64(259200) {
		t.Fatal("restore via explicit setting failed")
	}
	patch(token, "legacy-again", ver(), legacy, 200)
	patch(token, "dual-again", ver(), off, 200)
	sql("UPDATE project_members SET role='viewer' WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3", owner.TenantID, project, user)
	patch(token, "revoked", ver(), off, 403)
	sql("UPDATE project_members SET role='editor' WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3", owner.TenantID, project, user)
	if err := root.WriteFile("file.txt", []byte("persist"), 0600); err != nil {
		t.Fatal(err)
	}
	saved := callMCP(t, ctx, client, "sandbox_artifact_save", map[string]any{"sandbox_id": id, "path": "file.txt", "idempotency_key": "save"}, "ok", "")
	args := map[string]any{"sandbox_id": id, "expected_version": ver(), "idempotency_key": "short", "policy": map[string]any{"idle_shutdown_seconds": 2, "idle_delete_seconds": 30}}
	updated := callMCP(t, ctx, client, "sandbox_set_lifecycle_policy", args, "ok", "")
	replay := callMCP(t, ctx, client, "sandbox_set_lifecycle_policy", args, "ok", "")
	if updated["version"] != replay["version"] || budget(token)["last_activity_at"] != initial["last_activity_at"] {
		t.Fatal("replay or policy moved clock")
	}
	run := requestJSON(t, server, "POST", path+"/exec", token, "sleep", 0, map[string]any{"executable": "/bin/sleep", "args": []string{"3"}, "working_dir": "/workspace", "timeout_seconds": 10}, 202)
	requireRuntimeOperation(t, server, token, run)
	end := budget(token)
	last, err := time.Parse(time.RFC3339Nano, end["last_activity_at"].(string))
	if err != nil || time.Since(last) > 2*time.Second || view(token)["state"] != "RUNNING" {
		t.Fatal("active command stopped or failed to refresh")
	}
	wait := func(state string) {
		t.Helper()
		until := time.Now().Add(9 * time.Second)
		for time.Now().Before(until) {
			if view(token)["state"] == state {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("expected %s got %v", state, view(token)["state"])
	}
	wait("STOPPED")
	stopped := budget(token)
	if stopped["last_activity_at"] != end["last_activity_at"] || stopped["idle_delete_at"] != end["idle_delete_at"] || stopped["idle_shutdown_at"] != nil {
		t.Fatal("stop moved clock")
	}
	patch(token, "disable-stop", ver(), map[string]any{"idle_shutdown_seconds": nil}, 200)
	// Isolated DB only: represent a stopped instance whose previous boot window ended.
	sql("UPDATE runtime_sandboxes SET hard_expires_at=clock_timestamp()-interval '11 minutes' WHERE tenant_id=$1 AND id=$2", owner.TenantID, id)
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "POST", path+"/start", token, "restart", ver(), map[string]any{}, 202))
	started := view(token)
	deadline, err := time.Parse(time.RFC3339Nano, started["hard_expires_at"].(string))
	if err != nil || time.Until(deadline) < 23*time.Hour || time.Until(deadline) > 24*time.Hour || budget(token)["last_activity_at"] == end["last_activity_at"] {
		t.Fatal("cold boot limit or activity")
	}
	patch(admin, "reset", ver(), map[string]any{"idle_shutdown_seconds": 1800, "idle_delete_seconds": 259200}, 200)
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "POST", path+"/stop", token, "stop", ver(), map[string]any{}, 202))
	patch(token, "shorten", ver(), map[string]any{"idle_shutdown_seconds": nil, "idle_delete_seconds": 1}, 200)
	wait("DELETED")
	got := callMCP(t, ctx, client, "sandbox_artifact_read", map[string]any{"artifact_id": saved["artifact_id"]}, "ok", "")
	if got["content"] != "cGVyc2lzdA==" {
		t.Fatal("lost artifact")
	}
}
