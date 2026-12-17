//go:build linux && amd64 && runisle_browser_fixture

package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

const nativeGoTest = `package toolchains

import (
    "encoding/json"
    "errors"
    "os"
    "runtime"
    "testing"
    "time"
)

func TestVersion(t *testing.T) {
    if _, err := os.Stat(".git"); !errors.Is(err, os.ErrNotExist) {
        t.Fatalf("unexpected Git directory: %v", err)
    }
    begin := time.Now().UnixNano()
    time.Sleep(20 * time.Second)
    proof := map[string]any{
        "version": runtime.Version(), "goroot": runtime.GOROOT(), "path": os.Getenv("PATH"),
        "toolchain": os.Getenv("GOTOOLCHAIN"), "begin": begin, "end": time.Now().UnixNano(), "uid": os.Getuid(),
    }
    raw, err := json.Marshal(proof)
    if err != nil {
        t.Fatal(err)
    }
    if err := os.WriteFile("version-proof.json", raw, 0600); err != nil {
        t.Fatal(err)
    }
}
`

func TestNativeToolchainsKVM(t *testing.T) {
	dsn, assets := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_NATIVE_SMOKE_ASSETS")
	if dsn == "" || assets == "" {
		t.Skip("use scripts/test-native-kvm.sh with RUNISLE_NATIVE_SMOKE_TOOLCHAINS=1")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	t.Cleanup(cancel)
	const memory = 640
	binding := dagRuntimeBinding(t, ctx, assets, "/tmp", "multi-go", "root-go.ext4", "marker-go", 2, memory)
	binding.NativePlaywrightPolicy = ""
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Offline Go toolchains", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Outside toolchain scope", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	binding.TenantID = owner.TenantID
	if err := server.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "multi-go-project", 0, map[string]any{"name": "Parallel Go"}, 201)
	projectID := project["project_id"].(string)
	base := project["project_revision_manifest_id"].(string)
	var files []platform.FileChange
	for _, file := range []struct{ name, data string }{{"go.mod", "module example.invalid/toolchains\n\ngo 1.24.0\n"}, {"proof_test.go", nativeGoTest}} {
		content := []byte(file.data)
		ref := object(content)
		upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "toolchain-upload-"+file.name, 0,
			map[string]any{"project_id": projectID, "chunks": []platform.ObjectRef{ref}}, 201)
		rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, content, 204).Body.Close()
		files = append(files, platform.FileChange{Path: file.name, File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}})
	}
	published := requestJSON(t, server, "POST", "/api/v1/projects/"+projectID+"/sync", token, "multi-go-source", 1,
		platform.SyncSource{SourceType: "directory", Name: "Offline Go fixture", MountPath: ".", BaseRevisionID: &base, Changes: files}, 201)
	revision := published["project_revision_manifest_id"].(string)
	session := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "before-probe", 0, map[string]any{
		"explicit_project_id": projectID, "resume_mode": "new_from_saved_revision", "baseline": map[string]any{"revision_id": revision},
	}, 200)
	if session["sandbox_id"] != nil || session["stage"] != "needs_revalidation" {
		t.Fatalf("an unverified image was dispatched: %v", session)
	}
	wait := func(op map[string]any) { waitMatrixOperation(t, ctx, server, token, op) }
	seed := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "multi-go-probe-box", 0,
		map[string]any{"project_id": projectID, "template_id": binding.TemplateRevisionID, "vcpu": 1, "memory_mb": memory}, 202)
	wait(seed)
	seedPath := "/api/v1/sandboxes/" + seed["resource_id"].(string)
	wait(requestJSON(t, server, "POST", seedPath+"/image-probe", token, "multi-go-probe", 0, map[string]any{}, 202))
	wait(requestJSON(t, server, "DELETE", seedPath, token, "multi-go-probe-stop", 0, map[string]any{}, 202))
	type proof struct {
		Version   string `json:"version"`
		GOROOT    string `json:"goroot"`
		PATH      string `json:"path"`
		Toolchain string `json:"toolchain"`
		Begin     int64  `json:"begin"`
		End       int64  `json:"end"`
		UID       int    `json:"uid"`
	}
	type task struct {
		version, executable, goroot, path string
		plan, workspace, sandbox          string
		execution                         map[string]any
		proof                             proof
	}
	tasks := []task{
		{version: "1.24.0", executable: "/usr/local/go/bin/go", goroot: "/usr/local/go", path: "/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin"},
		{version: "1.25.0", executable: "/usr/bin/go", goroot: "/opt/go-1.25.0", path: "/usr/bin:/usr/local/bin:/bin"},
	}
	catalog := requestJSON(t, server, "GET", "/api/v1/image-catalog/"+binding.TemplateRevisionID, token, "", 0, nil, 200)
	current := catalog["revisions"].([]any)[0].(map[string]any)
	installed := map[string]string{}
	for _, raw := range current["measured_tools"].([]any) {
		tool := raw.(map[string]any)
		if tool["name"] == "go" {
			installed[tool["version"].(string)] = tool["executable_path"].(string)
		}
	}
	if current["verification_state"] != "verified" || len(installed) != 2 ||
		installed[tasks[0].version] != tasks[0].executable || installed[tasks[1].version] != tasks[1].executable {
		t.Fatalf("the same fixed image did not verify both Go executables: %v", installed)
	}
	profile := func(version string) string {
		t.Helper()
		value := requestJSON(t, server, "POST", "/api/v1/environment-profiles", token, "go-profile-"+version, 0, map[string]any{
			"name": "Go " + version, "spec": map[string]any{"selection": map[string]any{
				"mode": "pinned_template", "template_revision_id": binding.TemplateRevisionID},
				"runtime_instance_ids": []string{binding.InstanceID}, "platform": map[string]any{"os": "linux", "architecture": "amd64"},
				"tool_requirements":     []map[string]any{{"name": "go", "version_constraint": version, "required": true, "purpose": "compiler"}},
				"required_capabilities": []string{"process_exec"}, "secret_refs": []string{},
				"resource_limits": map[string]int{"vcpu": 1, "memory_mb": memory}, "working_directory": ".",
				"package_install_policy": "allow_declared", "fallback_policy": "none"},
		}, 201)
		return value["profile_id"].(string)
	}
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	for i := range tasks {
		task := &tasks[i]
		prepared := callMCP(t, ctx, client, "agent_task_create", map[string]any{"session_id": session["session_id"], "project_id": projectID,
			"goal": "Observe Go " + task.version, "base_revision": revision, "idempotency_key": "go-task-" + task.version,
			"environment_request": map[string]any{"mode": "profile", "profile_id": profile(task.version)},
		}, "ok", "")
		task.plan = prepared["environment_plan_ids"].([]any)[0].(string)
		task.workspace = prepared["workspace_ids"].([]any)[0].(string)
		plan := callMCP(t, ctx, client, "environment_plan_get", map[string]any{"plan_id": task.plan}, "ok", "")
		tools := plan["selected_tools"].([]any)
		if len(tools) != 1 || tools[0].(map[string]any)["executable_path"] != task.executable ||
			tools[0].(map[string]any)["version"] != task.version || plan["template_revision_id"] != binding.TemplateRevisionID ||
			plan["artifact"].(map[string]any)["rootfs_digest"] != binding.CatalogArtifact.RootFSDigest {
			t.Fatalf("the isolated AgentTask changed the requested version or image: %v", plan)
		}
		launch := callMCP(t, ctx, client, "sandbox_create", map[string]any{"project_id": projectID, "plan_id": task.plan,
			"workspace_ids": []string{task.workspace}, "idempotency_key": "go-sandbox-" + task.version}, "accepted", "")
		wait(launch)
		task.sandbox = "/api/v1/sandboxes/" + launch["resource_id"].(string)
		ready := requestJSON(t, server, "GET", task.sandbox+"/readiness", token, "", 0, nil, 200)
		if ready["workspace_ready"] != true || ready["build_verified"] != true || ready["tools_ready"] != true {
			t.Fatalf("compiled task Guest was not verified before use: %v", ready)
		}
		requestJSON(t, server, "GET", task.sandbox+"/files?path=version-proof.json", outside, "", 0, nil, 404)
		terminal := callMCP(t, ctx, client, "sandbox_pty_open", map[string]any{
			"sandbox_id": launch["resource_id"], "executable": "/bin/busybox", "working_dir": ".",
			"args": []string{"sh", "-ec", `printf '%s\n' "$PATH" "$GOTOOLCHAIN"; command -v go; go version; go env GOROOT; printf 'verified\n'`},
			"rows": 24, "cols": 100, "idempotency_key": "go-terminal-" + task.version,
		}, "ok", "")
		_, output := pollPTY(t, ctx, server, token, task.sandbox+"/ptys/"+terminal["pty_id"].(string), "0", []byte("verified\r\n"))
		want := strings.Join([]string{task.path, "local", task.executable, "go version go" + task.version + " linux/amd64", task.goroot, "verified", ""}, "\r\n")
		if !bytes.Equal(output, []byte(want)) {
			t.Fatalf("PTY did not inherit the plan's Go activation: got %q, want %q", output, want)
		}
		wait(callMCP(t, ctx, client, "sandbox_pty_close", map[string]any{"sandbox_id": launch["resource_id"], "pty_id": terminal["pty_id"],
			"idempotency_key": "go-terminal-close-" + task.version}, "accepted", ""))
	}
	if tasks[0].workspace == tasks[1].workspace || tasks[0].sandbox == tasks[1].sandbox || tasks[0].plan == tasks[1].plan {
		t.Fatal("the two tasks share a writable resource")
	}
	for i := range tasks {
		task := &tasks[i]
		other := tasks[1-i].executable
		wrong := requestJSON(t, server, "POST", task.sandbox+"/exec", token, "bad-go-"+task.version, 0,
			platform.GuestAction{Executable: other, Args: []string{"version"}, WorkingDir: "/workspace", TimeoutSeconds: 5}, 409)
		if wrong["code"] != "GUEST_TOOL_MISMATCH" {
			t.Fatalf("the other compiled Go tool was not rejected: %v", wrong)
		}
		task.execution = requestJSON(t, server, "POST", task.sandbox+"/exec", token, "go-test-"+task.version, 0, platform.GuestAction{
			Executable: task.executable, Args: []string{"test", "-vet=off", "-p=1", "-count=1", "-timeout=35s", "-v", "."},
			WorkingDir: "/workspace", TimeoutSeconds: 110, Environment: map[string]string{
				"GOROOT": "/ignored-in-favor-of-the-plan", "GOTOOLCHAIN": "auto",
				"GOPROXY": "off", "GOSUMDB": "off", "CGO_ENABLED": "0", "GOCACHE": "/workspace/.cache/go-build", "GOTMPDIR": "/workspace",
			},
		}, 202)
	}
	for i := range tasks {
		task := &tasks[i]
		wait(task.execution)
		execution := requestJSON(t, server, "GET", "/api/v1/executions/"+task.execution["resource_id"].(string), token, "", 0, nil, 200)
		if execution["exit_code"] != float64(0) {
			t.Fatalf("Go %s test exited unsuccessfully: %v", task.version, execution)
		}
		file := requestJSON(t, server, "GET", task.sandbox+"/files?path=version-proof.json", token, "", 0, nil, 200)
		raw, err := base64.StdEncoding.DecodeString(file["content"].(string))
		if err != nil || json.Unmarshal(raw, &task.proof) != nil || task.proof.Version != "go"+task.version ||
			task.proof.GOROOT != task.goroot || task.proof.PATH != task.goroot+"/bin:"+task.path || task.proof.Toolchain != "local" || task.proof.UID != 1000 {
			t.Fatalf("the executed Go toolchain or environment did not match: %+v %v", task.proof, err)
		}
		workspace := "/api/v1/workspaces/" + task.workspace
		view := requestJSON(t, server, "GET", workspace, token, "", 0, nil, 200)
		if view["writer_lease_owner"] != owner.UserID {
			t.Fatal("the active task did not hold the expected writer lease")
		}
		save := callMCP(t, ctx, client, "workspace_checkpoint", map[string]any{"workspace_id": task.workspace,
			"expected_version": view["version"], "target_durability": "host_local", "idempotency_key": "go-save-" + task.version}, "accepted", "")
		wait(save)
		wait(requestJSON(t, server, "DELETE", task.sandbox, token, "go-stop-"+task.version, 0, map[string]any{}, 202))
		stopped := requestJSON(t, server, "GET", workspace, token, "", 0, nil, 200)
		if stopped["writer_lease_owner"] != nil || stopped["checkpoint_generation"] != float64(1) {
			t.Fatalf("the task's saved generation or released lease was not observable: %v", stopped)
		}
		stored := requestJSON(t, server, "GET", workspace+"/files", token, "", 0, nil, 200)
		verified := false
		for _, raw := range stored["files"].([]any) {
			entry := raw.(map[string]any)
			if entry["path"] == "version-proof.json" && entry["sha256"] == file["sha256"] {
				verified = true
			}
		}
		if !verified {
			t.Fatal("the durable workspace did not contain its own Guest evidence")
		}
		t.Logf("version=%s command=%s goroot=%s pty_path=%s workspace=%s content_sha256=%s",
			task.proof.Version, task.executable, task.proof.GOROOT, task.path, task.workspace, file["sha256"])
	}
	first, second := tasks[0].proof, tasks[1].proof
	if overlap := min(first.End, second.End) - max(first.Begin, second.Begin); overlap <= 0 {
		t.Fatalf("the recorded Guest test processes did not overlap: %+v, %+v", first, second)
	} else {
		t.Logf("same rootfs=%s two actual Go test processes overlapped for %s", binding.CatalogArtifact.RootFSDigest, time.Duration(overlap))
	}
	unavailable := requestJSON(t, server, "POST", "/api/v1/environments/resolve", token, "unknown-go-version", 0, map[string]any{
		"project_id": projectID, "project_revision_manifest_id": revision,
		"environment_context": map[string]any{"scope": map[string]any{"kind": "project"}, "task_kind": "develop", "role": "workspace"},
		"environment_request": map[string]any{"mode": "profile", "profile_id": profile("1.26.0")},
	}, 200)
	if unavailable["plan"] != nil || unavailable["environment_resolution"].(map[string]any)["status"] != "incompatible" {
		t.Fatalf("the image silently granted an unobserved Go version: %v", unavailable)
	}
}
