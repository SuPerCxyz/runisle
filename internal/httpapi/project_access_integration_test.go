package httpapi

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func changeTestGrant(t *testing.T, s *testServer, token, project, user, role, key string) int {
	t.Helper()
	base := "/api/v1/projects/" + project
	version := int(requestJSON(t, s, "GET", base+"/access", token, "", 0, nil, 200)["version"].(float64))
	route := base + "/members/" + user
	var receipt schema
	if role == "" {
		receipt = requestJSON(t, s, "DELETE", route, token, key, version, nil, 200)
	} else {
		receipt = requestJSON(t, s, "PATCH", route, token, key, version, schema{"role": role}, 200)
	}
	return int(receipt["version"].(float64))
}

func TestPostgresProjectAccess(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	s, _ := startMCPTest(t, ctx, dsn)
	admin, token, err := s.Bootstrap(ctx, platform.NewID("tenant"), "Authorizations", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	outside, foreign, err := s.Bootstrap(ctx, platform.NewID("tenant"), "Other", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	user := func(name, role string) (string, string) {
		u := requestJSON(t, s, "POST", "/api/v1/users", token, name, 0, schema{"name": name, "role": role}, 201)["user_id"].(string)
		k := requestJSON(t, s, "POST", "/api/v1/api-keys", token, name+"-key", 0, schema{"user_id": u, "name": "Access", "expires_at": time.Now().UTC().Add(time.Hour)}, 201)
		return u, k["token"].(string)
	}
	ownerID, owner := user("Owner", "member")
	editorID, person := user("Project member", "member")
	viewerID, reader := user("Tenant viewer", "viewer")
	p := requestJSON(t, s, "POST", "/api/v1/projects", owner, "new", 0, schema{"name": "Project access"}, 201)
	id := p["project_id"].(string)
	base := "/api/v1/projects/" + id
	access, grant := base+"/access", base+"/members/"
	read := func(path, k string, status int) schema {
		t.Helper()
		return requestJSON(t, s, "GET", path, k, "", 0, nil, status)
	}
	change := func(k, key, uid, role string, version, status int) schema {
		t.Helper()
		return requestJSON(t, s, "PATCH", grant+uid, k, key, version, schema{"role": role}, status)
	}
	const v = 1
	view := read(access, owner, 200)
	if view["role"] != "owner" || view["can_manage"] != true || view["owner_id"] != ownerID || len(view["items"].([]any)) != 0 {
		t.Fatal("owner access incorrect")
	}
	read(access, foreign, 404)
	read(access, person, 404)
	read(access+"?cursor=bad%20id", owner, 400)
	read(access+"?limit=201", owner, 400)
	read(access+"?tenant_id="+outside.TenantID, owner, 400)
	change(foreign, "cross", editorID, "viewer", v, 404)
	change(owner, "other-user", outside.UserID, "viewer", v, 404)
	change(person, "self", editorID, "editor", v, 404)
	change(owner, "bad-role", editorID, "admin", v, 400)
	change(owner, "missing-version", editorID, "editor", 0, 400)
	change(owner, "owner-immutable", ownerID, "viewer", v, 409)
	change(owner, "implicit-admin", admin.UserID, "editor", v, 409)
	change(owner, "no-elevation", viewerID, "editor", v, 409)
	change(owner, "assign", editorID, "editor", v, 200)
	change(owner, "stale", viewerID, "viewer", v, 409)
	change(owner, "duplicate", editorID, "editor", v+1, 409)
	change(owner, "assign", editorID, "viewer", v, 409)
	change(person, "delegate", viewerID, "viewer", v+1, 403)
	change(owner, "add-viewer", viewerID, "viewer", v+1, 200)
	first := read(access+"?limit=1", token, 200)
	second := read(access+"?limit=1&cursor="+first["next_cursor"].(string), owner, 200)
	if first["items"].([]any)[0].(schema)["user_id"] == second["items"].([]any)[0].(schema)["user_id"] || second["next_cursor"] != nil {
		t.Fatal("member list cursor duplicated an item")
	}
	for k, writable := range map[string]bool{person: true, reader: false} {
		page := read(access, k, 200)
		if page["can_write"] != writable || page["can_manage"] != false || page["owner_id"] != nil || len(page["items"].([]any)) != 0 {
			t.Fatal("project member got wrong capability or directory")
		}
	}
	client := connectMCP(t, ctx, mcpHTTP(s, person), mcpapi.ModernProtocol)
	callMCP(t, ctx, client, "project_get", schema{"project_id": id}, "ok", "")
	open := schema{"explicit_project_id": id, "resume_mode": "new_from_saved_revision", "baseline": schema{"revision_id": p["project_revision_manifest_id"]}}
	session := requestJSON(t, s, "POST", "/api/v1/sessions/open", person, "start", 0, open, 200)
	sid := session["session_id"].(string)
	wid := session["workspace_ids"].([]any)[0].(string)
	workspace := "/api/v1/workspaces/" + wid
	read(workspace, person, 200)
	rename := func(version, want int) {
		t.Helper()
		requestJSON(t, s, "PATCH", base, person, "edit", version, schema{"name": "Edited"}, want)
	}
	rename(3, 200)
	rename(3, 200)
	change(token, "downgrade", editorID, "viewer", 4, 200)
	rename(3, 403)
	if read(access, person, 200)["can_write"] != false {
		t.Fatal("downgrade not effective")
	}
	read(workspace, person, 200)
	changeTestGrant(t, s, owner, id, editorID, "", "remove")
	change(owner, "assign", editorID, "editor", v, 200)
	read(access, person, 404)
	read(base, person, 404)
	read(workspace, person, 404)
	callMCP(t, ctx, client, "project_get", schema{"project_id": id}, "error", "NOT_FOUND")
	requestJSON(t, s, "POST", "/api/v1/sessions/open", person, "start", 0, open, 404)
	masked := read("/api/v1/sessions/"+sid, person, 200)
	if len(masked["workspace_ids"].([]any)) != 0 || len(masked["project_ids"].([]any)) != 0 {
		t.Fatal("revoked session disclosed project data")
	}
	read(base, reader, 200)
	state := read(access, token, 200)
	if len(state["items"].([]any)) != 1 || int(state["version"].(float64)) != 6 {
		t.Fatal("replay duplicated historical grant")
	}
	var logs, events int
	if err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND action LIKE 'project.member.%' AND resource_id=$2||'/'||$3),
 (SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2 AND kind LIKE 'project.member.%' AND resource_id=$2)`, admin.TenantID, id, editorID).Scan(&logs, &events); err != nil || logs != 3 || events != 4 {
		t.Fatalf("audit or event count mismatch %d/%d: %v", logs, events, err)
	}
	// Membership changes that commit while another transaction waits on the project
	// must win against a cached permission and a stale idempotency receipt alike.
	changeTestGrant(t, s, token, id, editorID, "editor", "grant-again")
	actor, err := s.Authenticate(ctx, person)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT id FROM projects WHERE tenant_id=$1 AND id=$2 FOR NO KEY UPDATE`, admin.TenantID, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		name := "Edited"
		_, err := s.UpdateProject(ctx, platform.Command{Actor: actor, Key: "edit", RequestID: "blocked"}, id, 3, &name, nil)
		done <- err
	}()
	timer := time.NewTicker(10 * time.Millisecond)
	defer timer.Stop()
	for {
		var waiting bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("no lock wait")
		case err := <-done:
			t.Fatalf("update bypassed lock: %v", err)
		case <-timer.C:
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3`, admin.TenantID, id, editorID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE projects SET version=version+1 WHERE tenant_id=$1 AND id=$2`, admin.TenantID, id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var domain *platform.Error
	if err := <-done; !errors.As(err, &domain) || domain.Status != 404 {
		t.Fatalf("concurrent revocation failed: %v", err)
	}
	if _, err := db.Exec(ctx, `UPDATE projects SET state='archived',version=version+1 WHERE tenant_id=$1 AND id=$2`, admin.TenantID, id); err != nil {
		t.Fatal(err)
	}
	archived := read(access, owner, 200)
	if archived["can_write"] != false || archived["can_manage"] != true {
		t.Fatal("archived project capability")
	}
	change(owner, "archived", editorID, "viewer", int(archived["version"].(float64)), 409)
	changeTestGrant(t, s, owner, id, viewerID, "", "remove-archive")
	read(access, reader, 404)
}
