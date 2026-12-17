//go:build linux && amd64 && runisle_browser_fixture

package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runisle/internal/connector"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func TestNativeGitWorkspaceKVM(t *testing.T) {
	dsn, assets, state := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_ASSETS"), os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_STATE")
	if dsn == "" || assets == "" || state == "" || os.Getenv("RUNISLE_NATIVE_GIT_FIXTURE") != "1" {
		t.Skip("use scripts/test-native-playwright.sh git for a Git workspace in a real KVM Guest")
	}
	ctx, stop := context.WithTimeout(t.Context(), 95*time.Second)
	defer stop()
	root, err := os.MkdirTemp(state, "g-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	asset := func(name string) runtime.NativeAsset {
		t.Helper()
		file := filepath.Join(assets, name)
		opened, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		defer opened.Close()
		hash := sha256.New()
		if _, err := io.Copy(hash, opened); err != nil {
			t.Fatal(err)
		}
		return runtime.NativeAsset{Path: file, SHA256: fmt.Sprintf("%x", hash.Sum(nil))}
	}
	native, err := runtime.NewNativeBrowserFixture(ctx, runtime.NativeConfig{Root: root, Firecracker: asset("firecracker"),
		Kernel: asset("vmlinux"), RootFS: asset("root.ext4"), Scratch: asset("work.ext4"), MarkerSHA256: asset("marker").SHA256,
		MaxVMs: 2, MaxCPUCount: 1, MaxMemoryMB: 256})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := native.Close(cleanup); err != nil {
			t.Error(err)
		}
	}()
	socket := filepath.Join(root, "git.sock")
	hostContext, stopHost := context.WithCancel(ctx)
	hostDone := make(chan error, 1)
	go func() { hostDone <- native.ServeHost(hostContext, socket, os.Getuid(), os.Getgid()) }()
	defer func() {
		stopHost()
		if err := <-hostDone; err != nil {
			t.Error(err)
		}
	}()
	var guest *runtime.NativeClient
	var info runtime.NativeDescription
	connect, cancelConnect := context.WithTimeout(ctx, 4*time.Second)
	defer cancelConnect()
	waitMatrixCondition(t, connect, func() bool {
		guest, info, err = runtime.ConnectNativeBrowserFixture(connect, socket)
		return err == nil
	})
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Native Git workspace", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Other Git workspace", "Outsider")
	if err != nil {
		t.Fatal(err)
	}
	const templateID = "native-git-kvm-image"
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "native-git-kvm",
		TemplateRevisionID: templateID, BuildRef: info.BuildRef, BuildMarkerSHA256: info.MarkerSHA256, Provider: guest,
		CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: "sha256:" + info.KernelSHA256,
			RootFSDigest: "sha256:" + info.RootFSSHA256, GuestAgentDigest: "sha256:" + asset("guest-agent").SHA256,
			FirecrackerVersion: runtime.NativeFirecrackerVersion}}); err != nil {
		t.Fatal(err)
	}
	worker, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan struct{})
	go func() { defer close(workerDone); server.RunWorker(worker) }()
	defer func() { stopWorker(); <-workerDone }()
	archive := filepath.Join(assets, "git-fixture")
	var fixture platform.GitArchiveManifest
	data, err := os.ReadFile(filepath.Join(archive, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	created := requestJSON(t, server, "POST", "/api/v1/projects", token, "git-project", 0,
		map[string]string{"name": "Git fixture", "project_kind": "git"}, 201)
	project := created["project_id"].(string)
	client, err := connector.NewClient(server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := client.StageGitArchive(ctx, connector.GitUpload{ProjectID: project, ConnectorID: "kvm-test", RepositoryRef: "fixture-repository",
		ArchiveDir: archive, MountPath: "source"})
	if err != nil {
		t.Fatal(err)
	}
	published, err := client.ImportGitArchive(ctx, staged)
	if err != nil || published.SourceImport == nil {
		t.Fatalf("publish Git fixture: %+v %v", published, err)
	}
	probe := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "probe-box", 0,
		map[string]any{"project_id": project, "template_id": templateID, "vcpu": 1, "memory_mb": 256}, 202)
	waitMatrixOperation(t, ctx, server, token, probe)
	probeBox := "/api/v1/sandboxes/" + probe["resource_id"].(string)
	waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "POST", probeBox+"/image-probe", token, "probe", 0, map[string]any{}, 202))
	waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "POST", probeBox+"/kill", token, "probe-cleanup", 0, map[string]any{}, 202))

	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	launch := func(key string, input map[string]any) (string, map[string]any) {
		t.Helper()
		created := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, key, 0, input, 200)
		if created["operation_id"] == nil || created["sandbox_id"] == nil {
			t.Fatalf("Session did not enqueue a pinned Sandbox: %v", created)
		}
		waitMatrixOperation(t, ctx, server, token, created)
		input["idempotency_key"] = key
		ready := callMCP(t, ctx, mcp, "session_open", input, "ok", "")
		delete(input, "idempotency_key")
		if ready["stage"] != "ready" || ready["workspace_ready"] != true || ready["sandbox_id"] != created["sandbox_id"] ||
			ready["operation_id"] != created["operation_id"] || ready["template_revision_id"] != templateID {
			t.Fatalf("Session did not confirm its fixed environment and Workspace: %v", ready)
		}
		return "/api/v1/sandboxes/" + ready["sandbox_id"].(string), ready
	}
	open := map[string]any{"explicit_project_id": project, "resume_mode": "new_from_saved_revision", "requested_memory_mb": 256,
		"baseline": map[string]string{"project_revision_manifest_id": published.SourceImport.RevisionID}}
	first, firstSession := launch("first-session", open)
	second, _ := launch("second-session", open)
	git := func(box string, args ...string) string {
		t.Helper()
		op := requestJSON(t, server, "POST", box+"/exec", token, platform.NewID("git-exec"), 0,
			platform.GuestAction{Executable: "/usr/bin/git", Args: args, WorkingDir: "/workspace/source", TimeoutSeconds: 5}, 202)
		waitMatrixOperation(t, ctx, server, token, op)
		result := requestJSON(t, server, "GET", "/api/v1/executions/"+op["resource_id"].(string), token, "", 0, nil, 200)
		if result["exit_code"] != float64(0) {
			t.Fatalf("Guest Git %s failed: %v", args[0], result["stderr"])
		}
		return result["stdout"].(string)
	}
	if got := strings.TrimSpace(git(first, "rev-parse", "HEAD")); got != fixture.HeadOID {
		t.Fatalf("Guest HEAD = %q, want %q", got, fixture.HeadOID)
	}
	if got := git(first, "show", ":example.txt"); got != "staged version\n" {
		t.Fatalf("Guest staged file = %q", got)
	}
	if got := git(first, "status", "--short"); got != "MM example.txt\n" {
		t.Fatalf("Guest worktree status = %q", got)
	}
	git(first, "branch", "-m", "first-guest-local")
	if got := strings.TrimSpace(git(second, "symbolic-ref", "HEAD")); got != fixture.BranchRef {
		t.Fatalf("first Guest changed the second Guest's private refs: %q", got)
	}
	file := requestJSON(t, server, "GET", second+"/files?path=source/example.txt", token, "", 0, nil, 200)
	if file["sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte("working version\n"))) {
		t.Fatal("second Guest did not restore the frozen dirty bytes")
	}
	const modified, stagedBytes, added = "saved modification\n", "saved staged version\n", "saved new file\n"
	write := func(name, data string, expected any, key string) string {
		t.Helper()
		return requestJSON(t, server, "PUT", first+"/files", token, key, 0, map[string]any{
			"path": name, "content": data, "encoding": "utf8", "expected_sha256": expected,
		}, 200)["content_sha256"].(string)
	}
	write("source/.gitignore", "ignored.tmp\n", nil, "write-ignore")
	git(first, "add", "--", ".gitignore")
	git(first, "-c", "user.name=Guest Fixture", "-c", "user.email=guest@example.invalid", "-c", "commit.gpgSign=false",
		"-c", "core.hooksPath=/dev/null", "commit", "-m", "Guest changes the local checkout")
	newHead := strings.TrimSpace(git(first, "rev-parse", "HEAD"))
	if newHead == fixture.HeadOID || git(first, "show", "HEAD:example.txt") != "staged version\n" {
		t.Fatal("Guest did not create its own commit")
	}
	stagedID := write("source/example.txt", stagedBytes, file["sha256"], "stage-file")
	git(first, "add", "--", "example.txt")
	write("source/example.txt", modified, stagedID, "modify-file")
	write("source/staged-add.txt", "saved staged addition\n", nil, "stage-add-file")
	git(first, "add", "--", "staged-add.txt")
	write("source/new.txt", added, nil, "add-file")
	write("source/ignored.tmp", "Git ignores this fixture\n", nil, "write-ignore-fixture")
	write("source/.env", "temporary fixture value\n", nil, "write-secret-fixture")
	git(first, "rm", "--", "remove-me")
	workspace := firstSession["workspace_ids"].([]any)[0].(string)
	workspacePath := "/api/v1/workspaces/" + workspace
	view := requestJSON(t, server, "GET", workspacePath, token, "", 0, nil, 200)
	saveInput := map[string]any{"workspace_id": workspace,
		"expected_version": view["version"], "target_durability": "host_local", "idempotency_key": "capture-guest"}
	save := callMCP(t, ctx, mcp, "workspace_checkpoint", saveInput, "accepted", "")
	waitMatrixOperation(t, ctx, server, token, save)
	if replay := callMCP(t, ctx, mcp, "workspace_checkpoint", saveInput, "accepted", ""); replay["operation_id"] != save["operation_id"] {
		t.Fatalf("lost reply replay created a second capture: %v", replay)
	}
	evidence := callMCP(t, ctx, mcp, "operation_get", map[string]any{"operation_id": save["operation_id"]}, "ok", "")["result_checkpoint"].(map[string]any)
	if evidence["checkpoint_generation"] != float64(1) || evidence["durability"] != "saved_local" {
		t.Fatalf("first Guest save did not publish the next persisted generation: %v", evidence)
	}
	bundleInput := map[string]any{"workspace_id": workspace, "repository_id": published.SourceImport.SourceID,
		"format": "git_bundle"}
	bundle := callMCP(t, ctx, mcp, "workspace_export", bundleInput, "ok", "")
	explicit := requestJSON(t, server, "POST", workspacePath+"/exports", token, "explicit-bundle", 0, map[string]any{
		"format": "git_bundle", "repository_id": published.SourceImport.SourceID, "checkpoint_id": evidence["checkpoint_id"],
	}, 200)
	if explicit["artifact_id"] != bundle["artifact_id"] {
		t.Fatalf("MCP and REST did not use the same immutable Git checkpoint: %v %v", bundle, explicit)
	}
	bundlePath := workspacePath + "/exports/" + bundle["artifact_id"].(string)
	bundleData := openWorkspaceArtifact(t, server, token, bundlePath, bundle)
	rawRequest(t, server, "GET", bundlePath, outsider, nil, 404).Body.Close()
	unchanged := requestJSON(t, server, "GET", second+"/files?path=source/example.txt", token, "", 0, nil, 200)
	if unchanged["sha256"] != file["sha256"] || strings.TrimSpace(git(second, "rev-parse", "HEAD")) != fixture.HeadOID {
		t.Fatal("saving the first Guest changed the second Guest's workspace")
	}
	for _, box := range []string{first, second} {
		kill := requestJSON(t, server, "POST", box+"/kill", token, platform.NewID("git-kill"), 0, map[string]any{}, 202)
		waitMatrixOperation(t, ctx, server, token, kill)
	}
	recovered, recoveredSession := launch("recover-session", map[string]any{
		"resume_mode": "continue_workspace", "workspace_id": workspace, "requested_memory_mb": 256})
	if recoveredSession["session_id"] == firstSession["session_id"] || recovered == first ||
		recoveredSession["workspace_ids"].([]any)[0] != workspace ||
		strings.TrimSpace(git(recovered, "symbolic-ref", "HEAD")) != "refs/heads/first-guest-local" ||
		strings.TrimSpace(git(recovered, "rev-parse", "HEAD")) != newHead || git(recovered, "show", ":example.txt") != stagedBytes ||
		git(recovered, "show", ":staged-add.txt") != "saved staged addition\n" ||
		git(recovered, "status", "--short") != "MM example.txt\nD  remove-me\nA  staged-add.txt\n?? new.txt\n" {
		t.Fatalf("cross-session restore did not recover the fixed Git checkpoint: %v", recoveredSession)
	}
	for name, data := range map[string]string{"source/example.txt": modified, "source/new.txt": added} {
		file := requestJSON(t, server, "GET", recovered+"/files?path="+name, token, "", 0, nil, 200)
		if file["sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte(data))) {
			t.Fatalf("restored Guest lost %q", name)
		}
	}
	for _, name := range []string{"source/remove-me", "source/.env", "source/ignored.tmp"} {
		requestJSON(t, server, "GET", recovered+"/files?path="+name, token, "", 0, nil, 404)
	}
	requestJSON(t, server, "PUT", recovered+"/files", token, "write-offline-bundle", 0, map[string]any{
		"path": "checkpoint.bundle", "content": base64.StdEncoding.EncodeToString(bundleData), "encoding": "base64", "expected_sha256": nil,
	}, 200)
	if refs := strings.TrimSpace(git(recovered, "bundle", "list-heads", "/workspace/checkpoint.bundle")); refs != newHead+" refs/heads/first-guest-local" {
		t.Fatalf("offline bundle lost the saved Guest branch and commit: %q", refs)
	}
	git(recovered, "bundle", "verify", "/workspace/checkpoint.bundle")
	waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "POST", recovered+"/kill", token,
		"recover-cleanup", 0, map[string]any{}, 202))
	left, err := os.ReadDir(filepath.Join(root, "vms"))
	if err != nil || len(left) != 0 {
		t.Fatalf("Guest VMM cleanup unconfirmed: %v %v", left, err)
	}
	t.Logf("Firecracker %s verified Session readiness, isolated Git refs, and cross-session HEAD, index and dirty bytes", runtime.NativeFirecrackerVersion)
	t.Logf("Saved Guest checkpoint %v at generation %v and restored the modified and new files without the deleted or excluded file",
		evidence["checkpoint_id"], evidence["checkpoint_generation"])
	t.Logf("workspace=%s original_head=%s saved_head=%s branch=first-guest-local bundle_sha256=%s",
		workspace, fixture.HeadOID, newHead, bundle["sha256"])
}
