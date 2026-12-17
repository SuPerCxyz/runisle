package httpapi

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresKnowledgePrivateHistory(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh with a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, admin, err := server.Bootstrap(ctx, platform.NewID("history"), "History", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := server.Bootstrap(ctx, platform.NewID("outside"), "Other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	user, err := server.CreateUser(ctx, platform.Command{Actor: owner, Key: "editor", RequestID: "create-editor"}, "Editor", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, editor, err := server.IssueKey(ctx, platform.Command{Actor: owner, Key: "editor-key", RequestID: "issue-editor"}, user.ID, "editor", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	primary := requestJSON(t, server, "POST", "/api/v1/projects", admin, "project", 0, schema{"name": "Primary"}, 201)
	other := requestJSON(t, server, "POST", "/api/v1/projects", admin, "other", 0, schema{"name": "Other"}, 201)
	project, revision := primary["project_id"].(string), primary["project_revision_manifest_id"].(string)
	root := "/api/v1/projects/" + project + "/knowledge"
	if _, err := pool.Exec(ctx, `INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES($1,$2,$3,'editor')`, owner.TenantID, project, user.ID); err != nil {
		t.Fatal(err)
	}
	task := func(token, goal, key string, project schema) schema {
		session := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, key+"-session", 0,
			schema{"explicit_project_id": project["project_id"], "resume_mode": "new_from_saved_revision",
				"baseline": schema{"project_revision_manifest_id": project["project_revision_manifest_id"]}}, 200)
		return requestJSON(t, server, "POST", "/api/v1/agent-tasks", token, key+"-task", 0, schema{"project_id": project["project_id"],
			"session_id": session["session_id"], "goal": goal, "base_revision": project["project_revision_manifest_id"]}, 201)
	}
	adminTask := task(admin, "AdminOnlyHistory", "first", primary)
	editorTask := task(editor, "EditorOnlyHistory", "second", primary)
	otherTask := task(admin, "OtherProjectHistory", "other", other)
	if adminTask["workspace_ids"].([]any)[0] == otherTask["workspace_ids"].([]any)[0] {
		t.Fatal("two projects share a workspace")
	}
	sensitive := task(editor, "ExcludeThisGoal\nAuthorization:\n  Bearer placeholder", "secret", primary)
	legacy := connectMCP(t, ctx, mcpHTTP(server, editor), mcpapi.LegacyProtocol)
	build := func(token, key string) string {
		result := requestJSON(t, server, "POST", root+"/indexes", token, key, 1, schema{"revision": revision, "index_kinds": []string{"task_records"}}, 201)
		return result["resource_id"].(string)
	}
	search := func(token, term string) []any {
		return requestJSON(t, server, "GET", root+"/search?revision="+revision+"&query="+url.QueryEscape(term), token, "", 0, nil, 200)["items"].([]any)
	}
	build(admin, "owner-history")
	privateIndex := build(editor, "editor-history")
	if build(editor, "editor-history") != privateIndex {
		t.Fatal("same build key replaced a private index")
	}
	for _, token := range []string{admin, editor} {
		indexes := requestJSON(t, server, "GET", root+"/indexes", token, "", 0, nil, 200)["items"].([]any)
		if len(indexes) != 1 || len(search(token, "History")) != 1 || len(search(token, "ExcludeThisGoal")) != 0 {
			t.Fatal("private title, task goal, or project boundary leaked")
		}
	}
	if len(search(admin, "EditorOnlyHistory")) != 0 || len(search(editor, "AdminOnlyHistory")) != 0 || len(search(admin, "OtherProjectHistory")) != 0 {
		t.Fatal("task history escaped its owner or project")
	}
	masked := search(editor, sensitive["task_id"].(string))[0].(schema)
	if strings.TrimSpace(masked["excerpt"].(string)) != sensitive["state"] {
		t.Fatal("credential-bearing goal was retained")
	}
	item := search(editor, "EditorOnlyHistory")[0].(schema)
	if item["source_type"] != "task_record" || item["source_id"] != editorTask["task_id"] || item["stale"] != false {
		t.Fatal("wrong task reference")
	}
	entryPath := root + "/entries/" + item["entry_id"].(string)
	requestJSON(t, server, "GET", entryPath, admin, "", 0, nil, 404)
	requestJSON(t, server, "GET", entryPath, outside, "", 0, nil, 404)
	requestJSON(t, server, "GET", root+"/indexes", outside, "", 0, nil, 404)
	requestJSON(t, server, "GET", root+"/search?revision="+revision+"&query=History", outside, "", 0, nil, 404)
	requestJSON(t, server, "DELETE", root+"/indexes/"+privateIndex, admin, "deny-delete", 1, nil, 404)
	cancelOp := requestJSON(t, server, "POST", "/api/v1/agent-tasks/"+editorTask["task_id"].(string)+"/cancel", editor, "cancel-task",
		int(editorTask["version"].(float64)), schema{}, 202)
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	requireRuntimeOperation(t, server, editor, cancelOp)
	if requestJSON(t, server, "GET", entryPath, editor, "", 0, nil, 200)["stale"] != true {
		t.Fatal("task cancellation left an apparently current snapshot")
	}
	// An old index can contain fragments not recognizable as credentials in isolation.
	if _, err := pool.Exec(ctx, `UPDATE project_knowledge_indexes SET indexer_version='runisle-text-v1' WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, owner.TenantID, project, privateIndex); err != nil {
		t.Fatal(err)
	}
	requestJSON(t, server, "GET", entryPath, editor, "", 0, nil, 404)
	if len(search(editor, "EditorOnlyHistory")) != 0 || requestJSON(t, server, "GET", root+"/indexes", editor, "", 0, nil, 200)["items"].([]any)[0].(schema)["indexer_version"] != "runisle-text-v1" {
		t.Fatal("obsolete entry visible or rebuild metadata missing")
	}
	if requestJSON(t, server, "GET", root+"/indexes", admin, "", 0, nil, 200)["items"].([]any)[0].(schema)["index_id"] == privateIndex {
		t.Fatal("legacy private index metadata leaked")
	}
	rebuild := build(editor, "rebuild")
	if rebuild == privateIndex || len(search(editor, "EditorOnlyHistory")) != 1 {
		t.Fatal("rebuild failed")
	}
	requestJSON(t, server, "GET", entryPath, editor, "", 0, nil, 404)
	recent := search(editor, "EditorOnlyHistory")[0].(schema)
	if recent["source_revision_id"] == item["source_revision_id"] || recent["stale"] != false || !strings.HasPrefix(recent["excerpt"].(string), "cancelled ") {
		t.Fatal("rebuilt task summary is stale")
	}
	entryID := recent["entry_id"].(string)
	reference := schema{"project_id": project, "entry_id": entryID}
	callMCP(t, ctx, legacy, "project_knowledge_get", reference, "ok", "")
	if _, err := pool.Exec(ctx, `DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3`, owner.TenantID, project, user.ID); err != nil {
		t.Fatal(err)
	}
	callMCP(t, ctx, legacy, "project_knowledge_get", reference, "error", "NOT_FOUND")
	callMCP(t, ctx, legacy, "project_index_build", schema{"project_id": project, "revision": revision, "index_kinds": []string{"task_records"}, "idempotency_key": "rebuild"}, "error", "NOT_FOUND")
	requestJSON(t, server, "GET", root+"/indexes", editor, "", 0, nil, 404)
	requestJSON(t, server, "GET", root+"/entries/"+entryID, editor, "", 0, nil, 404)
	requestJSON(t, server, "GET", root+"/search?revision="+revision+"&query=History", editor, "", 0, nil, 404)
	if len(search(admin, "AdminOnlyHistory")) != 1 {
		t.Fatal("revocation affected unrelated authorized index")
	}
	regrant := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES($1,$2,$3,'editor')`, owner.TenantID, project, user.ID); err != nil {
			t.Fatal(err)
		}
	}
	regrant()
	args := schema{"project_id": project, "index_id": rebuild, "expected_version": 1, "idempotency_key": "delete-private"}
	drop := callMCP(t, ctx, legacy, "project_index_delete", args, "ok", "")
	if replay := requestJSON(t, server, "DELETE", root+"/indexes/"+rebuild, editor, "delete-private", 1, nil, 200); replay["operation_id"] != drop["operation_id"] {
		t.Fatal("the authorized editor could not replay a private index deletion")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3`, owner.TenantID, project, user.ID); err != nil {
		t.Fatal(err)
	}
	callMCP(t, ctx, legacy, "project_index_delete", args, "error", "NOT_FOUND")
	regrant()
	callMCP(t, ctx, legacy, "project_index_delete", args, "error", "NOT_FOUND")
	requestJSON(t, server, "DELETE", root+"/indexes/"+rebuild, editor, "delete-private", 1, nil, 404)
	t.Log("isolated two projects, two task owners and independent workspaces, hid legacy fragments, refreshed a cancelled task and rechecked revoked REST/MCP access")
}

// Index while a real TestRun dispatch is held, then check the very same
// citation against the terminal state and rebuild with its new version.
func observeKnowledgeTestRun(t *testing.T, server *testServer, token, project, revision string, initial schema) func(schema) {
	t.Helper()
	root := "/api/v1/projects/" + project + "/knowledge"
	runID := initial["test_run_id"].(string)
	index := func(run schema, key string) string {
		// Granting and revoking access to a report advances the project version.
		current := requestJSON(t, server, "GET", "/api/v1/projects/"+project, token, "", 0, nil, 200)
		if current["project_revision_manifest_id"] != revision {
			t.Fatal("source revision changed during report authorization")
		}
		version := int(current["version"].(float64))
		spec := schema{"revision": revision, "index_kinds": []string{"task_records"}}
		if version > 2 && key == "run-history-active" {
			before := requestJSON(t, server, "GET", root+"/indexes", token, "", 0, nil, 200)
			stale := requestJSON(t, server, "POST", root+"/indexes", token, "stale-report-access", 2, spec, 409)
			after := requestJSON(t, server, "GET", root+"/indexes", token, "", 0, nil, 200)
			if stale["code"] != "STALE_VERSION" || len(before["items"].([]any)) != len(after["items"].([]any)) {
				t.Fatal("stale project version published an index")
			}
		}
		requestJSON(t, server, "POST", root+"/indexes", token, key, version, spec, 201)
		results := requestJSON(t, server, "GET", root+"/search?revision="+revision+"&query="+runID, token, "", 0, nil, 200)["items"].([]any)
		if len(results) != 1 {
			t.Fatal("missing or duplicate run citation")
		}
		item := results[0].(schema)
		if item["source_type"] != "test_result" || item["source_id"] != runID || item["source_revision_id"] != fmt.Sprintf("version-%.0f", run["version"]) ||
			item["stale"] != false || !strings.Contains(item["excerpt"].(string), "outcome="+run["outcome"].(string)) || !strings.Contains(item["excerpt"].(string), "required_total=") {
			t.Fatal("incorrect test history version, summary or verdict")
		}
		return item["entry_id"].(string)
	}
	original := index(initial, "run-history-active")
	return func(final schema) {
		path := root + "/entries/" + original
		if requestJSON(t, server, "GET", path, token, "", 0, nil, 200)["stale"] != true {
			t.Fatal("test history did not become stale")
		}
		index(final, "run-history-terminal")
		requestJSON(t, server, "GET", path, token, "", 0, nil, 404)
		t.Log("in-flight test history marked stale, rebuilt cancelled result with its terminal version")
	}
}
