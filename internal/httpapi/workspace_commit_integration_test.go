package httpapi

import (
	"context"
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"runisle/internal/connector"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresWorkspaceCommit(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	objects := filepath.Join(t.TempDir(), "objects")
	server, _ := startMCPObjectTest(t, ctx, dsn, objects)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Git commit", "负责人")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Other tenant", "Outside")
	if err != nil {
		t.Fatal(err)
	}
	command := func() platform.Command {
		return platform.Command{Actor: owner, Key: platform.NewID("key"), RequestID: platform.NewID("req")}
	}
	viewer, err := server.CreateUser(ctx, command(), "Viewer", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	_, reader, err := server.IssueKey(ctx, command(), viewer.ID, "Viewer", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	modern := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	legacy := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.LegacyProtocol)
	client, err := connector.NewClient(server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]string{"name": "Two repositories", "project_kind": "mixed"}, 201)
	id := project["project_id"].(string)
	src := t.TempDir()
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "user.name=Source", "-c", "user.email=source@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ALLOW_PROTOCOL=file"}
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture Git %s: %v %s", args[0], err, data)
		}
		return string(data)
	}
	git(src, "init", "--object-format=sha256", "-b", "main")
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("remove", "will be deleted")
	write("unchanged", "same")
	write("staged", "old")
	git(src, "add", ".")
	git(src, "commit", "-m", "fixture")
	baseHead := strings.TrimSpace(git(src, "rev-parse", "HEAD"))
	write("staged", "staged contents")
	git(src, "add", "staged")
	write("staged", "unstaged contents")
	if err := os.Remove(filepath.Join(src, "remove")); err != nil {
		t.Fatal(err)
	}
	write("--literal", "literal\x00bytes")
	if err := os.Mkdir(filepath.Join(src, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	write("sub/多行\n名字", "new file")
	if err := os.Symlink("--literal", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "fixture")
	if err := connector.ArchiveGit(ctx, src, archive, connector.Policy{}); err != nil {
		t.Fatal(err)
	}
	var revision, repo, other string
	for _, mount := range []string{"app", "ref"} {
		stage, err := client.StageGitArchive(ctx, connector.GitUpload{ProjectID: id, ConnectorID: "fixture", RepositoryRef: mount, ArchiveDir: archive, MountPath: mount, BaseRevision: revision})
		if err != nil {
			t.Fatal(err)
		}
		imported, err := client.ImportGitArchive(ctx, stage)
		if err != nil {
			t.Fatal(err)
		}
		revision = imported.SourceImport.RevisionID
		if mount == "app" {
			repo = imported.SourceImport.SourceID
		} else {
			other = imported.SourceImport.SourceID
		}
	}
	created := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "workspace", 0, map[string]string{"project_id": id, "base_revision": revision, "name": "Offline"}, 201)
	ws := created["workspace_id"].(string)
	path := "/api/v1/workspaces/" + ws
	read := func() map[string]any { return requestJSON(t, server, "GET", path+"/status", token, "", 0, nil, 200) }
	head := func(workspace map[string]any, i int) string {
		t.Helper()
		heads, ok := workspace["git_repositories"].([]any)
		if !ok || len(heads) != 2 {
			t.Fatal("expected the selected workspace's two Git heads")
		}
		return heads[i].(map[string]any)["head_oid"].(string)
	}
	if head(created, 0) != baseHead || head(created, 1) != baseHead {
		t.Fatal("HEADs not anchored to the imported archives")
	}
	body := map[string]any{"repository_id": repo, "message": "仅修改指定文件\n\nNo remote publication.", "expected_head": baseHead,
		"paths": []string{"app/remove", "app/--literal", "app/link", "app/sub/多行\n名字"}}
	refuse := func(key string, view int, code string) {
		t.Helper()
		got := requestJSON(t, server, "POST", path+"/commits", token, key, view, body, 409)
		if got["code"] != code {
			t.Fatalf("expected %s, got %v", code, got["code"])
		}
	}
	refuse("unsaved", 0, "CHECKPOINT_REQUIRED")
	checkpoint := requestJSON(t, server, "POST", path+"/checkpoints", token, "checkpoint", 1, map[string]string{"target_durability": "host_local"}, 201)
	lease := requestJSON(t, server, "POST", path+"/lease", token, "lease", 0, map[string]int{"ttl_seconds": 60}, 200)
	refuse("busy", 0, "WORKSPACE_BUSY")
	unlocked := requestJSON(t, server, "DELETE", path+"/lease", token, "release", 0, map[string]any{"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"]}, 200)
	version := int(unlocked["version"].(float64))
	refuse("stale", 1, "STALE_VERSION")
	for _, bad := range []string{"app/../ref/remove", "ref/remove", "app/.git/HEAD", "app/.env", "app/.ssh/id_rsa"} {
		requestJSON(t, server, "POST", path+"/commits", token, "bad", 0, map[string]any{"repository_id": repo, "message": "blocked", "expected_head": baseHead, "paths": []string{bad}}, 400)
	}
	requestJSON(t, server, "POST", path+"/commits", token, "missing", 0, map[string]any{"repository_id": "other", "message": "reject", "expected_head": baseHead}, 404)
	requestJSON(t, server, "POST", path+"/commits", outsider, "outside", 0, body, 404)
	requestJSON(t, server, "GET", "/api/v1/mcp/tools/workspace_commit", reader, "", 0, nil, 404)
	mcp := map[string]any{"workspace_id": ws, "idempotency_key": "selected", "repository_id": repo, "expected_head": baseHead,
		"expected_version": version, "message": body["message"], "paths": []string{"app/link", "app/remove", "app/sub/多行\n名字", "app/--literal"}}
	callMCP(t, ctx, connectMCP(t, ctx, mcpHTTP(server, reader), mcpapi.ModernProtocol), "workspace_commit", mcp, "error", "FORBIDDEN")
	callMCP(t, ctx, connectMCP(t, ctx, mcpHTTP(server, outsider), mcpapi.ModernProtocol), "workspace_commit", mcp, "error", "NOT_FOUND")
	pending := requestJSON(t, server, "POST", path+"/commits", token, "cancel-me", version, body, 202)
	canceled := requestJSON(t, server, "POST", "/api/v1/operations/"+pending["operation_id"].(string)+"/cancel", token, "cancel", 0, nil, 200)
	if canceled["state"] != "cancelled" || read()["last_checkpoint_id"] != checkpoint["checkpoint_id"] {
		t.Fatal("cancellation changed the workspace")
	}
	accepted := requestJSON(t, server, "POST", path+"/commits", token, "selected", version, body, 202)
	duplicate := callMCP(t, ctx, modern, "workspace_commit", mcp, "accepted", "")
	if duplicate["operation_id"] != accepted["operation_id"] {
		t.Fatal("REST/MCP replay changed the operation")
	}
	mcp["message"] = "different"
	callMCP(t, ctx, legacy, "workspace_commit", mcp, "error", "IDEMPOTENCY_CONFLICT")
	mcp["message"] = body["message"]
	competing := requestJSON(t, server, "POST", path+"/commits", token, "same-base", version, body, 202)
	defer runFixtureWorker(ctx, server.Service)()
	finish := func(op map[string]any, state string) map[string]any {
		t.Helper()
		waitRuntimeOperation(t, server, token, op, state)
		return callMCP(t, ctx, modern, "operation_get", map[string]any{"operation_id": op["operation_id"]}, "ok", "")
	}
	initial := finish(accepted, "succeeded")
	if finish(competing, "failed")["error_code"] != "STALE_VERSION" {
		t.Fatal("a stale worker changed the selected HEAD")
	}
	if callMCP(t, ctx, legacy, "workspace_commit", mcp, "accepted", "")["operation_id"] != accepted["operation_id"] {
		t.Fatal("completed replay created a second commit")
	}
	first := initial["resource_id"].(string)
	cp := initial["result_checkpoint"].(map[string]any)
	state := read()
	if first == baseHead || head(state, 0) != first || head(state, 1) != baseHead || cp["checkpoint_id"] != state["last_checkpoint_id"] || cp["project_revision_manifest_id"] != revision || state["current_generation"] != float64(1) {
		t.Fatal("the selected HEAD and immutable checkpoint did not advance together")
	}
	if cp["per_source_revisions"].([]any)[0].(map[string]any)["revision_id"] != first {
		t.Fatal("operation evidence omitted the committed Git object")
	}
	refuse("old-head", 0, "GIT_HEAD_CHANGED")
	status := callMCP(t, ctx, modern, "workspace_status", map[string]any{"workspace_id": ws}, "ok", "")
	proof := requestJSON(t, server, "GET", path+"/storage?checkpoint_id="+state["last_checkpoint_id"].(string), token, "", 0, nil, 200)
	if status["durability"] != "saved_local" || proof["recovery_state"] != "verified" || proof["verified_bytes"].(float64) <= 0 {
		t.Fatal("multi-repository Git pack recovery was not verified")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var digest string
	if err := pool.QueryRow(ctx, `SELECT coalesce(git_state#>>'{0,pack,chunks,0,sha256}',git_state#>>'{0,pack,sha256}') FROM workspace_checkpoints WHERE tenant_id=$1 AND id=$2`, owner.TenantID, state["last_checkpoint_id"]).Scan(&digest); err != nil || len(digest) != 64 || strings.Contains(digest, "/") {
		t.Fatal("bad Git pack reference", err)
	}
	packFile := filepath.Join(objects, owner.TenantID, digest)
	original, err := os.ReadFile(packFile)
	if err != nil || !strings.HasPrefix(string(original), "PACK") {
		t.Fatal("missing Git pack fixture", err)
	}
	broken := append([]byte(nil), original...)
	broken[0] = 0
	if err := os.WriteFile(packFile, broken, 0600); err != nil {
		t.Fatal(err)
	}
	damaged := requestJSON(t, server, "GET", path+"/storage?checkpoint_id="+state["last_checkpoint_id"].(string), token, "", 0, nil, 200)
	if damaged["recovery_state"] != "damaged" || damaged["verified_manifest_digest"] != nil {
		t.Fatal("invalid Git pack was not classified as damaged", damaged["recovery_state"])
	}
	if err := os.WriteFile(packFile, original, 0600); err != nil {
		t.Fatal(err)
	}
	sources := status["per_source_revisions"].([]any)
	if sources[0].(map[string]any)["revision_id"] != first || sources[1].(map[string]any)["repository_id"] != other {
		t.Fatal("MCP lost multi-repository identity")
	}
	mcp = map[string]any{"workspace_id": ws, "idempotency_key": "staged", "repository_id": repo, "message": "second", "expected_head": first}
	next := finish(callMCP(t, ctx, legacy, "workspace_commit", mcp, "accepted", ""), "succeeded")
	second := next["resource_id"].(string)
	mcp["idempotency_key"] = "no-change"
	mcp["expected_head"] = second
	if finish(callMCP(t, ctx, modern, "workspace_commit", mcp, "accepted", ""), "failed")["error_code"] != "GIT_NOTHING_TO_COMMIT" {
		t.Fatal("expected no-op rejection")
	}
	state = read()
	if head(state, 0) != second || state["current_generation"] != float64(2) || state["base_revision"] != revision {
		t.Fatal("unexpected generation or overwritten baseline")
	}
	restored := requestJSON(t, server, "POST", path+"/restore", token, "old-copy", int(state["version"].(float64)), map[string]any{"checkpoint_id": cp["checkpoint_id"], "name": "First commit"}, 201)
	if head(restored, 0) != first || head(read(), 0) != second {
		t.Fatal("restoring the old checkpoint changed another workspace")
	}
	bundle := callMCP(t, ctx, modern, "workspace_export", map[string]any{"workspace_id": ws, "repository_id": repo, "format": "git_bundle"}, "ok", "")
	data := openWorkspaceArtifact(t, server, token, path+"/exports/"+bundle["artifact_id"].(string), bundle)
	file := filepath.Join(t.TempDir(), "offline.bundle")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	verify := t.TempDir()
	git(verify, "init", "--object-format=sha256", "-b", "verify")
	git(verify, "bundle", "verify", file)
	git(verify, "fetch", "--", file, "refs/heads/runisle/"+ws)
	git(verify, "fsck", "--strict", "--full", second)
	if strings.TrimSpace(git(verify, "rev-parse", "FETCH_HEAD")) != second || strings.TrimSpace(git(verify, "rev-parse", second+"^")) != first || strings.TrimSpace(git(verify, "rev-parse", first+"^")) != baseHead {
		t.Fatal("invalid local branch ancestry")
	}
	if git(verify, "show", first+":staged") != "old" || git(verify, "show", second+":staged") != "staged contents" || git(verify, "show", first+":--literal") != "literal\x00bytes" ||
		git(verify, "show", first+":sub/多行\n名字") != "new file" || git(verify, "show", first+":link") != "--literal" || git(verify, "ls-tree", first, "--", "remove") != "" {
		t.Fatal("Git did not recover the selected bytes, links, deletion and independent index")
	}
	if !strings.Contains(git(verify, "show", "-s", "--format=%an <%ae>", second), "负责人 <"+owner.UserID+"@users.runisle.invalid>") {
		t.Fatal("actor attribution was not preserved")
	}
	if strings.TrimSpace(git(src, "rev-parse", "HEAD")) != baseHead || git(src, "show", ":staged") != "staged contents" || git(src, "remote") != "" {
		t.Fatal("source repository changed")
	}
	audit, err := server.Audit(ctx, owner, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range audit.Items {
		if event.Action == "workspace.commit" && event.Outcome == "saved_local" && event.ActorID == owner.UserID && (event.ResourceID == first || event.ResourceID == second) {
			count++
		}
	}
	if count != 2 {
		t.Fatalf("expected two commit audit entries, got %d", count)
	}
	t.Logf("verified two commits, two repositories, bundle SHA-256 %x", sha256.Sum256(data))
}
