package httpapi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresMCPWorkspacePrepareRestoreExport(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	actor, token, err := server.Bootstrap(ctx, platform.NewID("ws-tools"), "Workspace tools", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("ws-tools"), "Other tenant", "Other owner")
	if err != nil {
		t.Fatal(err)
	}
	command := func(key string) platform.Command {
		return platform.Command{Actor: actor, RequestID: platform.NewID("req"), Key: key}
	}
	editor, err := server.CreateUser(ctx, command("editor"), "Project editor", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, editorToken, err := server.IssueKey(ctx, command("editor-key"), editor.ID, "Workspace editor", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	other := connectMCP(t, ctx, mcpHTTP(server, outsider), mcpapi.LegacyProtocol)
	const root = "/api/v1/workspaces"
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "Workspace tools"}, 201)
	projectID, revision := project["project_id"], project["project_revision_manifest_id"]
	if _, err := db.Exec(ctx, `INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES($1,$2,$3,'editor')`, actor.TenantID, projectID, editor.ID); err != nil {
		t.Fatal(err)
	}
	editorMCP := connectMCP(t, ctx, mcpHTTP(server, editorToken), mcpapi.LegacyProtocol)
	session := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "session", 0,
		map[string]any{"explicit_project_id": projectID, "resume_mode": "new_from_saved_revision",
			"baseline": map[string]any{"project_revision_manifest_id": revision}}, 200)
	prepare := map[string]any{"project_id": projectID, "mode": "fork_project_revision", "base_revision": revision,
		"session_id": session["session_id"], "expected_version": project["version"], "name": "Artifact source"}
	created := requestJSON(t, server, "POST", root+"/prepare", token, "prepare", 0, prepare, 201)
	prepare["idempotency_key"] = "prepare"
	replay := callMCP(t, ctx, client, "workspace_prepare", prepare, "ok", "")
	workspace := created["resource_id"].(string)
	if created["operation_id"] != replay["operation_id"] || replay["state"] != "succeeded" || workspace != replay["resource_id"] {
		t.Fatalf("REST and MCP did not return the same preparation: %v %v", created, replay)
	}
	callMCP(t, ctx, other, "workspace_prepare", prepare, "error", "NOT_FOUND")
	list := requestJSON(t, server, "GET", root+"?session_id="+session["session_id"].(string), token, "", 0, nil, 200)
	if len(list["items"].([]any)) != 2 {
		t.Fatalf("prepared workspace was not assigned to its business session: %v", list)
	}

	ws := root + "/" + workspace
	initial := requestJSON(t, server, "POST", ws+"/checkpoints", token, "initial-save", 1, map[string]any{"target_durability": "host_local"}, 201)
	original := []byte("first durable content\n")
	ref := object(original)
	upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "upload", 0,
		map[string]any{"project_id": projectID, "chunks": []platform.ObjectRef{ref}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, original, 204).Body.Close()
	lease := requestJSON(t, server, "POST", ws+"/lease", token, "lease", 0, map[string]any{"ttl_seconds": 60}, 200)
	fence := platform.WriteFence{LeaseID: lease["lease_id"].(string), Epoch: int64(lease["fencing_epoch"].(float64))}
	edit := map[string]any{"lease_id": fence.LeaseID, "fencing_epoch": fence.Epoch, "expected_generation": 0, "changes": []platform.FileChange{
		{Path: "测试.txt", File: &platform.File{Size: ref.Size, SHA256: ref.SHA256, Mode: 0755}},
		{Path: "link", File: &platform.File{LinkTarget: "测试.txt", Mode: 0777}},
		{Path: ".env", File: &platform.File{Size: ref.Size, SHA256: ref.SHA256, Mode: 0600}},
	}}
	current := requestJSON(t, server, "PATCH", ws+"/files", token, "edit", 0, edit, 200)
	saved := requestJSON(t, server, "POST", ws+"/checkpoints", token, "save", int(current["version"].(float64)),
		map[string]any{"target_durability": "host_local", "writer": fence}, 201)
	current = requestJSON(t, server, "GET", ws, token, "", 0, nil, 200)
	restore := map[string]any{"workspace_id": workspace, "checkpoint_id": initial["checkpoint_id"], "mode": "replace_current",
		"expected_version": current["version"], "idempotency_key": "replace"}
	callMCP(t, ctx, client, "workspace_restore", restore, "error", "WORKSPACE_BUSY")
	restore["mode"], restore["checkpoint_id"], restore["idempotency_key"] = "new_workspace", saved["checkpoint_id"], "copy"
	copied := callMCP(t, ctx, client, "workspace_restore", restore, "ok", "")
	if copied["resource_id"] == workspace || copied["result_checkpoint"].(map[string]any)["durability"] != "saved_local" {
		t.Fatalf("copy lacked its own saved checkpoint: %v", copied)
	}
	prepared := callMCP(t, ctx, client, "workspace_prepare", map[string]any{"project_id": projectID, "mode": "fork_checkpoint",
		"checkpoint_id": saved["checkpoint_id"], "idempotency_key": "fork-checkpoint"}, "ok", "")
	if prepared["resource_id"] == copied["resource_id"] || prepared["resource_id"] == workspace {
		t.Fatalf("checkpoint preparation reused another writable workspace: %v", prepared)
	}
	callMCP(t, ctx, client, "workspace_prepare", map[string]any{"project_id": projectID, "mode": "resume_specific",
		"workspace_id": workspace, "idempotency_key": "resume-while-busy"}, "error", "WORKSPACE_BUSY")
	edit["expected_generation"] = 1
	edit["changes"] = []platform.FileChange{{Path: "unsaved.txt", File: &platform.File{Size: ref.Size, SHA256: ref.SHA256, Mode: 0600}}}
	requestJSON(t, server, "PATCH", ws+"/files", token, "unsaved-edit", 0, edit, 200)
	released := requestJSON(t, server, "DELETE", ws+"/lease", token, "release", 0, fence, 200)
	resumed := callMCP(t, ctx, client, "workspace_prepare", map[string]any{"project_id": projectID, "mode": "resume_specific",
		"workspace_id": workspace, "idempotency_key": "resume"}, "ok", "")
	if resumed["resource_id"] != workspace {
		t.Fatal("resuming an unlocked workspace created a different workspace")
	}

	restore["mode"], restore["checkpoint_id"], restore["idempotency_key"] = "replace_current", initial["checkpoint_id"], "replace"
	callMCP(t, ctx, client, "workspace_restore", restore, "error", "STALE_VERSION")
	restore["expected_version"] = released["version"]
	callMCP(t, ctx, editorMCP, "workspace_restore", restore, "error", "FORBIDDEN")
	replaced := requestJSON(t, server, "POST", ws+"/restore", token, "replace", int(released["version"].(float64)),
		map[string]any{"checkpoint_id": initial["checkpoint_id"], "mode": "replace_current"}, 200)
	replayed := callMCP(t, ctx, client, "workspace_restore", restore, "ok", "")
	if replayed["operation_id"] != replaced["operation_id"] {
		t.Fatalf("MCP and REST did not share the replacement receipt: %v %v", replayed, replaced)
	}
	if replaced["resource_id"] != workspace || replaced["result_checkpoint"].(map[string]any)["checkpoint_generation"] != float64(3) {
		t.Fatalf("replacement did not publish a new generation: %v", replaced)
	}
	manifest := requestJSON(t, server, "GET", ws+"/files", token, "", 0, nil, 200)
	if len(manifest["files"].([]any)) != 0 {
		t.Fatalf("replacement did not recover the selected empty checkpoint: %v", manifest)
	}
	page := requestJSON(t, server, "GET", ws+"/checkpoints?limit=1", token, "", 0, nil, 200)
	if len(page["items"].([]any)) != 1 || page["next_cursor"] == nil {
		t.Fatalf("checkpoint history did not paginate: %v", page)
	}
	next := requestJSON(t, server, "GET", ws+"/checkpoints?limit=1&cursor="+page["next_cursor"].(string), token, "", 0, nil, 200)
	backup := next["items"].([]any)[0].(map[string]any)
	if backup["checkpoint_generation"] != float64(2) {
		t.Fatalf("replacement lost its preceding unsaved generation: %v", backup)
	}
	archiveInput := []byte(fmt.Sprintf(`{"format":"tar","checkpoint_id":%q}`, backup["checkpoint_id"]))
	backupTar := rawRequest(t, server, "POST", ws+"/exports", token, archiveInput, 200)
	bytesBackup, err := io.ReadAll(backupTar.Body)
	backupTar.Body.Close()
	if err != nil || !bytes.Contains(bytesBackup, []byte("unsaved.txt")) || bytes.Contains(bytesBackup, []byte(".env")) {
		t.Fatal("the prior unsaved generation was lost or the legacy tar route exported a secret path")
	}
	copyID := copied["resource_id"].(string)
	for _, format := range []string{"tar", "zip"} {
		input := map[string]any{"workspace_id": copyID, "format": format}
		artifact := callMCP(t, ctx, client, "workspace_export", input, "ok", "")
		if repeat := callMCP(t, ctx, client, "workspace_export", input, "ok", ""); !reflect.DeepEqual(repeat, artifact) {
			t.Fatalf("verified immutable export did not deduplicate: %v %v", artifact, repeat)
		}
		callMCP(t, ctx, other, "workspace_export", input, "error", "NOT_FOUND")
		path := root + "/" + copyID + "/exports/" + artifact["artifact_id"].(string)
		rawRequest(t, server, "GET", path, outsider, nil, 404).Body.Close()
		rawRequest(t, server, "GET", path, editorToken, nil, 404).Body.Close()
		contents := openWorkspaceArtifact(t, server, token, path, artifact)
		uri := artifact["download_uri"].(string)
		resource, err := client.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		if err != nil || len(resource.Contents) != 1 || !bytes.Equal(resource.Contents[0].Blob, contents) {
			t.Fatalf("MCP resource bytes differ from the REST download: %v", err)
		}
		_, err = other.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		checkMCPDenied(t, err)
		verifyWorkspaceArchive(t, contents, format, original)
		if _, err := db.Exec(ctx, "UPDATE workspace_export_artifacts SET expires_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2",
			actor.TenantID, artifact["artifact_id"]); err != nil {
			t.Fatal(err)
		}
		rawRequest(t, server, "GET", path, token, nil, 404).Body.Close()
		refreshed := callMCP(t, ctx, client, "workspace_export", input, "ok", "")
		if refreshed["artifact_id"] == artifact["artifact_id"] || refreshed["sha256"] != artifact["sha256"] {
			t.Fatalf("regeneration changed verified bytes or reused an expired ID: %v", refreshed)
		}
	}
}

func openWorkspaceArtifact(t *testing.T, server *testServer, token, path string, artifact map[string]any) []byte {
	t.Helper()
	result := rawRequest(t, server, "GET", path, token, nil, 200)
	defer result.Body.Close()
	contents, err := io.ReadAll(result.Body)
	if err != nil || artifact["size_bytes"] != float64(len(contents)) || artifact["sha256"] != object(contents).SHA256 ||
		result.ContentLength != int64(len(contents)) || result.Header.Get("Content-Disposition") == "" {
		t.Fatalf("download did not match the advertised size, digest or attachment headers: %v", err)
	}
	return contents
}

func verifyWorkspaceArchive(t *testing.T, data []byte, format string, content []byte) {
	t.Helper()
	if format == "tar" {
		stream := tar.NewReader(bytes.NewReader(data))
		link, err := stream.Next()
		if err != nil || link.Name != "link" || link.Linkname != "测试.txt" {
			t.Fatalf("tar did not preserve the expected symlink: %+v %v", link, err)
		}
		file, err := stream.Next()
		bytes, readErr := io.ReadAll(stream)
		if err != nil || readErr != nil || file.Name != "测试.txt" || file.Mode != 0755 || !reflect.DeepEqual(bytes, content) {
			t.Fatalf("tar did not preserve saved content and executable mode: %+v %v %v", file, err, readErr)
		}
		if _, err := stream.Next(); err != io.EOF {
			t.Fatal("tar included unexpected files")
		}
		return
	}
	stream, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(stream.File) != 2 {
		t.Fatalf("invalid or unfiltered ZIP: %v", err)
	}
	if link := stream.File[0]; link.Name != "link" || link.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("zip did not preserve symlink metadata: %+v", link.FileHeader)
	}
	body, err := stream.Open("测试.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	actual, err := io.ReadAll(body)
	if err != nil || !bytes.Equal(actual, content) || stream.File[1].Mode().Perm() != 0755 {
		t.Fatalf("zip did not preserve saved content and executable mode: %v", err)
	}
}
