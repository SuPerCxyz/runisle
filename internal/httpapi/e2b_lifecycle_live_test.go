package httpapi

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"runisle/internal/guestarchive"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func TestPostgresLiveE2BWorkspaceLifecycle(t *testing.T) {
	apiOrigin, helper := os.Getenv("RUNISLE_TEST_E2B_API_ORIGIN"), os.Getenv("RUNISLE_TEST_E2B_HELPER_SHA")
	if apiOrigin == "" || helper == "" {
		t.Skip("requires an isolated E2B Embed and a pinned Workspace test build")
	}
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("RUNISLE_TEST_DATABASE_URL must point to an isolated test database")
	}
	keyFile := os.Getenv("RUNISLE_TEST_E2B_API_KEY_FILE")
	info, err := os.Lstat(keyFile)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() < 1 || info.Size() > 4096 {
		t.Fatal("the E2B test API key must be supplied in a private regular file")
	}
	key, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal("cannot read the E2B test API key file")
	}
	provider, err := runtime.NewE2B(runtime.E2BConfig{APIOrigin: apiOrigin, ProxyOrigin: os.Getenv("RUNISLE_TEST_E2B_PROXY_ORIGIN"),
		APIKey: strings.TrimSpace(string(key)), TeamID: os.Getenv("RUNISLE_TEST_E2B_TEAM_ID"), GuestUser: os.Getenv("RUNISLE_TEST_E2B_GUEST_USER"),
		WorkspaceHelperSHA256: helper})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("e2b-live"), "E2B Workspace acceptance", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, foreign, err := server.Bootstrap(ctx, platform.NewID("outside"), "Separate tenant", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	const template = "acceptance-template"
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "e2b-workspace-live", TemplateRevisionID: template,
		BuildRef: os.Getenv("RUNISLE_TEST_E2B_BUILD_REF"), BuildMarkerSHA256: os.Getenv("RUNISLE_TEST_E2B_MARKER_SHA"), Provider: provider}); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("RUNISLE_TEST_E2B_AUTO") == "1" {
		if err := server.ConfigureCheckpointInterval("30"); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "E2B Workspace"}, 201)
	projectID, base := project["project_id"].(string), project["project_revision_manifest_id"].(string)
	file := []byte{0, 1, 2, 0xef, 0x10, 0xa0}
	ref := object(file)
	upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "upload", 0, map[string]any{
		"project_id": projectID, "chunks": []platform.ObjectRef{ref},
	}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, file, 204).Body.Close()
	revision := requestJSON(t, server, "POST", "/api/v1/projects/"+projectID+"/sync", token, "source", 1, platform.SyncSource{
		SourceType: "directory", Name: "Acceptance input", MountPath: "src", BaseRevisionID: &base,
		Changes: []platform.FileChange{{Path: "original.bin", File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}}},
	}, 201)
	ownSandbox := func(operation map[string]any) string {
		t.Helper()
		raw, _ := operation["operation_id"].(string)
		if raw == "" {
			t.Fatalf("runtime creation did not provide an operation: %v", operation)
		}
		key := strings.ReplaceAll(raw, "_", "-")
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			instance, err := provider.FindCreation(cleanup, key)
			if err == nil {
				err = provider.Kill(cleanup, runtime.Ref{ID: instance.ID, CreationKey: key})
			}
			if err != nil && !runtime.IsMissing(err) {
				t.Error("owned acceptance Guest cleanup could not be confirmed", err)
			}
		})
		return key
	}
	if os.Getenv("RUNISLE_TEST_E2B_AUTO") == "1" {
		get := func(path string) map[string]any {
			t.Helper()
			return requestJSON(t, server, "GET", path, token, "", 0, nil, 200)
		}
		ws := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "auto-files", 0, map[string]any{"project_id": projectID, "name": "Periodic", "base_revision": revision["project_revision_manifest_id"]}, 201)
		base := "/api/v1/workspaces/" + ws["workspace_id"].(string)
		first := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "auto-first", 0, map[string]any{"project_id": projectID, "template_id": template, "workspace_ids": []any{ws["workspace_id"]}, "lifecycle_policy": map[string]any{"checkpoint_before_delete": false}}, 202)
		ownSandbox(first)
		waitE2BWorkspaceOperation(t, ctx, server, token, first)
		path := "/api/v1/sandboxes/" + first["resource_id"].(string)
		ready := func() map[string]any { return get(path + "/readiness") }
		if r := ready(); r["checkpoint_before_delete"] != false || r["checkpoint_interval_seconds"] != float64(30) {
			t.Fatal("period and deadline policies were not independently applied")
		}
		save := func(key, content, digest string) {
			t.Helper()
			requestJSON(t, server, "PUT", path+"/files", token, key, 0, map[string]any{"path": "src/original.bin", "content": content, "encoding": "utf8", "expected_sha256": digest}, 200)
		}
		const periodic = "periodic E2B checkpoint\n"
		const final = "before termination\n"
		initial := get(base)["last_checkpoint_id"]
		save("periodic", periodic, ref.SHA256)
		active := ready()["runtime_budget"].(map[string]any)["last_activity_at"]
		waitMatrixCondition(t, ctx, func() bool { return get(base)["last_checkpoint_id"] != initial })
		firstSaved := get(base)["last_checkpoint_id"]
		if firstSaved == nil || ready()["runtime_budget"].(map[string]any)["last_activity_at"] != active {
			t.Fatal("periodic capture missing or refreshed idle")
		}
		save("final", final, object([]byte(periodic)).SHA256)
		deadline := time.Now().Add(16 * time.Second).UTC().Truncate(time.Second)
		requestJSON(t, server, "PATCH", path+"/lifecycle-policy", token, "enable", int(get(path)["version"].(float64)), map[string]any{"policy": map[string]any{"checkpoint_before_delete": true, "delete_at": deadline}}, 200)
		waitMatrixCondition(t, ctx, func() bool { return get(path)["state"] == "DELETED" })
		evidence, ok := ready()["hard_expiry"].(map[string]any)
		if !ok || evidence["save_state"] != "idle" || evidence["last_checkpoint_id"] == firstSaved || evidence["last_checkpoint_generation"] != float64(2) || evidence["native_recovery"] != nil || evidence["unconfirmed_since"] == nil {
			t.Fatalf("unexpected E2B save evidence: %v", evidence)
		}
		for id, want := range map[string]string{firstSaved.(string): periodic, evidence["last_checkpoint_id"].(string): final} {
			archive, err := server.WorkspaceArchive(ctx, owner, ws["workspace_id"].(string), id)
			if err != nil {
				t.Fatal(err)
			}
			r := tar.NewReader(archive)
			entry, err := r.Next()
			if err != nil || entry.Name != "src/original.bin" {
				t.Fatal("missing E2B checkpoint file")
			}
			data, err := io.ReadAll(r)
			if err != nil || string(data) != want {
				t.Fatal("E2B recovery bytes did not match Guest data")
			}
			if err := archive.Close(); err != nil {
				t.Fatal(err)
			}
		}
		t.Log("E2B periodic and pre-delete captures restored distinct bytes after termination")
		return
	}
	if os.Getenv("RUNISLE_TEST_E2B_ATTACH") == "1" {
		get := func(path string) map[string]any { return requestJSON(t, server, "GET", path, token, "", 0, nil, 200) }
		wait := func(op map[string]any) { waitE2BWorkspaceOperation(t, ctx, server, token, op) }
		ws := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "files", 0, map[string]any{
			"project_id": projectID, "name": "Attachment", "base_revision": revision["project_revision_manifest_id"],
		}, 201)
		id := ws["workspace_id"].(string)
		base := "/api/v1/workspaces/" + id
		first := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "first", 0, map[string]any{
			"project_id": projectID, "template_id": template, "workspace_ids": []string{id},
		}, 202)
		ownSandbox(first)
		wait(first)
		sandbox := first["resource_id"].(string)
		path := "/api/v1/sandboxes/" + sandbox
		original := get(path)
		if get(path + "/files?path=src%2Foriginal.bin")["sha256"] != ref.SHA256 {
			t.Fatal("E2B workspace did not contain the input bytes")
		}
		content := "saved before E2B detach\n"
		requestJSON(t, server, "PUT", path+"/files", token, "update", 0, map[string]any{
			"path": "src/original.bin", "content": content, "encoding": "utf8", "expected_sha256": ref.SHA256,
		}, 200)
		wait(requestJSON(t, server, "POST", path+"/stop", token, "stop", 0, map[string]any{"save_workspace": true}, 202))
		checkpoint := get(base)["last_checkpoint_id"]
		if checkpoint == nil || get(path + "/readiness")["workspace_attachment_action"] != "detach" {
			t.Fatal("E2B stop did not leave a verified checkpoint")
		}
		mounts := base + "/attachments"
		detached := requestJSON(t, server, "DELETE", mounts+"/"+sandbox, token, "detach", 0, map[string]any{}, 200)
		if detached["observed_mount_state"] != "detached" || get(base)["last_checkpoint_id"] != checkpoint || get(path)["state"] != "STOPPED" {
			t.Fatal("E2B detach did not preserve the workspace and stop")
		}
		requestJSON(t, server, "POST", mounts, foreign, "attach", 0, map[string]any{"sandbox_id": sandbox}, 404)
		attached := callMCP(t, ctx, connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol), "workspace_attach", map[string]any{
			"workspace_id": id, "sandbox_id": sandbox, "idempotency_key": "attach",
		}, "accepted", "")
		ownSandbox(attached)
		wait(attached)
		replay := requestJSON(t, server, "POST", mounts, token, "attach", 0, map[string]any{"sandbox_id": sandbox}, 202)
		after := get(path)
		if replay["operation_id"] != attached["operation_id"] || get("/api/v1/operations/" + attached["operation_id"].(string))["observed_mount_state"] != "materialized" ||
			after["provider_sandbox_id"] == original["provider_sandbox_id"] || after["hard_expires_at"] != original["hard_expires_at"] || get(path + "/readiness")["workspace_ready"] != true ||
			get(base + "/storage")["attached_sandbox_id"] != sandbox || get(path + "/files?path=src%2Foriginal.bin")["sha256"] != object([]byte(content)).SHA256 {
			t.Fatal("E2B attachment changed ownership, receipt, checkpoint contents or deadline")
		}
		wait(requestJSON(t, server, "POST", path+"/stop", token, "stop-new", 0, map[string]any{"save_workspace": true}, 202))
		if get(base)["writer_lease_owner"] != nil {
			t.Fatal("E2B attachment retained the old writer lease")
		}
		t.Logf("E2B Guest shutdown, detach, restore, replay, file digest and lease release verified sha256=%s", object([]byte(content)).SHA256)
		return
	}
	seed := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "seed-build", 0, map[string]any{
		"project_id": projectID, "template_id": template,
	}, 202)
	ownSandbox(seed)
	waitE2BWorkspaceOperation(t, ctx, server, token, seed)
	seedBox := "/api/v1/sandboxes/" + seed["resource_id"].(string)
	buildShape := requestJSON(t, server, "GET", seedBox, token, "", 0, nil, 200)
	waitE2BWorkspaceOperation(t, ctx, server, token, requestJSON(t, server, "POST", seedBox+"/image-probe", token, "probe-build", 0, map[string]any{}, 202))
	waitE2BWorkspaceOperation(t, ctx, server, token, requestJSON(t, server, "POST", seedBox+"/kill", token, "end-probe", 0, map[string]any{}, 202))
	waitE2BWorkspaceOperation(t, ctx, server, token, requestJSON(t, server, "POST", seedBox+"/reconcile", token, "confirm-end-probe", 0, map[string]any{}, 202))
	open := map[string]any{"explicit_project_id": projectID, "resume_mode": "new_from_saved_revision",
		"baseline":         map[string]any{"project_revision_manifest_id": revision["project_revision_manifest_id"]},
		"lifecycle_policy": map[string]string{"hard_expires_at": time.Now().Add(6 * time.Minute).UTC().Format(time.RFC3339)}}
	open["requested_vcpu"] = int(buildShape["vcpu"].(float64)) + 1
	ineligible := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "wrong-shape", 0, open, 200)
	if ineligible["sandbox_id"] != nil || ineligible["operation_id"] != nil ||
		ineligible["environment_resolution"].(map[string]any)["status"] != "incompatible" {
		t.Fatalf("a mismatching build resource request was allocated: %v", ineligible)
	}
	delete(open, "requested_vcpu")
	created := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "open-session", 0, open, 200)
	creationKey := ownSandbox(created)
	boxID, workspaceID := created["sandbox_id"].(string), created["workspace_ids"].([]any)[0].(string)
	box := "/api/v1/sandboxes/" + boxID
	waitE2BWorkspaceOperation(t, ctx, server, token, created)
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	open["idempotency_key"] = "open-session"
	opened := callMCP(t, ctx, client, "session_open", open, "ok", "")
	if opened["stage"] != "ready" || opened["operation_id"] != created["operation_id"] || opened["sandbox_id"] != boxID {
		t.Fatalf("the real E2B Workspace did not become ready through session_open: %v", opened)
	}
	running := requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
	if running["vcpu"] != buildShape["vcpu"] || running["memory_mb"] != buildShape["memory_mb"] {
		t.Fatalf("the actual launch did not match the measured build's defaults: %v %v", running, buildShape)
	}
	t.Logf("session=%s sandbox=%s verified default vCPU=%v memory MiB=%v", opened["session_id"], boxID, running["vcpu"], running["memory_mb"])
	ready := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	if ready["workspace_ready"] != true || ready["build_verified"] != true || ready["guest_agent_ready"] != true {
		t.Fatalf("fixed Workspace was not published as ready: %v", ready)
	}
	requestJSON(t, server, "GET", box, foreign, "", 0, nil, 404)
	if mode := os.Getenv("RUNISLE_TEST_E2B_TRANSFER"); mode != "" {
		exerciseGuestTransfers(t, ctx, server, client, token, foreign, projectID, boxID, mode == "legacy")
		if mode == "legacy" {
			return
		}
	}
	if os.Getenv("RUNISLE_TEST_E2B_ISOLATION") == "1" {
		verifyLiveE2BIsolation(t, ctx, server, client, boxID, token, foreign)
	}
	var directoryCursor string
	if mode := os.Getenv("RUNISLE_TEST_E2B_DIRECTORY"); mode != "" {
		watch := map[string]any{"sandbox_id": boxID, "path": "src"}
		if mode == "legacy" {
			callMCP(t, ctx, client, "sandbox_list_files", watch, "error", "UNSUPPORTED_CAPABILITY")
			t.Log("the older pinned helper rejected directory access without modifying the Guest")
		} else {
			snapshot := callMCP(t, ctx, client, "sandbox_watch_directory", watch, "ok", "")
			directoryCursor = snapshot["next_cursor"].(string)
			if len(snapshot["items"].([]any)) != 0 || directoryCursor == "" {
				t.Fatal("initial directory baseline missing")
			}
			newDirectory := map[string]any{"sandbox_id": boxID, "path": "src/追踪", "idempotency_key": "new-dir"}
			createdDir := callMCP(t, ctx, client, "sandbox_mkdir", newDirectory, "ok", "")
			replay := requestJSON(t, server, "POST", box+"/files/mkdir", token, "new-dir", 0, map[string]any{"path": "src/追踪"}, 201)
			if replay["path"] != createdDir["path"] || createdDir["type"] != "directory" {
				t.Fatal("REST/MCP mkdir receipts differ")
			}
			requestJSON(t, server, "POST", box+"/files/mkdir", token, "new-dir", 0, map[string]any{"path": "src/different"}, 409)
			requestJSON(t, server, "POST", box+"/files/mkdir", token, "new-duplicate", 0, map[string]any{"path": "src/追踪"}, 409)
			requestJSON(t, server, "GET", box+"/files/list?path=src", foreign, "", 0, nil, 404)
			callMCP(t, ctx, client, "sandbox_list_files", map[string]any{"sandbox_id": boxID, "path": "../"}, "error", "INVALID_ARGUMENT")
			list := callMCP(t, ctx, client, "sandbox_list_files", map[string]any{"sandbox_id": boxID, "path": "src", "limit": 1}, "ok", "")
			if list["items"].([]any)[0].(map[string]any)["path"] != "src/original.bin" {
				t.Fatal("Guest directory lost imported file")
			}
			second := requestJSON(t, server, "GET", box+"/files/list?path=src&limit=1&cursor="+list["next_cursor"].(string), token, "", 0, nil, 200)
			if second["next_cursor"] != nil || second["items"].([]any)[0].(map[string]any)["path"] != "src/追踪" {
				t.Fatal("Guest directory lost created path")
			}
			watch["cursor"] = directoryCursor
			changed := callMCP(t, ctx, client, "sandbox_watch_directory", watch, "ok", "")
			if len(changed["items"].([]any)) != 1 || changed["next_cursor"] == directoryCursor {
				t.Fatal("Guest directory change not detected")
			}
			directoryCursor = changed["next_cursor"].(string)
			watch["cursor"] = directoryCursor
			same := callMCP(t, ctx, client, "sandbox_watch_directory", watch, "ok", "")
			if len(same["items"].([]any)) != 0 || same["next_cursor"] != directoryCursor {
				t.Fatal("Guest directory watcher reported duplicate changes")
			}
			t.Log("real E2B Guest mkdir replay, list pagination, watch cursor, duplicate, traversal and tenant checks passed")
		}
	}
	initial := callMCP(t, ctx, client, "sandbox_read_file", map[string]any{
		"sandbox_id": boxID, "path": "src/original.bin", "offset": 1, "max_bytes": 3,
	}, "ok", "")
	if initial["content"] != base64.StdEncoding.EncodeToString(file[1:4]) || initial["sha256"] != ref.SHA256 || initial["truncated"] != true {
		t.Fatalf("Guest range differs from the imported checkpoint: %v", initial)
	}
	const updated = "changed inside E2B\n"
	written := requestJSON(t, server, "PUT", box+"/files", token, "write", 0, map[string]any{
		"path": "src/original.bin", "content": updated, "encoding": "utf8", "expected_sha256": ref.SHA256,
	}, 200)
	requestJSON(t, server, "PUT", box+"/files", token, "write-stale", 0, map[string]any{
		"path": "src/original.bin", "content": "stale", "encoding": "utf8", "expected_sha256": ref.SHA256,
	}, 409)
	view := requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
	version := int(view["version"].(float64))
	hard := time.Now().Add(4 * time.Minute).UTC().Truncate(time.Second)
	policy := map[string]any{"hard_expires_at": hard.Format(time.RFC3339), "paused_retention_seconds": 3600}
	requestJSON(t, server, "PATCH", box+"/lifecycle-policy", token, "stale-policy", version-1, map[string]any{"policy": policy}, 409)
	changed := callMCP(t, ctx, client, "sandbox_set_lifecycle_policy", map[string]any{
		"sandbox_id": boxID, "policy": policy, "expected_version": version, "idempotency_key": "policy",
	}, "ok", "")
	changedDeadline, _ := time.Parse(time.RFC3339Nano, changed["hard_expires_at"].(string))
	if !changedDeadline.Equal(hard) {
		t.Fatalf("hard deadline was not durably shortened: %v", changed)
	}
	until := time.After(20 * time.Second)
	for {
		state := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
		end, _ := state["provider_end_at"].(string)
		providerEnd, _ := time.Parse(time.RFC3339Nano, end)
		if state["provider_paused_retention_seconds"] == float64(3600) && !providerEnd.IsZero() && !providerEnd.After(hard) {
			break
		}
		select {
		case <-until:
			t.Fatalf("running E2B deadline or paused retention was not observed: %v", state)
		case <-time.After(250 * time.Millisecond):
		}
	}
	writeMemory := requestJSON(t, server, "POST", box+"/exec", token, "memory", 0, map[string]any{
		"executable": "/usr/bin/sh", "args": []string{"-ec", "printf 'live memory' > /dev/shm/runisle-lifecycle"},
		"working_dir": "/workspace", "timeout_seconds": 10,
	}, 202)
	waitE2BWorkspaceOperation(t, ctx, server, token, writeMemory)
	paused := callMCP(t, ctx, client, "sandbox_pause", map[string]any{"sandbox_id": boxID, "idempotency_key": "pause"}, "accepted", "")
	waitE2BWorkspaceOperation(t, ctx, server, token, paused)
	view = requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
	pausedReady := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	retention, _ := view["provider_paused_expires_at"].(string)
	retained, _ := time.Parse(time.RFC3339Nano, retention)
	pausedDeadline, _ := time.Parse(time.RFC3339Nano, view["hard_expires_at"].(string))
	if view["state"] != "HIBERNATED" || view["provider_state"] != "paused" || !pausedDeadline.Equal(hard) ||
		!retained.After(hard) || pausedReady["provider_pause_mode"] != "full" || pausedReady["provider_end_at"] != nil || pausedReady["guest_agent_ready"] != false {
		t.Fatalf("E2B paused state or independent retention is incorrect: %v %v", view, pausedReady)
	}
	waitE2BWorkspaceOperation(t, ctx, server, token, requestJSON(t, server, "POST", box+"/unhibernate", token, "resume", 0, map[string]any{}, 202))
	resumed := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	if resumed["incarnation_id"] == ready["incarnation_id"] || resumed["guest_agent_ready"] != true || resumed["workspace_ready"] != true || resumed["provider_pause_mode"] != nil {
		t.Fatalf("E2B did not confirm the resumed incarnation and fixed Workspace: %v", resumed)
	}
	if directoryCursor != "" {
		callMCP(t, ctx, client, "sandbox_watch_directory", map[string]any{"sandbox_id": boxID, "path": "src", "cursor": directoryCursor}, "error", "INVALID_ARGUMENT")
		listing := requestJSON(t, server, "GET", box+"/files/list?path=src", token, "", 0, nil, 200)
		if len(listing["items"].([]any)) != 2 {
			t.Fatal("E2B resume did not retain the Guest directory")
		}
		t.Log("directory survived E2B full pause, restored Guest refused the prior incarnation's cursor")
	}
	memory := requestJSON(t, server, "POST", box+"/exec", token, "read-memory", 0, map[string]any{
		"executable": "/usr/bin/cat", "args": []string{"/dev/shm/runisle-lifecycle"}, "working_dir": "/workspace", "timeout_seconds": 10,
	}, 202)
	waitE2BWorkspaceOperation(t, ctx, server, token, memory)
	execution := requestJSON(t, server, "GET", "/api/v1/executions/"+memory["resource_id"].(string), token, "", 0, nil, 200)
	if execution["stdout"] != "live memory" || execution["exit_code"] != float64(0) {
		t.Fatalf("Guest tmpfs did not survive a full memory pause: %v", execution)
	}
	view = requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
	owned := runtime.Ref{ID: view["provider_sandbox_id"].(string), CreationKey: creationKey}
	var exported bytes.Buffer
	archive, err := provider.ExportWorkspace(ctx, owned, guestarchive.Binding{WorkspaceID: workspaceID, IncarnationID: resumed["incarnation_id"].(string),
		Generation: 0, LeaseEpoch: 1}, []string{"src/original.bin"}, &exported)
	if err != nil || !archive.Valid() {
		t.Fatalf("Guest archive could not be exported and verified: %+v %v", archive, err)
	}
	tarReader := tar.NewReader(&exported)
	entry, err := tarReader.Next()
	if err != nil || entry.Name != "src/original.bin" {
		t.Fatalf("unexpected Guest archive entry: %+v %v", entry, err)
	}
	data, err := io.ReadAll(tarReader)
	if err != nil || string(data) != updated || written["content_sha256"] != object(data).SHA256 {
		t.Fatal("Guest archive did not preserve the recovered file bytes or digest")
	}
	if os.Getenv("RUNISLE_TEST_E2B_CHECKPOINT") == "1" {
		workspace := "/api/v1/workspaces/" + workspaceID
		view := requestJSON(t, server, "GET", workspace, token, "", 0, nil, 200)
		checkpoint := requestJSON(t, server, "POST", workspace+"/checkpoints", token, "save-guest", int(view["version"].(float64)),
			map[string]any{"target_durability": "host_local"}, 202)
		waitE2BWorkspaceOperation(t, ctx, server, token, checkpoint)
		result := callMCP(t, ctx, client, "operation_get", map[string]any{"operation_id": checkpoint["operation_id"]}, "ok", "")
		evidence := result["result_checkpoint"].(map[string]any)
		if evidence["checkpoint_generation"] != float64(1) || evidence["durability"] != "saved_local" {
			t.Fatalf("the running E2B Guest did not publish the next checkpoint: %v", evidence)
		}
		restored, err := server.WorkspaceArchive(ctx, owner, workspaceID, evidence["checkpoint_id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		defer restored.Close()
		tar := tar.NewReader(restored)
		entry, err := tar.Next()
		if err != nil || entry.Name != "src/original.bin" {
			t.Fatalf("persisted archive entry: %+v %v", entry, err)
		}
		persisted, err := io.ReadAll(tar)
		if err != nil || !bytes.Equal(persisted, data) {
			t.Fatalf("persisted E2B bytes differ from edited Guest content: %v", err)
		}
		t.Logf("saved E2B Guest checkpoint %v and read back %d bytes, sha256=%s", evidence["checkpoint_id"], len(persisted), object(persisted).SHA256)
	}
	if os.Getenv("RUNISLE_TEST_E2B_HARD_EXPIRY") == "1" {
		if os.Getenv("RUNISLE_TEST_E2B_CHECKPOINT") != "1" {
			t.Fatal("hard deadline acceptance requires RUNISLE_TEST_E2B_CHECKPOINT=1")
		}
		workspace := "/api/v1/workspaces/" + workspaceID
		saved := requestJSON(t, server, "GET", workspace, token, "", 0, nil, 200)
		const unsaved = "written after the last confirmed checkpoint\n"
		requestJSON(t, server, "PUT", box+"/files", token, "write-after-checkpoint", 0, map[string]any{
			"path": "src/original.bin", "content": unsaved, "encoding": "utf8", "expected_sha256": object(data).SHA256,
		}, 200)
		view := requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
		deadline := time.Now().Add(18 * time.Second).UTC().Truncate(time.Second)
		requestJSON(t, server, "PATCH", box+"/lifecycle-policy", token, "expire-live", int(view["version"].(float64)),
			map[string]any{"policy": map[string]any{"hard_expires_at": deadline.Format(time.RFC3339), "checkpoint_before_delete": false}}, 200)
		state, evidence := waitLiveE2BHardExpiry(t, server, token, box, provider, owned, deadline)
		if evidence["last_checkpoint_id"] != saved["last_checkpoint_id"] || evidence["last_checkpoint_generation"] != float64(1) || evidence["uncheckpointed_changes_possible"] != true {
			t.Fatalf("hard deadline evidence lost the last confirmed recovery point: %v", evidence)
		}
		requestJSON(t, server, "GET", box+"/readiness", foreign, "", 0, nil, 404)
		recovered, err := server.WorkspaceArchive(ctx, owner, workspaceID, saved["last_checkpoint_id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		defer recovered.Close()
		files := tar.NewReader(recovered)
		entry, err := files.Next()
		if err != nil || entry.Name != "src/original.bin" {
			t.Fatalf("unexpected deadline recovery archive entry: %+v %v", entry, err)
		}
		persisted, err := io.ReadAll(files)
		if err != nil || !bytes.Equal(persisted, data) {
			t.Fatalf("deadline recovery checkpoint bytes changed: %v", err)
		}
		t.Logf("real deadline state=%s, checkpoint bytes=%d sha256=%s", state, len(persisted), object(persisted).SHA256)
		return
	}
	if os.Getenv("RUNISLE_TEST_E2B_POWER") == "1" {
		next := "saved during E2B stop\n"
		requestJSON(t, server, "PUT", box+"/files", token, "power-edit", 0, map[string]any{"path": "src/original.bin",
			"content": next, "encoding": "utf8", "expected_sha256": object(data).SHA256}, 200)
		previous := resumed["incarnation_id"]
		for _, action := range []string{"stop", "start", "reboot"} {
			before := requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
			key := "power-" + action
			args := map[string]any{"sandbox_id": boxID, "expected_version": before["version"], "idempotency_key": key, "save_workspace": action != "start"}
			op := callMCP(t, ctx, client, "sandbox_"+action, args, "accepted", "")
			replay := requestJSON(t, server, "POST", box+"/"+action, token, key, int(before["version"].(float64)), map[string]any{"save_workspace": action != "start"}, 202)
			if replay["operation_id"] != op["operation_id"] {
				t.Fatal("E2B power replay created another operation")
			}
			if action != "stop" {
				creationKey = ownSandbox(op)
			}
			waitE2BWorkspaceOperation(t, ctx, server, token, op)
			view = requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
			control := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
			if view["hard_expires_at"] != before["hard_expires_at"] {
				t.Fatal("a cold start extended the hard deadline")
			}
			if action == "stop" {
				if view["state"] != "STOPPED" || control["provider_termination_accepted_at"] == nil || control["workspace_ready"] != false {
					t.Fatal("stop had no confirmed receipt")
				}
				if _, err := provider.Get(ctx, owned); !runtime.IsMissing(err) {
					t.Fatal("old E2B Guest remained after stop")
				}
				continue
			}
			if view["state"] != "RUNNING" || control["guest_agent_ready"] != true || control["workspace_ready"] != true || control["tools_ready"] != true ||
				control["provider_paused_retention_seconds"] != float64(3600) || control["incarnation_id"] == previous || view["provider_sandbox_id"] == owned.ID || view["plan_id"] == nil ||
				view["vcpu"] != buildShape["vcpu"] || view["memory_mb"] != buildShape["memory_mb"] {
				t.Fatalf("E2B %s did not preserve the fixed plan, resources and retention: %v", action, control)
			}
			if _, err := provider.Get(ctx, owned); !runtime.IsMissing(err) {
				t.Fatal("old Guest was still visible beside a replacement")
			}
			owned = runtime.Ref{ID: view["provider_sandbox_id"].(string), CreationKey: creationKey}
			previous = control["incarnation_id"]
			read := requestJSON(t, server, "GET", box+"/files?path=src%2Foriginal.bin", token, "", 0, nil, 200)
			if read["sha256"] != object([]byte(next)).SHA256 {
				t.Fatalf("E2B %s lost checkpoint bytes", action)
			}
			t.Logf("E2B %s produced one new verified incarnation and workspace sha256=%s", action, read["sha256"])
		}
	}
	waitE2BWorkspaceOperation(t, ctx, server, token, requestJSON(t, server, "POST", box+"/kill", token, "kill", 0, map[string]any{}, 202))
	waitE2BWorkspaceOperation(t, ctx, server, token, requestJSON(t, server, "POST", box+"/reconcile", token, "confirm-kill", 0, map[string]any{}, 202))
	view = requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
	terminal := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	workspace := requestJSON(t, server, "GET", "/api/v1/workspaces/"+workspaceID, token, "", 0, nil, 200)
	if view["state"] != "KILLED" || terminal["workspace_ready"] != false ||
		terminal["provider_termination_accepted_at"] == nil || workspace["writer_lease_owner"] != nil || workspace["last_checkpoint_id"] == nil {
		t.Fatalf("termination did not settle and release the write lease while retaining the Workspace: %v %v %v", view, terminal, workspace)
	}
	if _, err := provider.Get(ctx, owned); !runtime.IsMissing(err) {
		t.Fatal("E2B still reports the owned Guest after accepting deletion", err)
	}
	t.Logf("envd=%s, verified archive bytes=%d sha256=%s, full memory resume and separate retention clock confirmed",
		ready["envd_version"], archive.Size, archive.SHA256)
}

func waitLiveE2BHardExpiry(t *testing.T, server *testServer, token, box string, provider *runtime.E2B, owned runtime.Ref, deadline time.Time) (string, map[string]any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		ready := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
		evidence, _ := ready["hard_expiry"].(map[string]any)
		state, _ := evidence["state"].(string)
		if state == "HIBERNATED" {
			observed, err := provider.Get(ctx, owned)
			operation := requestJSON(t, server, "GET", "/api/v1/operations/"+evidence["operation_id"].(string), token, "", 0, nil, 200)
			if err != nil || observed.State != "paused" || observed.PauseMode != "full" ||
				observed.PausedUntil == nil || !observed.PausedUntil.After(deadline) || ready["guest_agent_ready"] != false || ready["workspace_ready"] != false ||
				ready["provider_end_at"] != nil || operation["state"] != "succeeded" {
				t.Fatalf("the real E2B instance did not preserve an independent pause retention: %+v %v %v", observed, operation, err)
			}
			t.Log("authenticated provider detail confirmed full pause and retention after the platform deadline")
			return state, evidence
		}
		if state == "KILLED" || state == "UNKNOWN" {
			absent, err := provider.ConfirmSandboxAbsent(ctx, owned)
			if err != nil {
				t.Fatal("cannot verify the real E2B inventory", err)
			}
			if absent {
				operation := requestJSON(t, server, "GET", "/api/v1/operations/"+evidence["operation_id"].(string), token, "", 0, nil, 200)
				if ready["guest_agent_ready"] != false || (state == "KILLED" && ready["provider_termination_accepted_at"] == nil) ||
					(state == "UNKNOWN" && ready["provider_termination_accepted_at"] == nil && operation["state"] == "succeeded") {
					t.Fatalf("expiry readiness or receipt was inconsistent: %v %v", ready, operation)
				}
				t.Log("authenticated provider detail and inventory no longer contained the Guest")
				return state, evidence
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("live E2B hard expiry did not settle: %v", ready)
		case <-ticker.C:
		}
	}
}

func waitE2BWorkspaceOperation(t *testing.T, ctx context.Context, server *testServer, token string, operation map[string]any) {
	t.Helper()
	url := "/api/v1/operations/" + operation["operation_id"].(string)
	for {
		result := requestJSON(t, server, "GET", url, token, "", 0, nil, 200)
		switch result["state"] {
		case "succeeded":
			return
		case "failed", "cancelled":
			t.Fatalf("operation %s ended in %v: %v (%v)", result["operation_id"], result["state"], result["error_code"], result["error_message"])
		}
		select {
		case <-ctx.Done():
			t.Fatalf("operation did not settle: %v", ctx.Err())
		case <-time.After(180 * time.Millisecond):
		}
	}
}
