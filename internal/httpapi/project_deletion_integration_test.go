package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

// The clock is advanced only for this test's own synthetic rows.
func TestPostgresProjectDeletion(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("run scripts/test-control-plane.sh with an isolated database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	dir := filepath.Join(t.TempDir(), "objects")
	server, _ := startMCPObjectTest(t, ctx, dsn, dir)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("retention"), "Project retention", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, foreign, err := server.Bootstrap(ctx, platform.NewID("other"), "Other retention", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	command := func() platform.Command {
		return platform.Command{Actor: owner, RequestID: platform.NewID("req"), Key: platform.NewID("test")}
	}
	viewer, err := server.CreateUser(ctx, command(), "Read only", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	issue := func(user string) (string, string) {
		key, credential, err := server.IssueKey(ctx, command(), user, "Temporary access", time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return key.ID, credential
	}
	_, reader := issue(viewer.ID)
	_, alt := issue(owner.UserID)
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	stop := runFixtureWorker(ctx, server.Service)
	defer func() { stop() }()
	req := func(method, path, credential, key string, version int, payload any, status int) map[string]any {
		t.Helper()
		return requestJSON(t, server, method, "/api/v1"+path, credential, key, version, payload, status)
	}
	get := func(path string, status int) map[string]any {
		t.Helper()
		return req("GET", path, token, "", 0, nil, status)
	}
	create := func(key string) map[string]any {
		t.Helper()
		return req("POST", "/projects", token, key, 0, map[string]string{"name": key}, 201)
	}
	updateFixture := func(sql string, params ...any) {
		t.Helper()
		tag, err := conn.Exec(ctx, sql, append([]any{owner.TenantID}, params...)...)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("fixture update failed: %v (%d)", err, tag.RowsAffected())
		}
	}
	expire := func(id string) {
		t.Helper()
		updateFixture(`UPDATE project_retention_actions SET scheduled_at=now()-interval '1 second'-retention_days*interval '24 hours',
   purge_after=now()-interval '1 second' WHERE tenant_id=$1 AND project_id=$2 AND outcome='scheduled'`, id)
	}
	wait := func(path, outcome string, pending float64) map[string]any {
		t.Helper()
		for deadline := time.Now().Add(7 * time.Second); ; {
			view := get(path+"/deletion", 200)
			if view["outcome"] == outcome && view["pending_objects"] == pending {
				return view
			}
			if time.Now().After(deadline) {
				t.Fatalf("want %s pending %.0f, got state %v, outcome %v, pending %v", outcome, pending, view["state"], view["outcome"], view["pending_objects"])
			}
			time.Sleep(40 * time.Millisecond)
		}
	}
	project := create("delete-source")
	id := project["project_id"].(string)
	path := "/projects/" + id
	other := create("keep-shared")
	otherID := other["project_id"].(string)
	secret, shared := []byte("exclusive synthetic bytes"), []byte("both fixture projects")
	only := object(secret)
	common := object(shared)
	ticket := verifiedFileUpload(t, server, token, id, "exclusive", secret)
	verifiedFileUpload(t, server, token, id, "shared", shared)
	verifiedFileUpload(t, server, token, otherID, "owned", shared)
	publish := func(item map[string]any, key string, files ...platform.ObjectRef) string {
		t.Helper()
		base := item["project_revision_manifest_id"].(string)
		source := platform.SyncSource{SourceType: "directory", Name: "Seed", MountPath: "src", BaseRevisionID: &base}
		for i, ref := range files {
			source.Changes = append(source.Changes, platform.FileChange{Path: fmt.Sprintf("fixture%d.txt", i), File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}})
		}
		return req("POST", "/projects/"+item["project_id"].(string)+"/sync", token, key, 1, source, 201)["project_revision_manifest_id"].(string)
	}
	rev := publish(project, "sync-1", common, only)
	keepRev := publish(other, "sync-2", common)
	index := req("POST", path+"/knowledge/indexes", token, "build-fixture", 2, map[string]any{
		"revision": rev, "index_kinds": []string{"text"}}, 201)
	indexPath := path + "/knowledge/indexes/" + index["resource_id"].(string)
	indexDelete := req("DELETE", indexPath, token, "delete-fixture", 2, nil, 200)
	indexArgs := map[string]any{"project_id": id, "index_id": index["resource_id"], "idempotency_key": "delete-fixture", "expected_version": 2}
	if replay := callMCP(t, ctx, client, "project_index_delete", indexArgs, "ok", ""); replay["operation_id"] != indexDelete["operation_id"] {
		t.Fatal("REST delete was not replayed by MCP")
	}
	checkIndexHidden := func() {
		t.Helper()
		req("DELETE", indexPath, token, "delete-fixture", 2, nil, 404)
		callMCP(t, ctx, client, "project_index_delete", indexArgs, "error", "NOT_FOUND")
		get("/operations/"+indexDelete["operation_id"].(string), 404)
	}
	ws := req("POST", "/workspaces", token, "initial-work", 0, map[string]string{"name": "Workbench", "project_id": id, "base_revision": rev}, 201)
	workID := ws["workspace_id"].(string)
	work := "/workspaces/" + workID
	lease := req("POST", work+"/lease", token, "writer", 0, map[string]int{"ttl_seconds": 300}, 200)
	fence := platform.WriteFence{LeaseID: lease["lease_id"].(string), Epoch: int64(lease["fencing_epoch"].(float64))}
	checkpoint := req("POST", work+"/checkpoints", token, "checkpoint", int(lease["workspace_version"].(float64)), map[string]any{"target_durability": "host_local", "writer": fence}, 201)
	preview := func() map[string]any { t.Helper(); return get(path+"/deletion", 200) }
	if len(preview()["blockers"].([]any)) == 0 {
		t.Fatal("writer did not prevent deletion")
	}
	req("DELETE", work+"/lease", token, "release", 0, fence, 200)
	archived := req("POST", path+"/archive", token, "archive", 2, nil, 202)
	requireRuntimeOperation(t, server, token, archived)
	version := 3
	req("GET", path+"/deletion", foreign, "", 0, nil, 404)
	req("GET", path+"/deletion", reader, "", 0, nil, 403)
	req("DELETE", path, token, "bogus", version, map[string]any{"confirmed": true}, 400)
	req("DELETE", path, token, "no-grant", version, nil, 403)
	req("PUT", path+"/retention", token, "deny-zero", version, map[string]int{"retention_days": 0}, 400)
	if preview()["retention_days"] != float64(7) {
		t.Fatal("default retention missing")
	}
	req("PUT", path+"/retention", token, "short", version, map[string]int{"retention_days": 1}, 200)
	version++
	view := preview()
	inventory := view["inventory"].(map[string]any)
	if inventory["exclusive_bytes"] != float64(only.Size) || inventory["shared_bytes"] != float64(common.Size) || inventory["checkpoints"] != float64(1) || inventory["revisions"] != float64(2) || len(view["blockers"].([]any)) != 0 {
		t.Fatalf("unexpected retention inventory %v blockers %v", inventory, view["blockers"])
	}
	grants := path + "/deletion-grants"
	grant := func(who, key string) map[string]any {
		t.Helper()
		v := req("GET", path+"/deletion", who, "", 0, nil, 200)
		return req("POST", grants, who, key, version, map[string]any{"request_digest": v["request_digest"]}, 201)
	}
	args := map[string]any{"project_id": id, "expected_version": version, "idempotency_key": "delete"}
	args["confirmed"] = true
	callMCP(t, ctx, client, "project_delete", args, "error", "INVALID_ARGUMENT")
	delete(args, "confirmed")
	args["approval_token"] = "untrusted-client-input"
	callMCP(t, ctx, client, "project_delete", args, "error", "FORBIDDEN")
	delete(args, "approval_token")
	req("POST", grants, token, "stale-grant", version-1, map[string]any{"request_digest": view["request_digest"]}, 409)
	req("POST", grants, token, "wrong-digest", version, map[string]any{"request_digest": strings.Repeat("0", 64)}, 409)
	req("POST", grants, alt, "wrong-key", version, map[string]any{"request_digest": view["request_digest"]}, 409)
	revoke := grant(token, "revoke")
	req("DELETE", grants+"/"+revoke["grant_id"].(string), token, "revoke", version, nil, 200)
	req("DELETE", path, token, "revoked", version, nil, 403)
	expired := grant(token, "expired")
	updateFixture(`UPDATE operation_policy_grants SET expires_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, expired["grant_id"])
	req("DELETE", path, token, "expired", version, nil, 403)
	// Expiry after enqueue but before worker dispatch must leave an archive.
	stop()
	waiting := grant(token, "dispatch-expiry")
	held := req("DELETE", path, token, "wait-expiry", version, nil, 202)
	updateFixture(`UPDATE operation_policy_grants SET expires_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, waiting["grant_id"])
	stop = runFixtureWorker(ctx, server.Service)
	waitRuntimeOperation(t, server, token, held, "failed")
	if preview()["state"] != "archived" {
		t.Fatal("expired grant changed project state")
	}
	grant(token, "cancel-after-accept")
	req("DELETE", path, alt, "credential-bound", version, nil, 403)
	req("DELETE", path, reader, "viewer", version, nil, 403)
	req("DELETE", path, foreign, "wrong-tenant", version, nil, 404)
	accepted := callMCP(t, ctx, client, "project_delete", args, "accepted", "")
	requireRuntimeOperation(t, server, token, accepted)
	if req("DELETE", path, token, "delete", version, nil, 202)["operation_id"] != accepted["operation_id"] {
		t.Fatal("duplicate deletion")
	}
	req("DELETE", path, alt, "delete", version, nil, 409)
	version++
	if v := preview(); v["state"] != "deleting" || v["purge_after"] == nil || v["can_cancel"] != true {
		t.Fatal("missing reversible retention state")
	}
	checkIndexHidden()
	for _, target := range []string{work, path + "/revisions/" + rev, "/uploads/" + ticket, "/operations/" + archived["operation_id"].(string)} {
		get(target, 404)
	}
	req("POST", "/projects", token, "delete-source", 0, map[string]string{"name": "delete-source"}, 404)
	req("POST", work+"/lease", token, "writer", 0, map[string]int{"ttl_seconds": 300}, 404)
	callMCP(t, ctx, client, "workspace_get", map[string]any{"workspace_id": workID}, "error", "NOT_FOUND")
	req("POST", path+"/restore", token, "cancel", version, nil, 200)
	version++
	get(work, 200)
	get(path+"/revisions/"+rev, 200)
	req("DELETE", path, token, "reuse-consumed", version, nil, 403)
	keyID, revoked := issue(owner.UserID)
	grant(revoked, "revoked-late")
	op := req("DELETE", path, revoked, "revoke-later", version, nil, 202)
	requireRuntimeOperation(t, server, token, op)
	stop()
	version++
	if _, err = server.RevokeKey(ctx, command(), keyID); err != nil {
		t.Fatal(err)
	}
	expire(id)
	req("POST", path+"/restore", token, "past-deadline", version, nil, 409)
	stop = runFixtureWorker(ctx, server.Service)
	wait(path, "blocked", 0)
	req("POST", path+"/restore", token, "review-again", version, nil, 200)
	version++
	lateID, late := issue(owner.UserID)
	grant(late, "valid-grant")
	op = req("DELETE", path, late, "delete-final", version, nil, 202)
	requireRuntimeOperation(t, server, token, op)
	stop()
	updateFixture(`UPDATE api_keys SET expires_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, lateID)
	exclusivePath := filepath.Join(dir, owner.TenantID, only.SHA256)
	hold := exclusivePath + ".held"
	if err = os.Link(exclusivePath, hold); err != nil {
		t.Fatal(err)
	}
	expire(id)
	stop = runFixtureWorker(ctx, server.Service)
	wait(path, "purged", 1)
	deadline := time.Now().Add(5 * time.Second)
	for {
		var delayed bool
		if err = conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM project_object_gc WHERE tenant_id=$1 AND digest=$2 AND retry_after>clock_timestamp())`, owner.TenantID, only.SHA256).Scan(&delayed); err != nil {
			t.Fatal(err)
		}
		if delayed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("hardlink did not trigger retry")
		}
		time.Sleep(40 * time.Millisecond)
	}
	stop()
	if err = os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	updateFixture(`UPDATE project_object_gc SET retry_after=clock_timestamp() WHERE tenant_id=$1 AND digest=$2`, only.SHA256)
	stop = runFixtureWorker(ctx, server.Service)
	wait(path, "purged", 0)
	checkIndexHidden()
	get(path, 404)
	get(work, 404)
	get(path+"/revisions/"+rev, 404)
	get("/operations/"+op["operation_id"].(string), 200)
	req("POST", "/projects", token, "delete-source", 0, map[string]string{"name": "delete-source"}, 404)
	req("POST", path+"/restore", token, "cancel", 5, nil, 404)
	req("POST", path+"/restore", token, "new", version, nil, 409)
	req("GET", "/uploads/"+ticket, token, "", 0, nil, 404)
	if got := callMCP(t, ctx, client, "project_delete", args, "accepted", ""); got["operation_id"] != accepted["operation_id"] {
		t.Fatal("replay replaced delete receipt")
	}
	callMCP(t, ctx, client, "project_get", map[string]any{"project_id": id}, "error", "NOT_FOUND")
	if _, err = os.Stat(exclusivePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unreferenced bytes remain")
	}
	kept, err := os.ReadFile(filepath.Join(dir, owner.TenantID, common.SHA256))
	if err != nil || !bytes.Equal(kept, shared) {
		t.Fatal("shared content lost")
	}
	req("POST", "/workspaces", token, "remaining-project", 0, map[string]string{"name": "Restored", "project_id": otherID, "base_revision": keepRev}, 201)
	unknown := req("POST", "/uploads", token, "known-hash", 0, map[string]any{"project_id": otherID, "chunks": []platform.ObjectRef{only}}, 201)
	if unknown["required_upload_bytes"] != float64(only.Size) {
		t.Fatal("hash authorized content")
	}
	// A new co-owner arriving between approval and GC must never lose data.
	fresh := create("shared-before-sweep")
	freshID := fresh["project_id"].(string)
	source := "/projects/" + freshID
	later := []byte("becomes shared")
	verifiedFileUpload(t, server, token, freshID, "arriving", later)
	requireRuntimeOperation(t, server, token, req("POST", source+"/archive", token, "late-archive", 1, nil, 202))
	d := get(source+"/deletion", 200)
	req("POST", source+"/deletion-grants", token, "late-grant", 2, map[string]any{"request_digest": d["request_digest"]}, 201)
	requireRuntimeOperation(t, server, token, req("DELETE", source, token, "late-delete", 2, nil, 202))
	stop()
	verifiedFileUpload(t, server, token, otherID, "additional-owner", later)
	expire(freshID)
	stop = runFixtureWorker(ctx, server.Service)
	wait(source, "blocked", 0)
	if file, err := os.ReadFile(filepath.Join(dir, owner.TenantID, object(later).SHA256)); err != nil || !bytes.Equal(file, later) {
		t.Fatal("new co-owner lost content")
	}
	var history, detached, audited bool
	err = conn.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workspace_checkpoints WHERE tenant_id=$1 AND project_id=$2 AND id=$3),
 NOT EXISTS(SELECT 1 FROM project_objects WHERE tenant_id=$1 AND project_id=$2),
 EXISTS(SELECT 1 FROM audit_logs WHERE tenant_id=$1 AND action='project.purge' AND resource_id=$2 AND outcome='purged')`, owner.TenantID, id, checkpoint["checkpoint_id"]).Scan(&history, &detached, &audited)
	if err != nil || !history || !detached || !audited {
		t.Fatalf("history=%t detached=%t audited=%t err=%v", history, detached, audited, err)
	}
}
