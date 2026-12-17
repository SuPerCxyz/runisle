package httpapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresSessionRESTMCP(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for Session tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Business sessions", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Outside", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	p := requestJSON(t, server, "POST", "/api/v1/projects", token, "a", 0, map[string]any{"name": "Shared title"}, 201)
	q := requestJSON(t, server, "POST", "/api/v1/projects", token, "b", 0, map[string]any{"name": "Shared title"}, 201)
	weak := requestJSON(t, server, "POST", "/api/v1/projects/resolve", token, "", 0,
		map[string]any{"hints": map[string]any{"project_name": "Shared title"}}, 200)
	if weak["status"] != "ambiguous" || weak["selected_project_id"] != nil || len(weak["candidates"].([]any)) != 2 {
		t.Fatal("same-name projects were given an automatic match")
	}
	strong := requestJSON(t, server, "POST", "/api/v1/projects/resolve", token, "", 0,
		map[string]any{"hints": map[string]any{"manifest_id": p["project_revision_manifest_id"]}}, 200)
	if strong["status"] != "matched" || strong["selected_project_id"] != p["project_id"] {
		t.Fatal("registered manifest did not resolve an authorized project")
	}
	noMatch := requestJSON(t, server, "POST", "/api/v1/projects/resolve", outsider, "", 0,
		map[string]any{"hints": map[string]any{"manifest_id": p["project_revision_manifest_id"]}}, 200)
	if noMatch["status"] != "not_found" {
		t.Fatal("project identity discovery crossed tenants")
	}
	open := map[string]any{"client_namespace": "test-ide", "external_session_ref": "opaque-reference",
		"explicit_project_id": p["project_id"], "resume_mode": "new_from_saved_revision",
		"baseline": map[string]any{"project_revision_manifest_id": p["project_revision_manifest_id"]}}
	requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "unregistered", 0, open, 403)
	requestJSON(t, server, "POST", "/api/v1/session-clients", token, "register", 0,
		map[string]any{"client_namespace": "test-ide"}, 201)
	result := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "open", 0, open, 200)
	if result["stage"] != "needs_environment_selection" || result["required_action"] != "configure_provider" ||
		result["guest_agent_ready"] != false || result["workspace_ready"] != false || result["image_ready"] != false || result["tools_ready"] != false {
		t.Fatal("platform Workspace preparation was confused with Guest readiness")
	}
	id := result["session_id"].(string)
	sessionPath := "/api/v1/sessions/" + id
	wsID := result["workspace_ids"].([]any)[0]
	wsPath := "/api/v1/workspaces/" + wsID.(string)
	qSource := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "q-source", 0, map[string]any{
		"project_id": q["project_id"], "base_revision": q["project_revision_manifest_id"], "name": "Q source",
	}, 201)
	qCheckpoint := requestJSON(t, server, "POST", "/api/v1/workspaces/"+qSource["workspace_id"].(string)+"/checkpoints", token, "q-checkpoint",
		int(qSource["version"].(float64)), map[string]any{"target_durability": "host_local"}, 201)
	for key, baseline := range []map[string]any{
		{"revision_id": q["project_revision_manifest_id"]},
		{"checkpoint_id": qCheckpoint["checkpoint_id"]},
	} {
		result := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, fmt.Sprintf("foreign-baseline-%d", key), 0,
			map[string]any{"session_id": id, "resume_mode": "new_from_saved_revision", "baseline": baseline}, 409)
		resolution := result["resolution"].(map[string]any)
		if resolution["reason"] != "BINDING_CONFLICT" || len(resolution["candidates"].([]any)) != 2 ||
			result["sync_plan_id"] != nil || len(result["workspace_ids"].([]any)) != 0 {
			t.Fatal("a saved baseline in another visible project modified the session")
		}
	}
	mixed := requestJSON(t, server, "POST", "/api/v1/projects/resolve", token, "", 0, map[string]any{"session_id": id,
		"hints": map[string]any{"manifest_id": p["project_revision_manifest_id"], "empty_project_manifest_id": q["project_revision_manifest_id"]}}, 200)
	if mixed["status"] != "binding_conflict" || len(mixed["candidates"].([]any)) != 2 {
		t.Fatal("verified references to two projects did not preserve both conflict candidates")
	}
	remote := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "no-git", 0,
		map[string]any{"session_id": id, "resume_mode": "new_from_remote_ref", "baseline": map[string]any{"remote_ref": "refs/heads/main"}}, 409)
	if remote["code"] != "SOURCE_REQUIRED" {
		t.Fatal("a project with no Git source accepted a remote-ref sync")
	}
	first := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.LegacyProtocol)
	open["idempotency_key"] = "open"
	replay := callMCP(t, ctx, first, "session_open", open, "needs_selection", "")
	if replay["session_id"] != id || replay["workspace_ids"].([]any)[0] != wsID {
		t.Fatal("cross-transport Session replay duplicated a business resource")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	open["idempotency_key"] = "open"
	again := callMCP(t, ctx, second, "session_open", open, "needs_selection", "")
	if again["session_id"] != id || again["workspace_ids"].([]any)[0] != wsID {
		t.Fatal("MCP protocol reconnection lost the persisted client alias or worktree")
	}
	open["idempotency_key"] = "independent"
	fork := callMCP(t, ctx, second, "session_open", open, "needs_selection", "")
	if fork["session_id"] != id || fork["workspace_ids"].([]any)[0] == wsID {
		t.Fatal("a new open of the same saved revision did not create an independent workspace")
	}
	list := callMCP(t, ctx, second, "session_list", map[string]any{"project_id": p["project_id"]}, "ok", "")
	if len(list["items"].([]any)) != 1 {
		t.Fatal("the project filter did not find one visible session")
	}
	observedSession := callMCP(t, ctx, second, "session_get", map[string]any{"session_id": id}, "ok", "")
	if observedSession["session_id"] != id || observedSession["binding_version"] != again["binding_version"] {
		t.Fatal("fresh MCP connection lost the active session or its project binding")
	}
	sessionWorkspaces := callMCP(t, ctx, second, "workspace_list", map[string]any{"session_id": id}, "ok", "")
	if len(sessionWorkspaces["items"].([]any)) != 2 {
		t.Fatal("the session filter did not find both independent workspaces")
	}
	if read, err := second.ReadResource(ctx, &mcp.ReadResourceParams{URI: "microvm://sessions/" + id}); err != nil || len(read.Contents) != 1 {
		t.Fatalf("session resource was not readable by its owner: %v", err)
	}
	outside := connectMCP(t, ctx, mcpHTTP(server, outsider), mcpapi.ModernProtocol)
	callMCP(t, ctx, outside, "session_get", map[string]any{"session_id": id}, "error", "NOT_FOUND")
	requestJSON(t, server, "GET", sessionPath, outsider, "", 0, nil, 404)
	member, err := server.CreateUser(ctx, platform.Command{Actor: owner, Key: "member", RequestID: "req-member"}, "Member", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, memberToken, err := server.IssueKey(ctx, platform.Command{Actor: owner, Key: "member-key", RequestID: "req-key"}, member.ID, "test", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requestJSON(t, server, "GET", sessionPath, memberToken, "", 0, nil, 404)

	lease := requestJSON(t, server, "POST", wsPath+"/lease", token, "lease", 0, map[string]any{"ttl_seconds": 90}, 200)
	dirty := []byte("preserve uncommitted bytes")
	digest := object(dirty)
	upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "dirty-upload", 0, map[string]any{"project_id": p["project_id"], "chunks": []platform.ObjectRef{digest}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, dirty, 204).Body.Close()
	beforeEdit := requestJSON(t, server, "PATCH", wsPath+"/files", token, "dirty-write", 0, map[string]any{
		"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"], "expected_generation": 0,
		"changes": []platform.FileChange{{Path: "draft.txt", File: &platform.File{SHA256: digest.SHA256, Size: digest.Size, Mode: 0600}}}}, 200)
	if beforeEdit["dirty_state"] != "dirty" {
		t.Fatal("PE-014 fixture was not dirty")
	}
	continueInput := map[string]any{"session_id": id, "resume_mode": "continue_workspace", "workspace_id": wsID}
	blocked := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "writer-busy", 0, continueInput, 409)
	if blocked["code"] != "WORKSPACE_BUSY" {
		t.Fatal("a second write-capable session passed an active writer")
	}
	requestJSON(t, server, "DELETE", wsPath+"/lease", token, "release", 0,
		map[string]any{"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"]}, 200)
	requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "resume", 0, continueInput, 200)

	delete(open, "idempotency_key")
	open["explicit_project_id"] = q["project_id"]
	open["baseline"] = map[string]any{"project_revision_manifest_id": q["project_revision_manifest_id"]}
	conflict := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "conflict", 0, open, 409)
	if conflict["resolution"].(map[string]any)["reason"] != "BINDING_CONFLICT" || conflict["required_action"] != "confirm_rebind" {
		t.Fatal("session_open did not require an explicit project binding change")
	}
	before := requestJSON(t, server, "GET", sessionPath, token, "", 0, nil, 200)
	bind := map[string]any{"session_id": id, "project_id": q["project_id"], "idempotency_key": "bind",
		"expected_binding_version": before["binding_version"]}
	switched := callMCP(t, ctx, second, "session_bind_project", bind, "ok", "")
	if switched["project_ids"].([]any)[0] != q["project_id"] || len(switched["workspace_ids"].([]any)) != 2 {
		t.Fatal("switch did not preserve the original workspace")
	}
	bind["idempotency_key"], bind["project_id"] = "stale", p["project_id"]
	callMCP(t, ctx, second, "session_bind_project", bind, "error", "STALE_VERSION")
	afterEdit := requestJSON(t, server, "GET", wsPath, token, "", 0, nil, 200)
	if afterEdit["dirty_state"] != "dirty" || afterEdit["current_generation"] != beforeEdit["current_generation"] || switched["binding_version"].(float64) != before["binding_version"].(float64)+1 {
		t.Fatal("PE-014 switch discarded draft or skipped binding CAS")
	}
	files, err := server.WorkspaceManifest(ctx, owner, wsID.(string))
	if err != nil || len(files) != 1 || files[0].SHA256 != digest.SHA256 {
		t.Fatal("PE-014 dirty content changed", err)
	}
	replaced, applied := 0, 0
	for _, entry := range requestJSON(t, server, "GET", "/api/v1/audit-logs?limit=100", token, "", 0, nil, 200)["items"].([]any) {
		ev := entry.(map[string]any)
		if ev["resource_id"] != id {
			continue
		}
		if ev["action"] == "session.project.unbind" && ev["outcome"] == "replaced" {
			replaced++
		}
		if ev["action"] == "session.project.bind" && ev["outcome"] == "applied" {
			applied++
		}
	}
	if replaced != 1 || applied != 2 {
		t.Fatal("PE-014 wrong session audit counts", replaced, applied)
	}
	t.Log("PE-014 binding advanced once; original dirty bytes and both audit records retained")

	// 两个绑定争用同一版本，且均不需要关闭旧工作区。
	versions := int(switched["binding_version"].(float64))
	start := make(chan struct{})
	results := make(chan int, 2)
	for index, projectID := range []any{p["project_id"], q["project_id"]} {
		go func() {
			<-start
			payload := fmt.Sprintf(`{"project_id":%q,"role":"auxiliary","expected_binding_version":%d}`, projectID, versions)
			req, err := http.NewRequestWithContext(ctx, "POST", server.URL+sessionPath+"/project-bindings", strings.NewReader(payload))
			if err != nil {
				results <- 0
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Idempotency-Key", fmt.Sprintf("race-%d", index))
			res, err := server.Client().Do(req)
			if err != nil {
				results <- 0
				return
			}
			defer res.Body.Close()
			results <- res.StatusCode
		}()
	}
	close(start)
	a, b := <-results, <-results
	if !((a == http.StatusOK && b == http.StatusConflict) || (b == http.StatusOK && a == http.StatusConflict)) {
		t.Fatalf("binding CAS yielded HTTP %d and %d", a, b)
	}

	requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "needs-sync", 0, map[string]any{
		"session_id": id, "explicit_project_id": q["project_id"], "resume_mode": "new_from_saved_revision", "baseline": map[string]any{"revision_id": "rev-unpublished"},
	}, 200)
	missing := callMCP(t, ctx, second, "session_open", map[string]any{
		"session_id": id, "explicit_project_id": q["project_id"], "resume_mode": "new_from_saved_revision", "idempotency_key": "needs-sync",
		"baseline": map[string]any{"revision_id": "rev-unpublished"},
	}, "needs_sync", "")
	plan := requestJSON(t, server, "GET", sessionPath+"/sync-plans/"+missing["sync_plan_id"].(string), token, "", 0, nil, 200)
	if plan["missing_revision_id"] != "rev-unpublished" || plan["project_id"] != q["project_id"] {
		t.Fatal("sync plan did not record the selected project and missing revision")
	}
	bindings := requestJSON(t, server, "GET", sessionPath+"/project-bindings", token, "", 0, nil, 200)
	unbound := requestJSON(t, server, "GET", sessionPath, token, "", 0, nil, 200)
	for index, item := range bindings["items"].([]any) {
		binding := item.(map[string]any)
		unbound = requestJSON(t, server, "DELETE", sessionPath+"/project-bindings/"+binding["binding_id"].(string),
			token, fmt.Sprintf("unbind-%d", index), int(unbound["binding_version"].(float64)), nil, 200)
	}
	if len(unbound["project_ids"].([]any)) != 0 || len(unbound["workspace_ids"].([]any)) != 2 {
		t.Fatal("unbind modified the workspace or retained the project link")
	}
	closed := requestJSON(t, server, "POST", sessionPath+"/close", token, "close", int(unbound["version"].(float64)), nil, 200)
	if closed["state"] != "closed" {
		t.Fatal("business session remained active")
	}
	prior := callMCP(t, ctx, second, "session_bind_project", map[string]any{"session_id": id, "project_id": q["project_id"],
		"idempotency_key": "bind", "expected_binding_version": before["binding_version"]}, "ok", "")
	if prior["version"] != switched["version"] || prior["state"] != "active" || prior["project_ids"].([]any)[0] != q["project_id"] {
		t.Fatal("binding replay returned current session state instead of the originally authorized result")
	}
	requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "after-close", 0, continueInput, 409)
	requestJSON(t, server, "GET", wsPath, token, "", 0, nil, 200)
}

func TestPostgresUnbindIdempotencyTargetsBinding(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for binding tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	_, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Change bindings", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	p := requestJSON(t, server, "POST", "/api/v1/projects", token, "a", 0, map[string]any{"name": "Project binding"}, 201)
	opened := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "open", 0, map[string]any{
		"resume_mode": "new_from_saved_revision", "baseline": map[string]any{"revision_id": p["project_revision_manifest_id"]},
	}, 200)
	id := opened["session_id"].(string)
	path := "/api/v1/sessions/" + id + "/project-bindings"
	bindingID := func() string {
		list := requestJSON(t, server, "GET", path, token, "", 0, nil, 200)
		return list["items"].([]any)[0].(map[string]any)["binding_id"].(string)
	}
	original := bindingID()
	version := int(opened["binding_version"].(float64))
	removed := requestJSON(t, server, "DELETE", path+"/"+original, token, "remove", version, nil, 200)
	requestJSON(t, server, "POST", path, token, "bind-again", 0,
		map[string]any{"project_id": p["project_id"], "expected_binding_version": removed["binding_version"]}, 200)
	replacement := bindingID()
	if replacement == original {
		t.Fatal("new binding did not have independent identity")
	}
	reused := requestJSON(t, server, "DELETE", path+"/"+replacement, token, "remove", version, nil, 409)
	if reused["code"] != "IDEMPOTENCY_CONFLICT" {
		t.Fatal("delete on a different binding replayed the original response")
	}
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	replay := callMCP(t, ctx, client, "session_unbind_project", map[string]any{"session_id": id,
		"project_id": p["project_id"], "expected_binding_version": version, "idempotency_key": "remove"}, "ok", "")
	if replay["version"] != removed["version"] || len(replay["project_ids"].([]any)) != 0 || bindingID() != replacement {
		t.Fatal("cross-transport replay did not preserve the original result and newer binding")
	}
}

func TestPostgresSessionCheckpointRestoreAndArchivedBinding(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for Session restore tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	_, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Restore sessions", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "Restore"}, 201)
	other := requestJSON(t, server, "POST", "/api/v1/projects", token, "other", 0, map[string]any{"name": "Other"}, 201)
	pid := project["project_id"].(string)
	revision := project["project_revision_manifest_id"].(string)
	source := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "saved-ws", 0, map[string]any{
		"project_id": pid, "base_revision": revision, "name": "Saved source",
	}, 201)
	sourcePath := "/api/v1/workspaces/" + source["workspace_id"].(string)
	content := []byte("保存的独立副本\n")
	ref := object(content)
	upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "snapshot-bytes", 0, map[string]any{
		"project_id": pid, "chunks": []platform.ObjectRef{ref},
	}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, content, 204).Body.Close()
	lease := requestJSON(t, server, "POST", sourcePath+"/lease", token, "write-lease", 0, map[string]int{"ttl_seconds": 90}, 200)
	fence := platform.WriteFence{LeaseID: lease["lease_id"].(string), Epoch: int64(lease["fencing_epoch"].(float64))}
	edit := requestJSON(t, server, "PATCH", sourcePath+"/files", token, "snapshot-edit", 0, platform.WorkspaceEdit{
		WriteFence: fence, ExpectedGeneration: 0,
		Changes: []platform.FileChange{{Path: "saved.txt", File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}}},
	}, 200)
	checkpoint := requestJSON(t, server, "POST", sourcePath+"/checkpoints", token, "checkpoint", int(edit["version"].(float64)),
		map[string]any{"target_durability": "host_local", "writer": fence}, 201)
	requestJSON(t, server, "DELETE", sourcePath+"/lease", token, "release", 0, fence, 200)
	open := map[string]any{"resume_mode": "new_from_saved_revision", "baseline": map[string]any{"checkpoint_id": checkpoint["checkpoint_id"]}}
	result := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "restore", 0, open, 200)
	id := result["session_id"].(string)
	resultWS := result["workspace_ids"].([]any)[0].(string)
	if resultWS == source["workspace_id"] {
		t.Fatal("session restore reused the checkpoint's writable source")
	}
	snapshot := requestJSON(t, server, "GET", "/api/v1/workspaces/"+resultWS, token, "", 0, nil, 200)
	body := []byte(fmt.Sprintf(`{"checkpoint_id":%q,"format":"tar"}`, snapshot["last_checkpoint_id"]))
	res := rawRequest(t, server, "POST", "/api/v1/workspaces/"+resultWS+"/exports", token, body, 200)
	defer res.Body.Close()
	archive, err := io.ReadAll(res.Body)
	if err != nil || !strings.Contains(string(archive), string(content)) || snapshot["dirty_state"] != "dirty" {
		t.Fatalf("restored workspace did not export saved bytes and dirty state: %v", err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	op := requestJSON(t, server, "POST", "/api/v1/projects/"+pid+"/archive", token, "archive-bound", int(project["version"].(float64)), nil, 202)
	requireRuntimeOperation(t, server, token, op)
	archived := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "after-archive", 0, map[string]any{
		"session_id": id, "resume_mode": "new_from_saved_revision", "baseline": map[string]any{"revision_id": other["project_revision_manifest_id"]},
	}, 409)
	if archived["resolution"].(map[string]any)["status"] != "binding_conflict" {
		t.Fatal("archived binding was silently changed")
	}
	previous := requestJSON(t, server, "GET", "/api/v1/sessions/"+id, token, "", 0, nil, 200)
	if len(previous["workspace_ids"].([]any)) != 1 || previous["project_ids"].([]any)[0] != pid {
		t.Fatal("the rejected open changed the archived session binding")
	}
}
