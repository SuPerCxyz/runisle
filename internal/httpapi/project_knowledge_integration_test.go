package httpapi

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresProjectKnowledgeRevisionsAndRevocation(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for project knowledge tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("knowledge"), "Knowledge", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := server.CreateUser(ctx, platform.Command{Actor: owner, Key: "editor", RequestID: "editor-request"}, "Reader", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, readerToken, err := server.IssueKey(ctx, platform.Command{Actor: owner, Key: "reader-key", RequestID: "reader-key"}, reader.ID,
		"reader", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "knowledge-project", 0, map[string]string{"name": "Source version"}, 201)
	id, old := project["project_id"].(string), project["project_revision_manifest_id"].(string)
	api := "/api/v1/projects/" + id
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES($1,$2,$3,'editor')`,
		owner.TenantID, id, reader.ID); err != nil {
		t.Fatal(err)
	}
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	readerMCP := connectMCP(t, ctx, mcpHTTP(server, readerToken), mcpapi.LegacyProtocol)
	changes := []platform.FileChange{}
	for name, data := range map[string][]byte{"example.go": []byte("package fixture\n\nfunc ProvenanceValue() {}\n"),
		"README.md": []byte("# Durable description\nfixture paragraph"), "go.mod": []byte("module example.invalid/fixture\n\ngo 1.26\n"),
		".env": []byte("isolated-marker"), "secrets/client.txt": []byte("excludedpath"), "credential.txt": []byte(`password = "FixturePasswordDoNotIndex"`),
		"unquoted.txt": []byte("password=ExclusionMarker"),
		"headers.txt":  []byte(strings.Repeat("unrelated line\n", 23) + "Authorization:\n SplitBoundaryMarker"),
		"cookies.txt":  []byte("CookiePathMarker"),
		"binary.go":    {0x00, 0x01, 0x02}} {
		ref := object(data)
		up := requestJSON(t, server, "POST", "/api/v1/uploads", token, "input-"+name, 0,
			map[string]any{"project_id": id, "chunks": []platform.ObjectRef{ref}}, 201)
		rawRequest(t, server, "PUT", "/api/v1/uploads/"+up["upload_id"].(string)+"/chunks/0", token, data, 204).Body.Close()
		changes = append(changes, platform.FileChange{Path: name, File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0600}})
	}
	published := requestJSON(t, server, "POST", api+"/sync", token, "publish", 1,
		platform.SyncSource{SourceType: "directory", Name: "Code", MountPath: ".", BaseRevisionID: &old, Changes: changes}, 201)
	revision, source := published["project_revision_manifest_id"].(string), published["source_id"].(string)
	root := api + "/knowledge"
	build := requestJSON(t, server, "POST", root+"/indexes", token, "index-v1", 2, map[string]any{
		"revision": revision, "index_kinds": []string{"symbols", "documents", "dependencies", "text"}}, 201)
	if build["state"] != "succeeded" {
		t.Fatal("index did not reach a durable state")
	}
	search := func(term string) map[string]any {
		return callMCP(t, ctx, readerMCP, "project_knowledge_search", map[string]any{"project_id": id, "revision": revision, "query": term}, "ok", "")
	}
	result := search("ProvenanceValue")
	if len(result["items"].([]any)) != 2 {
		t.Fatal("Go declaration and source excerpt were not indexed")
	}
	entry := result["items"].([]any)[0].(map[string]any)
	mcpEntry := callMCP(t, ctx, readerMCP, "project_knowledge_get", map[string]any{"project_id": id, "entry_id": entry["entry_id"]}, "ok", "")
	if mcpEntry["source_revision_id"] != entry["source_revision_id"] || mcpEntry["path"] != entry["path"] {
		t.Fatal("knowledge lookup lost frozen source provenance")
	}
	if entry["source_type"] != "source_code" || entry["source_id"] != source || entry["source_revision_id"] != published["source_revision_id"] ||
		entry["stale"] != false || entry["path"] != "example.go" || entry["checkpoint_id"] != nil {
		t.Fatalf("wrong frozen source evidence: %v", entry)
	}
	for _, term := range []string{"ExclusionMarker", "SplitBoundaryMarker", "CookiePathMarker", "isolated-marker", "FixturePasswordDoNotIndex", "excludedpath", ".env", "binary.go"} {
		if len(search(term)["items"].([]any)) != 0 {
			t.Fatalf("secret/binary path or body was indexed: %q", term)
		}
	}
	req := search("go 1.26")["items"].([]any)
	if len(req) != 1 || req[0].(map[string]any)["source_type"] != "dependency_manifest" {
		t.Fatal("index omitted the dependency manifest")
	}

	second := requestJSON(t, server, "POST", api+"/sync", token, "change-project", 2,
		platform.SyncSource{SourceType: "directory", SourceID: source, MountPath: ".", BaseRevisionID: &revision,
			Changes: []platform.FileChange{{Path: "README.md", Delete: true}}}, 201)
	next := second["project_revision_manifest_id"].(string)
	oldEntry := requestJSON(t, server, "GET", root+"/entries/"+entry["entry_id"].(string), readerToken, "", 0, nil, 200)
	if oldEntry["stale"] != true || oldEntry["revision"] != revision {
		t.Fatal("published revision did not mark old index stale")
	}

	session := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "knowledge-session", 0,
		map[string]any{"explicit_project_id": id, "resume_mode": "new_from_saved_revision",
			"baseline": map[string]any{"project_revision_manifest_id": next}}, 200)
	task := callMCP(t, ctx, mcp, "agent_task_create", map[string]any{"project_id": id, "session_id": session["session_id"],
		"goal": "preserve task evidence", "base_revision": next, "idempotency_key": "task"}, "ok", "")
	ws := task["workspace_ids"].([]any)[0].(string)
	digest := object([]byte("Checkpoint contains dirty workspace evidence"))
	up := requestJSON(t, server, "POST", "/api/v1/uploads", token, "private-upload", 0,
		map[string]any{"project_id": id, "chunks": []platform.ObjectRef{digest}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+up["upload_id"].(string)+"/chunks/0", token, []byte("Checkpoint contains dirty workspace evidence"), 204).Body.Close()
	wsPath := "/api/v1/workspaces/" + ws
	lease := requestJSON(t, server, "POST", wsPath+"/lease", token, "private-lease", 0, map[string]int{"ttl_seconds": 60}, 200)
	fence := map[string]any{"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"]}
	edit := requestJSON(t, server, "PATCH", wsPath+"/files", token, "private-write", 0, map[string]any{
		"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"], "expected_generation": 0,
		"changes": []platform.FileChange{{Path: "dirty.md", File: &platform.File{SHA256: digest.SHA256, Size: digest.Size, Mode: 0600}}},
	}, 200)
	cp := requestJSON(t, server, "POST", wsPath+"/checkpoints", token, "private-save", int(edit["version"].(float64)),
		map[string]any{"target_durability": "host_local", "writer": fence}, 201)["checkpoint_id"]
	changeIndex := callMCP(t, ctx, mcp, "project_index_build", map[string]any{"project_id": id, "revision": next, "index_kinds": []string{"text"},
		"workspace_id": ws, "checkpoint_id": cp, "idempotency_key": "private-index"}, "ok", "")
	if changeIndex["state"] != "succeeded" {
		t.Fatal("private checkpoint index was not persisted")
	}
	query := map[string]any{"project_id": id, "revision": next, "workspace_id": ws, "checkpoint_id": cp, "query": "dirty workspace"}
	private := callMCP(t, ctx, mcp, "project_knowledge_search", query, "ok", "")["items"].([]any)
	if len(private) != 1 || private[0].(map[string]any)["checkpoint_id"] != cp || private[0].(map[string]any)["content_sha256"] != digest.SHA256 {
		t.Fatal("dirty workspace result was not pinned to its checkpoint")
	}
	callMCP(t, ctx, readerMCP, "project_knowledge_search", query, "error", "NOT_FOUND")
	delete(query, "workspace_id")
	delete(query, "checkpoint_id")
	if len(callMCP(t, ctx, mcp, "project_knowledge_search", query, "ok", "")["items"].([]any)) != 0 {
		t.Fatal("private dirty checkpoint contaminated stable project search")
	}

	publicIndexes := requestJSON(t, server, "GET", root+"/indexes", readerToken, "", 0, nil, 200)["items"].([]any)
	ownerIndexes := requestJSON(t, server, "GET", root+"/indexes", token, "", 0, nil, 200)["items"].([]any)
	if len(publicIndexes) != 1 || len(ownerIndexes) != 2 {
		t.Fatal("index listing leaked a private checkpoint or failed to expose its current owner")
	}

	// Revocation hides both direct index entries and search while preserving access to other principals.
	if _, err := pool.Exec(ctx, `DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3`, owner.TenantID, id, reader.ID); err != nil {
		t.Fatal(err)
	}
	requestJSON(t, server, "GET", root+"/entries/"+entry["entry_id"].(string), readerToken, "", 0, nil, 404)
	callMCP(t, ctx, readerMCP, "project_knowledge_search", map[string]any{"project_id": id, "revision": revision, "query": "ProvenanceValue"}, "error", "NOT_FOUND")
	indexID := build["resource_id"].(string)
	callMCP(t, ctx, readerMCP, "project_knowledge_get", map[string]any{"project_id": id, "entry_id": entry["entry_id"]}, "error", "NOT_FOUND")
	deleted := callMCP(t, ctx, mcp, "project_index_delete", map[string]any{"project_id": id, "index_id": indexID, "expected_version": 3, "idempotency_key": "index-delete"}, "ok", "")
	replayed := requestJSON(t, server, "DELETE", root+"/indexes/"+indexID, token, "index-delete", 3, nil, 200)
	if replayed["operation_id"] != deleted["operation_id"] || deleted["state"] != "succeeded" {
		t.Fatal("knowledge deletion did not complete exactly once")
	}
	callMCP(t, ctx, mcp, "project_knowledge_get", map[string]any{"project_id": id, "entry_id": entry["entry_id"]}, "error", "NOT_FOUND")
	requestJSON(t, server, "GET", root+"/entries/"+entry["entry_id"].(string), token, "", 0, nil, 404)
	path := root + "/indexes/" + indexID
	args := map[string]any{"project_id": id, "index_id": indexID, "expected_version": 3, "idempotency_key": "index-delete"}
	requestJSON(t, server, "DELETE", path, token, "different-key", 3, nil, 404)
	requestJSON(t, server, "DELETE", path, token, "index-delete", 2, nil, 409)
	if replay := callMCP(t, ctx, mcp, "project_index_delete", args, "ok", ""); replay["operation_id"] != deleted["operation_id"] {
		t.Fatal("MCP did not replay the original delete receipt")
	}
	cmd := func(key string) platform.Command {
		return platform.Command{Actor: owner, Key: key, RequestID: platform.NewID("request")}
	}
	admin, err := server.CreateUser(ctx, cmd("reviewer"), "Secondary", "admin")
	if err != nil {
		t.Fatal(err)
	}
	for i, user := range []string{owner.UserID, admin.ID} {
		_, alternate, err := server.IssueKey(ctx, cmd("alternate-"+user), user, "Alternate", time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		req := connectMCP(t, ctx, mcpHTTP(server, alternate), mcpapi.LegacyProtocol)
		callMCP(t, ctx, req, "project_index_delete", args, "error", "NOT_FOUND")
		requestJSON(t, server, "DELETE", path, alternate, "index-delete", 3, nil, 404)
		if i == 1 {
			adminActor, err := server.Authenticate(ctx, alternate)
			if err != nil {
				t.Fatal(err)
			}
			for version, role := range []string{"viewer", "admin"} {
				command := cmd("membership-" + role)
				command.Actor = adminActor
				if _, err := server.SetRole(ctx, command, owner.UserID, version+1, role, nil); err != nil {
					t.Fatal(err)
				}
				if role == "viewer" {
					requestJSON(t, server, "DELETE", path, token, "index-delete", 3, nil, 403)
					callMCP(t, ctx, mcp, "project_index_delete", args, "error", "FORBIDDEN")
				}
			}
		}
	}
	callMCP(t, ctx, mcp, "project_index_delete", args, "error", "NOT_FOUND")
	requestJSON(t, server, "DELETE", path, token, "index-delete", 3, nil, 404)
	rebuilt := requestJSON(t, server, "POST", root+"/indexes", token, "rebuild", 3, map[string]any{
		"revision": revision, "index_kinds": []string{"symbols", "documents", "dependencies", "text"}}, 201)
	if rebuilt["resource_id"] == indexID {
		t.Fatal("replacement reused index identity")
	}
	args["index_id"] = rebuilt["resource_id"]
	callMCP(t, ctx, mcp, "project_index_delete", args, "error", "IDEMPOTENCY_CONFLICT")
	public := requestJSON(t, server, "GET", root+"/indexes", token, "", 0, nil, 200)
	if len(public["items"].([]any)) != 2 {
		t.Fatal("old delete grant removed the replacement index")
	}
}
