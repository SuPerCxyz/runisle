package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"runisle/internal/connector"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresGitConnectorSourceRoundTrip(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	_, token, err := server.Bootstrap(ctx, platform.NewID("git"), "Git sources", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("git"), "Different tenant", "Outside")
	if err != nil {
		t.Fatal(err)
	}
	created := requestJSON(t, server, "POST", "/api/v1/projects", token, "git-project", 0,
		map[string]string{"name": "Mixed sources", "project_kind": "mixed"}, 201)
	id := created["project_id"].(string)
	api := "/api/v1/projects/" + id
	existing := requestJSON(t, server, "POST", api+"/sync", token, "git-directory", 1,
		platform.SyncSource{SourceType: "directory", Name: "Other input", MountPath: "fixtures"}, 201)
	base := existing["project_revision_manifest_id"].(string)

	root := t.TempDir()
	git := func(dir string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir, "-c", "user.name=Git Fixture",
			"-c", "user.email=git@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Git %s: %v %s", args[0], err, output)
		}
		return output
	}
	file := "source\n测试"
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	git(root, "init", "--object-format=sha256", "-b", "working")
	write(file, []byte("\x00head"))
	write("obsolete", []byte("to remove"))
	write("stable.bin", bytes.Repeat([]byte{0x00, 0x17, 0x03, 0x73}, 1<<19))
	git(root, "add", ".")
	git(root, "commit", "-m", "initial")
	write("package.json", []byte(`{"engines":{"node":"20.19.0"}}`))
	git(root, "add", "package.json")
	git(root, "commit", "-m", "unpublished")
	write(file, []byte("\x00staged"))
	git(root, "add", "--", file)
	write(file, []byte("\x00working"))
	write("untracked", []byte("untracked bytes"))
	write(".env", []byte("excluded fixture"))
	if err := os.Symlink(file, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	archive := filepath.Join(dir, "offline")
	if err := connector.ArchiveGit(ctx, root, archive, connector.Policy{}); err != nil {
		t.Fatal(err)
	}
	client, err := connector.NewClient(server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	input := connector.GitUpload{ProjectID: id, ConnectorID: "local-dev", RepositoryRef: "project-local-id",
		ArchiveDir: archive, BaseRevision: base, MountPath: "code"}
	staged, err := client.StageGitArchive(ctx, input)
	if err != nil || staged.ID == "" || staged.Version != 2 || staged.UploadedBytes <= 0 {
		t.Fatalf("initial staging: %+v %v", staged, err)
	}
	manifestData, err := os.ReadFile(filepath.Join(archive, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	packData, err := os.ReadFile(filepath.Join(archive, "objects.pack"))
	if err != nil {
		t.Fatal(err)
	}
	var metadata platform.GitArchiveManifest
	if err := json.Unmarshal(manifestData, &metadata); err != nil {
		t.Fatal(err)
	}
	legacyRef := object(packData)
	legacyUpload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "old-pack", 0,
		map[string]any{"project_id": id, "chunks": []platform.ObjectRef{legacyRef}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+legacyUpload["upload_id"].(string)+"/chunks/0", token, packData, 204).Body.Close()
	legacy := platform.GitConnectorUpload{ConnectorID: input.ConnectorID, Repository: input.RepositoryRef, BaseRevision: &base, MountPath: "code",
		Archive: metadata, Pack: platform.File{Path: "objects.pack", SHA256: legacyRef.SHA256, Size: legacyRef.Size, Mode: 0600}}
	legacyStage := requestJSON(t, server, "POST", api+"/git-connector-manifests", token, "old-git-stage", 2, legacy, 201)
	for i, invalid := range []platform.File{
		{Path: "../private/key", Mode: 0600},
		{Path: "escape", Mode: 0777, LinkTarget: "../private/key"},
		{Path: "C:/outside", Mode: 0600},
	} {
		unsafe := legacy
		unsafe.Archive.Files = []platform.File{invalid}
		bad := requestJSON(t, server, "POST", api+"/git-connector-manifests", token, platform.NewID("bad-path"), 2, unsafe, 400)
		if bad["code"] != "WORKSPACE_PATH_VIOLATION" {
			t.Fatalf("Git path case %d: %v", i, bad["code"])
		}
	}
	modified := legacy
	modified.Archive.HeadOID = "c0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	corrupt := requestJSON(t, server, "POST", api+"/git-connector-manifests", token, "wrong-git-head", 2, modified, 400)
	if corrupt["code"] != "INVALID_ARGUMENT" {
		t.Fatalf("a false HEAD was rejected with the wrong error: %v", corrupt["code"])
	}
	session := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	// A local path or a missing Connector stage is never resolved from server files.
	callMCP(t, ctx, session, "repository_sync_plan", map[string]any{"project_id": id,
		"source_manifest_id": "never-uploaded", "base_generation": staged.Version}, "error", "NOT_FOUND")
	importFields := map[string]any{"project_id": id, "local_connector_id": staged.ConnectorID, "manifest_id": legacyStage["manifest_id"],
		"source_type": "local_connector", "expected_version": staged.Version, "idempotency_key": "git-mcp"}
	outsideSession := connectMCP(t, ctx, mcpHTTP(server, outsider), mcpapi.LegacyProtocol)
	callMCP(t, ctx, outsideSession, "project_import", importFields, "error", "NOT_FOUND")
	imported := callMCP(t, ctx, session, "project_import", importFields, "ok", "")
	result := imported["result_source_import"].(map[string]any)
	version := result["project_revision_manifest_id"].(string)
	repository := result["source_id"].(string)
	replay := callMCP(t, ctx, session, "project_import", importFields, "ok", "")
	if replay["operation_id"] != imported["operation_id"] {
		t.Fatal("retry duplicated the Git import")
	}
	requestJSON(t, server, "GET", "/api/v1/operations/"+imported["operation_id"].(string), token, "", 0, nil, 200)
	record := requestJSON(t, server, "GET", api+"/revisions/"+version, token, "", 0, nil, 200)
	items := record["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["project_repository_id"] != repository ||
		items[0].(map[string]any)["project_source_id"] != nil || items[1].(map[string]any)["project_source_id"] != existing["source_id"] {
		t.Fatalf("invalid aggregate sources: %#v", items)
	}
	source := requestJSON(t, server, "GET", api+"/revisions/"+version+"/sources/"+repository, token, "", 0, nil, 200)
	if len(source["files"].([]any)) != 6 {
		t.Fatal("source files were not frozen")
	}
	analysis := requestJSON(t, server, "POST", "/api/v1/environments/analyze", token, "git-environment", 0, map[string]any{
		"project_id": id, "project_revision_manifest_id": version,
		"environment_context": map[string]any{"scope": map[string]any{"kind": "source", "source_id": repository},
			"task_kind": "develop", "role": "workspace"},
	}, 200)
	if len(analysis["tool_requirements"].([]any)) == 0 {
		t.Fatal("environment analysis did not read the pinned Git source")
	}

	open := map[string]any{"explicit_project_id": id, "resume_mode": "new_from_saved_revision",
		"baseline": map[string]any{"project_revision_manifest_id": version}}
	opened := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "git-session", 0, open, 200)
	ws := opened["workspace_ids"].([]any)[0].(string)
	getWorkspace := callMCP(t, ctx, session, "workspace_get", map[string]any{"workspace_id": ws}, "ok", "")
	gitItem := getWorkspace["per_source_revisions"].([]any)[0].(map[string]any)
	if gitItem["source_id"] != repository || gitItem["source_type"] != "git" || gitItem["mount_path"] != "code" {
		t.Fatal("MCP workspace did not report the Git source and mount")
	}
	files := requestJSON(t, server, "GET", "/api/v1/workspaces/"+ws+"/files", token, "", 0, nil, 200)["files"].([]any)
	manifestMatches := false
	for _, value := range files {
		entry := value.(map[string]any)
		if entry["path"] == "code/"+file {
			manifestMatches = entry["sha256"] == object([]byte("\x00working")).SHA256
		}
	}
	if !manifestMatches {
		t.Fatal("a new business Session did not recover the worktree bytes")
	}

	dest := filepath.Join(dir, "restored")
	if err := client.RestorePublishedGit(ctx, id, version, repository, dest, connector.Policy{}); err != nil {
		t.Fatal(err)
	}
	before, err := connector.Inspect(ctx, root, connector.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	after, err := connector.Inspect(ctx, dest, connector.Policy{})
	if err != nil || before.Digest != after.Digest || before.Git.HeadOID != after.Git.HeadOID ||
		!reflect.DeepEqual(before.Git.Index, after.Git.Index) || !bytes.Equal(git(root, "ls-files", "--stage", "-z"), git(dest, "ls-files", "--stage", "-z")) {
		t.Fatalf("Git archive reconstruction differed from local repository: %v", err)
	}

	artifactRoot := "/api/v1/workspaces/" + ws + "/exports/"
	bundle := callMCP(t, ctx, session, "workspace_export", map[string]any{"workspace_id": ws,
		"repository_id": repository, "format": "git_bundle"}, "ok", "")
	bundleData := openWorkspaceArtifact(t, server, token, artifactRoot+bundle["artifact_id"].(string), bundle)
	bundlePath := filepath.Join(dir, "offline.bundle")
	if err := os.WriteFile(bundlePath, bundleData, 0600); err != nil {
		t.Fatal(err)
	}
	verifyBundle := t.TempDir()
	git(verifyBundle, "init", "--object-format=sha256")
	git(verifyBundle, "bundle", "verify", bundlePath)
	git(verifyBundle, "fetch", "--", bundlePath, "refs/heads/working")
	if got := bytes.TrimSpace(git(verifyBundle, "rev-parse", "FETCH_HEAD")); string(got) != before.Git.HeadOID {
		t.Fatalf("the Git bundle did not preserve the fixed unpublished HEAD: %s", got)
	}

	targetBytes := []byte{0x00, 0x12, 0x42, 0xff}
	ref := object(targetBytes)
	upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "patch-upload", 0,
		map[string]any{"project_id": id, "chunks": []platform.ObjectRef{ref}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, targetBytes, 204).Body.Close()
	wsPath := "/api/v1/workspaces/" + ws
	lease := requestJSON(t, server, "POST", wsPath+"/lease", token, "patch-writer", 0, map[string]any{"ttl_seconds": 60}, 200)
	fence := platform.WriteFence{LeaseID: lease["lease_id"].(string), Epoch: int64(lease["fencing_epoch"].(float64))}
	edit := platform.WorkspaceEdit{WriteFence: fence, Changes: []platform.FileChange{
		{Path: "code/" + file, File: &platform.File{Size: ref.Size, SHA256: ref.SHA256, Mode: 0644}},
		{Path: "code/obsolete", Delete: true},
		{Path: "code/link", File: &platform.File{Size: ref.Size, SHA256: ref.SHA256, Mode: 0644}},
		{Path: "code/new-link", File: &platform.File{LinkTarget: file, Mode: 0777}},
	}}
	edited := requestJSON(t, server, "PATCH", wsPath+"/files", token, "patch-edit", 0, edit, 200)
	requestJSON(t, server, "POST", wsPath+"/checkpoints", token, "patch-checkpoint", int(edited["version"].(float64)),
		map[string]any{"target_durability": "host_local", "writer": fence}, 201)
	patch := callMCP(t, ctx, session, "workspace_export", map[string]any{"workspace_id": ws,
		"repository_id": repository, "format": "patch", "revision": version}, "ok", "")
	patchData := openWorkspaceArtifact(t, server, token, artifactRoot+patch["artifact_id"].(string), patch)
	patchPath := filepath.Join(dir, "workspace.patch")
	if err := os.WriteFile(patchPath, patchData, 0600); err != nil {
		t.Fatal(err)
	}
	git(dest, "apply", "--check", patchPath)
	git(dest, "apply", patchPath)
	actual, err := os.ReadFile(filepath.Join(dest, file))
	if err != nil || !bytes.Equal(actual, targetBytes) {
		t.Fatal("Git could not apply the exported patch to the original binary worktree")
	}
	if info, err := os.Stat(filepath.Join(dest, file)); err != nil || info.Mode()&0100 != 0 {
		t.Fatal("the Git patch did not preserve the executable-bit change")
	}
	if _, err := os.Stat(filepath.Join(dest, "obsolete")); !os.IsNotExist(err) {
		t.Fatal("the Git patch did not delete the removed path")
	}
	regular, err := os.ReadFile(filepath.Join(dest, "link"))
	if err != nil || !bytes.Equal(regular, targetBytes) {
		t.Fatal("the Git patch did not replace the original link with the binary file")
	}
	if target, err := os.Readlink(filepath.Join(dest, "new-link")); err != nil || target != file {
		t.Fatal("the Git patch did not recreate the new relative symlink")
	}

	outsideClient, err := connector.NewClient(server.URL, outsider)
	if err != nil {
		t.Fatal(err)
	}
	err = outsideClient.RestorePublishedGit(ctx, id, version, repository, filepath.Join(dir, "outside"), connector.Policy{})
	var failure *connector.APIError
	if !errors.As(err, &failure) || failure.Status != 404 {
		t.Fatalf("cross-tenant Git export was not rejected: %v", err)
	}
	input.BaseRevision = version
	same, err := client.StageGitArchive(ctx, input)
	if err != nil || same.UploadedBytes != 0 {
		t.Fatalf("unchanged bytes should be reused: %+v %v", same, err)
	}
	noChange, err := client.ImportGitArchive(ctx, same)
	if err != nil || noChange.SourceImport == nil || noChange.SourceImport.RevisionID != version {
		t.Fatalf("unchanged Git import should preserve revision: %+v %v", noChange, err)
	}

	if err := os.Remove(filepath.Join(root, "obsolete")); err != nil {
		t.Fatal(err)
	}
	write(file, []byte("\x00changing"))
	input.ArchiveDir = filepath.Join(dir, "incremental")
	if err := connector.ArchiveGit(ctx, root, input.ArchiveDir, connector.Policy{}); err != nil {
		t.Fatal(err)
	}
	changed, err := client.StageGitArchive(ctx, input)
	if err != nil || changed.UploadedBytes != int64(len("\x00changing")) {
		t.Fatalf("one dirty change resent the immutable Git pack: %+v %v", changed, err)
	}
	planInput := map[string]any{"project_id": id, "repository_id": repository, "source_manifest_id": changed.ID,
		"head_revision": before.Git.HeadOID, "base_generation": changed.Version}
	callMCP(t, ctx, outsideSession, "repository_sync_plan", planInput, "error", "NOT_FOUND")
	plan := callMCP(t, ctx, session, "repository_sync_plan", planInput, "ok", "")
	if plan["required_upload_bytes"] != float64(0) || plan["requires_connector"] != false ||
		!slices.Equal(plan["changed_files"].([]any), []any{file}) || !slices.Equal(plan["deleted_files"].([]any), []any{"obsolete"}) {
		t.Fatalf("incorrect staged sync differences: %v", plan)
	}
	conflictInput := input
	conflictInput.MountPath = "fixtures"
	conflictStage, err := client.StageGitArchive(ctx, conflictInput)
	if err != nil {
		t.Fatal(err)
	}
	conflictPlan := requestJSON(t, server, "POST", api+"/repository-sync-plans", token, "", 0,
		map[string]any{"repository_id": repository, "source_manifest_id": conflictStage.ID, "base_generation": conflictStage.Version}, 200)
	if !slices.Equal(conflictPlan["conflicts"].([]any), []any{"fixtures"}) {
		t.Fatal("the plan did not report the other source's mount")
	}
	collision := requestJSON(t, server, "POST", "/api/v1/sync-plans/"+conflictPlan["sync_plan_id"].(string)+"/apply", token,
		"sync-conflicting-mount", conflictStage.Version, map[string]any{}, 409)
	if collision["code"] != "SYNC_CONFLICT" {
		t.Fatal("apply did not reject the conflicting mount")
	}
	planPath := "/api/v1/sync-plans/" + plan["sync_plan_id"].(string)
	readPlan := requestJSON(t, server, "GET", planPath, token, "", 0, nil, 200)
	if readPlan["repository_id"] != repository {
		t.Fatal("REST cannot observe the same fixed sync plan")
	}
	published := requestJSON(t, server, "POST", planPath+"/apply", token, "sync-rest", changed.Version, map[string]any{}, 201)
	result = published["result_source_import"].(map[string]any)
	if result["source_id"] != repository || result["project_revision_manifest_id"] == version {
		t.Fatal("applied plan did not create a new fixed Git source revision")
	}
	applied := callMCP(t, ctx, session, "repository_sync_apply", map[string]any{"project_id": id, "sync_plan_id": plan["sync_plan_id"],
		"expected_version": changed.Version, "idempotency_key": "sync-mcp"}, "ok", "")
	if applied["operation_id"] != published["operation_id"] {
		t.Fatal("already applied plan was republished")
	}
	probed := requestJSON(t, server, "POST", "/api/v1/repositories/probe", token, "", 0,
		map[string]any{"repository_id": repository, "check_remote": false}, 200)
	if probed["platform_has_repository"] != true || probed["remote_check_status"] != "not_checked" {
		t.Fatal("stored repository and remote availability were conflated")
	}
	callMCP(t, ctx, outsideSession, "repository_probe", map[string]any{"repository_id": repository}, "error", "NOT_FOUND")
	resolved := callMCP(t, ctx, session, "project_resolve", map[string]any{"hints": map[string]any{"repository_id": repository}}, "ok", "")
	if resolved["selected_project_id"] != id {
		t.Fatal("registered Git source could not resolve its project")
	}
	current := requestJSON(t, server, "GET", api+"/revisions/"+result["project_revision_manifest_id"].(string)+"/sources/"+repository, token, "", 0, nil, 200)
	if !slices.Equal(current["tombstones"].([]any), []any{"obsolete"}) {
		t.Fatal("published Git deletion did not produce a tombstone")
	}
	if _, err := client.ImportGitArchive(ctx, same); !errors.As(err, &failure) || failure.Code != "STALE_VERSION" {
		t.Fatalf("an obsolete stage could modify the new source: %v", err)
	}

	git(root, "commit", "-m", "advance committed HEAD")
	if err := os.Remove(filepath.Join(root, ".env")); err != nil {
		t.Fatal(err)
	}
	write(file, []byte("\x00staged after commit"))
	git(root, "add", "--", file)
	write(file, []byte("\x00working after commit"))
	input.BaseRevision = result["project_revision_manifest_id"].(string)
	input.ArchiveDir = filepath.Join(dir, "new-head")
	if err := connector.ArchiveGit(ctx, root, input.ArchiveDir, connector.Policy{}); err != nil {
		t.Fatal(err)
	}
	pack, err := os.Stat(filepath.Join(input.ArchiveDir, "objects.pack"))
	if err != nil {
		t.Fatal(err)
	}
	advanced, err := client.StageGitArchive(ctx, input)
	if err != nil || advanced.UploadedBytes <= 0 || advanced.UploadedBytes >= pack.Size()/100 {
		t.Fatalf("advancing HEAD did not reuse stable Git object bytes: uploaded %d, full pack %d: %v", advanced.UploadedBytes, pack.Size(), err)
	}
	t.Logf("Git upload after advancing HEAD: %d bytes, full pack %d bytes", advanced.UploadedBytes, pack.Size())
	advancement, err := client.ImportGitArchive(ctx, advanced)
	if err != nil || advancement.SourceImport == nil || advancement.SourceImport.RevisionID == input.BaseRevision {
		t.Fatalf("failed to publish the new Git HEAD: %+v %v", advancement, err)
	}
	input.BaseRevision = advancement.SourceImport.RevisionID
	if stagedAgain, err := client.StageGitArchive(ctx, input); err != nil || stagedAgain.UploadedBytes != 0 {
		t.Fatalf("retrying a committed Git revision retransmitted data: %+v %v", stagedAgain, err)
	}
	advancedDest := filepath.Join(dir, "advanced-restored")
	if err := client.RestorePublishedGit(ctx, id, input.BaseRevision, repository, advancedDest, connector.Policy{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(git(root, "log", "--format=%H"), git(advancedDest, "log", "--format=%H")) ||
		!bytes.Equal(git(root, "ls-files", "--stage", "-z"), git(advancedDest, "ls-files", "--stage", "-z")) ||
		!bytes.Equal(git(root, "status", "--porcelain=v2", "-z", "--untracked-files=all"),
			git(advancedDest, "status", "--porcelain=v2", "-z", "--untracked-files=all")) {
		t.Fatal("incremental Git import lost HEAD, history, the index or the dirty worktree")
	}
	working, err := os.ReadFile(filepath.Join(advancedDest, file))
	if err != nil || !bytes.Equal(working, []byte("\x00working after commit")) {
		t.Fatalf("incremental Git restore lost dirty file bytes: %v", err)
	}
	access := connector.LocalAccess{Root: root, AuthorizedRoot: root, State: t.TempDir()}
	if os.Chmod(access.State, 0700) != nil {
		t.Fatal("state permissions")
	}
	if len(git(root, "remote")) != 0 {
		t.Fatal("unexpected Git remote")
	}
	bound, err := client.RegisterLocal(ctx, access, id, repository, input.BaseRevision)
	if err != nil || bound.Kind != "git" || bound.Project != id {
		t.Fatalf("offline Git registration: %v", err)
	}
	resolvedLocal, err := client.ResolveLocal(ctx, access)
	if err != nil || resolvedLocal.SelectedProject == nil || *resolvedLocal.SelectedProject != id {
		t.Fatal("offline Git registration did not resolve")
	}
}
