//go:build linux && amd64

package platform_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"runisle/internal/platform"
	"runisle/internal/runtime"
)

// Requires a disposable PostgreSQL cluster and a dedicated Native Host Agent
// with the workspace service and Git available inside its non-networked Guest.
// All remote data comes from an in-process TLS fixture on the same host.
func TestPostgresRemoteImportNativeKVM(t *testing.T) {
	socket, agent := os.Getenv("RUNISLE_NATIVE_SOCKET"), os.Getenv("RUNISLE_NATIVE_GUEST_AGENT_SHA256")
	if socket == "" || len(agent) != 64 || os.Getenv("RUNISLE_GIT_IMPORT_KVM") != "1" {
		t.Skip("requires an isolated Native Host Agent and Git test Guest")
	}
	ctx, stop := context.WithTimeout(t.Context(), 105*time.Second)
	defer stop()
	f, importSource := remoteImportActor(t, ctx)
	guest, info, err := runtime.NewNativeClient(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	const instance, template = "isolated-native", "ordinary-git"
	if err = f.Service.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: f.Owner.TenantID, TemplateRevisionID: template, InstanceID: instance, BuildRef: info.BuildRef, BuildMarkerSHA256: info.MarkerSHA256, Provider: guest, CatalogArtifact: platform.PinnedEnvironmentArtifact{
		Kind: "firecracker", KernelDigest: "sha256:" + info.KernelSHA256, RootFSDigest: "sha256:" + info.RootFSSHA256, GuestAgentDigest: "sha256:" + agent, FirecrackerVersion: runtime.NativeFirecrackerVersion}}); err != nil {
		t.Fatal(err)
	}
	worker, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); f.Service.RunWorker(worker) }()
	defer func() { cancel(); <-done }()
	api := pushConsoleServer(t, f.RepositoryPushFixture)
	uploaded := int64(0)
	type row = map[string]any
	send := func(method, path string, body any, key string, version, status int) row {
		t.Helper()
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		request, err := http.NewRequestWithContext(ctx, method, api.URL+"/api/v1"+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+f.Token)
		if method != "GET" {
			if key == "" {
				key = platform.NewID("invocation")
			}
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Idempotency-Key", key)
		}
		if version != 0 {
			request.Header.Set("If-Match", strconv.Quote(strconv.Itoa(version)))
		}
		if strings.HasPrefix(path, "/uploads/") && method == "PUT" {
			uploaded += request.ContentLength
		}
		resp, err := api.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var value row
		if err = json.NewDecoder(resp.Body).Decode(&value); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			problem, _ := value["error"].(row)
			t.Fatalf("%s /%s got %d expected %d (%v / %v)", method, strings.Split(path, "/")[1], resp.StatusCode, status, value["code"], problem["code"])
		}
		return value
	}
	get := func(path string) row { t.Helper(); return send("GET", path, nil, "", 0, 200) }
	wait := func(op row) row {
		t.Helper()
		for {
			got := get("/operations/" + op["operation_id"].(string))
			switch got["state"] {
			case "succeeded":
				return got
			case "failed", "cancelled":
				t.Fatalf("operation ended %v %v", got["state"], got["error_code"])
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(80 * time.Millisecond):
			}
		}
	}
	post := func(path string, body any) row { t.Helper(); return send("POST", path, body, "", 0, 202) }
	release := func(box string) {
		t.Helper()
		wait(send("DELETE", box, row{}, "", 0, 202))
		h := send("POST", "/hosts/"+instance+"/probe", row{}, "", 0, 200)
		if h["reserved_guests"] != float64(0) || h["capacity"].(row)["active_guests"] != float64(0) {
			t.Fatal("Guest not released")
		}
	}
	project := f.Input.Project
	const first = "first imported version\n"
	f.AddSHA1Commit(t, ctx, first)
	op := importSource("http", "import", nil, 201)
	revision := op["result_source_import"].(row)["project_revision_manifest_id"].(string)
	f.CheckRemoteImport(t, ctx, revision, first)
	before := f.Wire.Load()
	if before <= 0 || importSource("modern", "import", nil, 201)["operation_id"] != op["operation_id"] || f.Reads.Load() != 3 {
		t.Fatal("import or replay mismatch")
	}
	seed := post("/sandboxes", row{"project_id": project, "template_id": template, "vcpu": 1, "memory_mb": 192})
	wait(seed)
	probe := "/sandboxes/" + seed["resource_id"].(string)
	wait(post(probe+"/image-probe", row{}))
	release(probe)
	open := func(key, mode string, base row, workspace string) (string, row) {
		t.Helper()
		req := row{"explicit_project_id": project, "requested_vcpu": 1, "requested_memory_mb": 192, "resume_mode": mode}
		if base != nil {
			req["baseline"] = base
		}
		if workspace != "" {
			req["workspace_id"] = workspace
		}
		start := send("POST", "/sessions/open", req, key, 0, 200)
		if start["operation_id"] == nil {
			t.Fatal("session not enqueued", mode, start["stage"], start["required_action"])
		}
		wait(start)
		ready := send("POST", "/sessions/open", req, key, 0, 200)
		if ready["stage"] != "ready" || ready["guest_agent_ready"] != true || ready["tools_ready"] != true || ready["image_ready"] != true || ready["workspace_ready"] != true || start["operation_id"] != ready["operation_id"] {
			t.Fatal("not ready", mode, ready["stage"])
		}
		box := "/sandboxes/" + ready["sandbox_id"].(string)
		if get(box + "/network")["mode"] != "disabled" {
			t.Fatal("unexpected network mode")
		}
		return box, ready
	}
	git := func(box string, args ...string) string {
		t.Helper()
		op := post(box+"/exec", platform.GuestAction{Executable: "/usr/bin/git", Args: args, WorkingDir: "/workspace", TimeoutSeconds: 5})
		wait(op)
		res := get("/executions/" + op["resource_id"].(string))
		if res["exit_code"] != float64(0) {
			t.Fatal("guest Git", args[0], res["exit_code"], res["stderr"])
		}
		return res["stdout"].(string)
	}
	check := func(box, head, index, worktree string) {
		t.Helper()
		if strings.TrimSpace(git(box, "rev-parse", "HEAD")) != head || git(box, "show", ":README") != index || get(box + "/files?path=README")["sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte(worktree))) {
			t.Fatal("Guest HEAD, index or worktree mismatch")
		}
	}
	firstHead := f.Heads[0]
	box, saved := open("saved", "new_from_saved_revision", row{"project_revision_manifest_id": revision}, "")
	check(box, firstHead, first, first)
	if f.Wire.Load() != before || f.Reads.Load() != 3 {
		t.Fatal("saved revision contacted remote")
	}
	const staged, dirty = "saved staged version\n", "private uncommitted version\n"
	edit := func(value string) {
		t.Helper()
		sum := get(box + "/files?path=README")["sha256"]
		send("PUT", box+"/files", row{"path": "README", "content": value, "encoding": "utf8", "expected_sha256": sum}, "", 0, 200)
	}
	edit(staged)
	git(box, "add", "--", "README")
	edit(dirty)
	wid := saved["workspace_ids"].([]any)[0].(string)
	ws := "/workspaces/" + wid
	cp := wait(send("POST", ws+"/checkpoints", row{"target_durability": "host_local"}, "cp", int(get(ws)["version"].(float64)), 202))["result_checkpoint"].(row)
	if cp["durability"] != "saved_local" {
		t.Fatal("checkpoint not persisted")
	}
	release(box)
	const second = "new upstream bytes\n"
	f.AddSHA1Commit(t, ctx, second)
	fresh, changed := open("fresh", "new_from_remote_ref", row{"remote_ref": "main"}, "")
	check(fresh, f.Heads[0], second, second)
	if f.Reused.Load() != 1 || f.Wire.Load() <= before || changed["workspace_ids"].([]any)[0] == wid || changed["sandbox_id"] == saved["sandbox_id"] {
		t.Fatal("incremental branch was not isolated")
	}
	release(fresh)
	bytes, requests := f.Wire.Load(), f.Reads.Load()
	same, _ := open("cached", "new_from_remote_ref", row{"remote_ref": "main"}, "")
	check(same, f.Heads[0], second, second)
	if f.Wire.Load() != bytes || f.Reads.Load() <= requests {
		t.Fatal("unchanged tip was not rechecked and reused")
	}
	release(same)
	f.DisconnectRemote()
	f.Retire(t, ctx)
	requests = f.Reads.Load()
	again, _ := open("continue", "continue_workspace", nil, wid)
	check(again, firstHead, staged, dirty)
	release(again)
	recovered, restored := open("recover", "new_from_saved_revision", row{"checkpoint_id": cp["checkpoint_id"]}, "")
	check(recovered, firstHead, staged, dirty)
	if restored["workspace_ids"].([]any)[0] == wid || restored["session_id"] == saved["session_id"] {
		t.Fatal("checkpoint did not isolate a new session")
	}
	release(recovered)
	if f.Reads.Load() != requests || uploaded != 0 || get("/projects/" + project)["project_revision_manifest_id"] != revision {
		t.Fatal("offline restore changed the project or required uploads")
	}
	t.Logf("Jailer verified 5 sessions, four readiness flags, disabled network, actual Git HEAD/index/dirty bytes, offline saved_local restore, host active=reserved=0, client_source_upload_bytes=%d remote_initial=%d incremental=%d unchanged=0", uploaded, before, bytes-before)
}
