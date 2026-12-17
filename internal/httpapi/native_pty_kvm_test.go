//go:build linux && amd64 && runisle_browser_fixture

package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func TestNativePTYKVM(t *testing.T) {
	dsn, assets := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_NATIVE_SMOKE_ASSETS")
	if dsn == "" || assets == "" {
		t.Skip("use scripts/test-native-kvm.sh with RUNISLE_NATIVE_SMOKE_PTY=1")
	}
	matrix := os.Getenv("RUNISLE_TEST_MCP_MATRIX") == "1"
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	asset := func(name string) runtime.NativeAsset {
		t.Helper()
		path := filepath.Join(assets, name)
		opened, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer opened.Close()
		sum := sha256.New()
		if _, err := io.Copy(sum, opened); err != nil {
			t.Fatal(err)
		}
		return runtime.NativeAsset{Path: path, SHA256: fmt.Sprintf("%x", sum.Sum(nil))}
	}
	state, err := os.MkdirTemp("/tmp", "rpt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(state) })
	marker, kernel, root := asset("marker-b"), asset("vmlinux"), asset("root-b.ext4")
	native, err := runtime.NewNativeBrowserFixture(ctx, runtime.NativeConfig{Root: state, Firecracker: asset("firecracker"),
		Kernel: kernel, RootFS: root, Scratch: asset("work.ext4"), MarkerSHA256: marker.SHA256,
		MaxVMs: 1, MaxCPUCount: 1, MaxMemoryMB: 256, ResidentPause: matrix, FullSnapshot: matrix})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		if err := native.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})
	hostCtx, stopHost := context.WithCancel(ctx)
	hostDone := make(chan error, 1)
	socket := filepath.Join(state, "host.sock")
	go func() { hostDone <- native.ServeHost(hostCtx, socket, os.Getuid(), os.Getgid()) }()
	t.Cleanup(func() {
		stopHost()
		if err := <-hostDone; err != nil {
			t.Error(err)
		}
	})
	var client *runtime.NativeClient
	var info runtime.NativeDescription
	socketCtx, stopSocket := context.WithTimeout(ctx, 3*time.Second)
	waitMatrixCondition(t, socketCtx, func() bool {
		client, info, err = runtime.ConnectNativeBrowserFixture(socketCtx, socket)
		return err == nil
	})
	stopSocket()
	t.Logf("Native Host socket=%s Firecracker=%s kernel_sha256=%s rootfs_sha256=%s build_ref=%s",
		socket, runtime.NativeFirecrackerVersion, kernel.SHA256, root.SHA256, info.BuildRef)
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Service.Bootstrap(ctx, platform.NewID("pty"), "Native terminal", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Service.Bootstrap(ctx, platform.NewID("pty"), "Foreign tenant", "Outsider")
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Service.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "pty-native",
		TemplateRevisionID: "pty-image", Provider: client, BuildRef: info.BuildRef, BuildMarkerSHA256: info.MarkerSHA256,
		CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: "sha256:" + info.KernelSHA256,
			RootFSDigest: "sha256:" + info.RootFSSHA256, GuestAgentDigest: "sha256:" + asset("guest-agent").SHA256,
			FirecrackerVersion: runtime.NativeFirecrackerVersion}}); err != nil {
		t.Fatal(err)
	}
	stopWorker := runFixtureWorker(ctx, server.Service)
	defer func() { stopWorker() }()
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "PTY"}, 201)
	create := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "sandbox", 0, map[string]any{
		"name": "PTY", "project_id": project["project_id"], "template_id": "pty-image", "vcpu": 1, "memory_mb": 192,
	}, 202)
	requireRuntimeOperation(t, server, token, create)
	id := create["resource_id"].(string)
	sandbox := "/api/v1/sandboxes/" + id
	ready := requestJSON(t, server, "GET", sandbox+"/readiness", token, "", 0, nil, 200)
	if ready["pty_supported"] != true {
		t.Fatalf("real Guest PTY was not probed: %v", ready)
	}
	second := requestJSON(t, server, "POST", "/api/v1/users", token, "second", 0, map[string]any{
		"name": "Same-tenant admin", "role": "admin",
	}, 201)
	secondKey := requestJSON(t, server, "POST", "/api/v1/api-keys", token, "second-key", 0, map[string]any{
		"user_id": second["user_id"], "name": "PTY ownership check",
		"expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
	}, 201)["token"].(string)
	requestJSON(t, server, "GET", sandbox, secondKey, "", 0, nil, 200)
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.LegacyProtocol)
	script := `b=/bin/busybox; test -t 0 && "$b" id -u && "$b" stty size; "$b" stty -echo; ( "$b" setsid "$b" sh -c 'echo "$$" > /workspace/pty-child; exec /bin/busybox sleep 40' </dev/null >/dev/null 2>&1 &) ; while [ ! -s /workspace/pty-child ]; do "$b" sleep 0.05; done; printf 'ready\n'; while IFS= read -r line; do printf '[input:%s]\n' "$line"; "$b" stty size; "$b" printf '\377'; done`
	params := map[string]any{"sandbox_id": id, "executable": "/bin/busybox", "working_dir": ".", "args": []string{"sh", "-c", script},
		"rows": 26, "cols": 90, "idempotency_key": "pty-open"}
	open := callMCP(t, ctx, mcp, "sandbox_pty_open", params, "ok", "")
	terminal := open["pty_id"].(string)
	replayed := callMCP(t, ctx, mcp, "sandbox_pty_open", params, "ok", "")
	if replayed["pty_id"] != terminal {
		t.Fatal("PTY replay issued a new terminal")
	}
	uri := sandbox + "/ptys/" + terminal
	requestJSON(t, server, "GET", uri, outsider, "", 0, nil, 404)
	requestJSON(t, server, "GET", uri, secondKey, "", 0, nil, 404)
	requestJSON(t, server, "DELETE", uri, secondKey, "wrong-owner", 0, nil, 404)
	cursor, output := pollPTY(t, ctx, server, token, uri, "0", []byte("ready\r\n"))
	if !bytes.Contains(output, []byte("1000\r\n26 90\r\n")) {
		t.Fatalf("Guest did not receive controlling TTY with the requested dimensions: %q", output)
	}
	callMCP(t, ctx, mcp, "sandbox_pty_resize", map[string]any{"sandbox_id": id, "pty_id": terminal, "rows": 33, "cols": 112, "idempotency_key": "resize"}, "ok", "")
	resize := map[string]any{"rows": 33, "cols": 112}
	if got := requestJSON(t, server, "POST", uri+"/size", token, "resize", 0, resize, 200); got["rows"] != float64(33) || got["cols"] != float64(112) {
		t.Fatalf("resize receipt differs: %v", got)
	}
	input := map[string]any{"sandbox_id": id, "pty_id": terminal, "input": "héllo\n", "sequence": 0, "idempotency_key": "input-0"}
	callMCP(t, ctx, mcp, "sandbox_pty_write", input, "ok", "")
	callMCP(t, ctx, mcp, "sandbox_pty_write", input, "ok", "")
	_, output = pollPTY(t, ctx, server, token, uri, cursor, []byte{0xff})
	if bytes.Count(output, []byte("[input:héllo]")) != 1 || !bytes.Contains(output, []byte("33 112\r\n")) {
		t.Fatalf("terminal input, replays or dimensions differ: %q", output)
	}
	conflict := requestJSON(t, server, "POST", uri+"/input", token, "input-other", 0, map[string]any{
		"input": base64.StdEncoding.EncodeToString([]byte("other\n")), "sequence": 0,
	}, 409)
	if conflict["code"] != "PTY_INPUT_SEQUENCE" {
		t.Fatalf("out-of-sequence data was not rejected: %v", conflict)
	}
	stopWorker()
	close := callMCP(t, ctx, mcp, "sandbox_pty_close", map[string]any{
		"sandbox_id": id, "pty_id": terminal, "idempotency_key": "close",
	}, "accepted", "")
	stopWorker = runFixtureWorker(ctx, server.Service)
	requireRuntimeOperation(t, server, token, close)
	closed := requestJSON(t, server, "GET", uri, token, "", 0, nil, 200)
	if closed["state"] != "closed" || closed["eof"] != true || closed["next_input_sequence"] != float64(1) {
		t.Fatalf("final terminal state differs: %v", closed)
	}
	// A fresh job must be admitted after terminal process-tree cleanup.
	execute := requestJSON(t, server, "POST", sandbox+"/exec", token, "after-close", 0,
		map[string]any{"executable": "/bin/busybox", "args": []string{"sh", "-c", `p=$(/bin/busybox cat /workspace/pty-child); test -n "$p" && test ! -e "/proc/$p"`}, "working_dir": "/workspace", "timeout_seconds": 3}, 202)
	requireRuntimeOperation(t, server, token, execute)
	execution := requestJSON(t, server, "GET", "/api/v1/executions/"+execute["resource_id"].(string), token, "", 0, nil, 200)
	if execution["exit_code"] != float64(0) {
		t.Fatalf("a detached Guest child survived terminal close: %v", execution)
	}
	if matrix {
		verifyNativeMCP(t, ctx, server, token, id)
	}
	box := requestJSON(t, server, "GET", sandbox, token, "", 0, nil, 200)
	deleteAt := time.Now().Add(3 * time.Second).UTC().Truncate(time.Microsecond)
	requestJSON(t, server, "PATCH", sandbox+"/lifecycle-policy", token, "delete-on-schedule", int(box["version"].(float64)),
		map[string]any{"policy": map[string]any{"delete_at": deleteAt, "warning_before_seconds": 5}}, 200)
	waitMatrixCondition(t, ctx, func() bool {
		return requestJSON(t, server, "GET", sandbox, token, "", 0, nil, 200)["state"] == "DELETED"
	})
	deleted := requestJSON(t, server, "GET", sandbox+"/readiness", token, "", 0, nil, 200)
	evidence, ok := deleted["hard_expiry"].(map[string]any)
	if !ok || evidence["reason"] != "delete_at" || evidence["state"] != "DELETED" || deleted["warned_at"] == nil {
		t.Fatalf("Native scheduled deletion evidence is incomplete: %v", deleted)
	}
	t.Log("verified PostgreSQL scheduled deletion and expiry warning stopped the actual Native VMM")
	if _, err := os.Stat(filepath.Join(state, "vms", strings.ReplaceAll(create["operation_id"].(string), "_", "-"))); !os.IsNotExist(err) {
		t.Fatalf("VMM runtime directory remained: %v", err)
	}
	t.Log("verified REST and MCP terminal identity, non-root controlling tty, resize, byte cursor, replay, ACL, EOF and Guest cgroup cleanup")
}

func pollPTY(t *testing.T, ctx context.Context, server *testServer, token, uri, cursor string, marker []byte) (string, []byte) {
	t.Helper()
	wait, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var output []byte
	waitMatrixCondition(t, wait, func() bool {
		result := requestJSON(t, server, "GET", uri+"?cursor="+cursor, token, "", 0, nil, 200)
		if result["truncated"] != false {
			t.Fatalf("short output unexpectedly truncated: %v", result)
		}
		next := result["output_cursor"].(string)
		data, err := base64.StdEncoding.DecodeString(result["output"].(string))
		if err != nil {
			t.Fatal(err)
		}
		startN, _ := strconv.ParseInt(cursor, 10, 64)
		nextN, err := strconv.ParseInt(next, 10, 64)
		if err != nil || nextN-startN != int64(len(data)) {
			t.Fatal("output cursor did not advance in bytes")
		}
		cursor = next
		output = append(output, data...)
		return bytes.Contains(output, marker)
	})
	return cursor, output
}

func verifyNativeMCP(t *testing.T, ctx context.Context, server *testServer, token, id string) {
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	call := func(name string, fields map[string]any, state string) map[string]any {
		t.Helper()
		fields["sandbox_id"] = id
		return callMCP(t, ctx, client, name, fields, state, "")
	}
	file := "mcp/receipt.txt"
	const message = "tracked in Guest"
	directory := map[string]any{"path": "mcp"}
	call("sandbox_mkdir", map[string]any{"path": "mcp", "idempotency_key": "mkdir"}, "ok")
	watch := call("sandbox_watch_directory", directory, "ok")
	written := call("sandbox_write_file", map[string]any{"path": file, "content": message, "encoding": "utf8", "expected_sha256": nil, "idempotency_key": "create-file"}, "ok")
	changed := call("sandbox_watch_directory", map[string]any{"path": "mcp", "cursor": watch["next_cursor"]}, "ok")
	list := call("sandbox_list_files", directory, "ok")
	checkContent := func() {
		t.Helper()
		read := call("sandbox_read_file", map[string]any{"path": file}, "ok")
		if read["sha256"] != written["content_sha256"] || read["content"] != base64.StdEncoding.EncodeToString([]byte(message)) {
			t.Fatal("Guest content and digest do not match the write")
		}
	}
	checkContent()
	if len(changed["items"].([]any)) != 1 || len(list["items"].([]any)) != 1 || list["items"].([]any)[0].(map[string]any)["path"] != file {
		t.Fatal("rooted MCP directory and change cursor disagree")
	}
	sample := call("sandbox_metrics_get", map[string]any{}, "ok")["items"].([]any)[0].(map[string]any)
	if sample["source"] != "guest" || sample["memory_bytes"].(float64) <= 0 {
		t.Fatal("invalid live Guest metric")
	}
	job := call("sandbox_exec_start", map[string]any{"executable": "/bin/busybox", "args": []string{"sleep", "24"}, "working_dir": ".", "timeout_seconds": 30, "idempotency_key": "sleep"}, "accepted")
	var pid any
	processes := func() []any {
		t.Helper()
		return call("sandbox_process_list", map[string]any{}, "ok")["items"].([]any)
	}
	wait, stop := context.WithTimeout(ctx, 6*time.Second)
	defer stop()
	waitMatrixCondition(t, wait, func() bool {
		for _, item := range processes() {
			p := item.(map[string]any)
			if p["execution_id"] == job["execution_id"] {
				pid = p["pid"]
				return true
			}
		}
		return false
	})
	killed := call("sandbox_process_kill", map[string]any{"execution_id": job["execution_id"], "pid": pid, "signal": "KILL", "idempotency_key": "stop-sleep"}, "accepted")
	if killed["operation_id"] != job["operation_id"] {
		t.Fatal("process signal did not target the original execution")
	}
	waitRuntimeOperation(t, server, token, killed, "cancelled")
	for _, item := range processes() {
		if item.(map[string]any)["pid"] == pid {
			t.Fatal("Guest process survived cancellation")
		}
	}
	base := "/api/v1/sandboxes/" + id
	action := func(name, key, target string, args map[string]any) {
		t.Helper()
		args["idempotency_key"] = key
		op := call(name, args, "accepted")
		waitMatrixOperation(t, ctx, server, token, op)
		if box := requestJSON(t, server, "GET", base, token, "", 0, nil, 200); box["state"] != target {
			t.Fatalf("%s ended in %s", name, box["state"])
		}
	}
	action("sandbox_pause", "pause", "PAUSED", map[string]any{})
	action("sandbox_resume", "resume", "RUNNING", map[string]any{"mode": "resident"})
	action("sandbox_snapshot_create", "capture", "PAUSED", map[string]any{"kind": "vm_full"})
	snapshots := call("sandbox_snapshot_list", map[string]any{}, "ok")["items"].([]any)
	if len(snapshots) != 1 || snapshots[0].(map[string]any)["size_bytes"].(float64) < 192<<20 {
		t.Fatal("full snapshot missing")
	}
	action("sandbox_resume", "resume-after-capture", "RUNNING", map[string]any{"mode": "resident"})
	checkContent()
	removed := call("sandbox_delete_file", map[string]any{"path": file, "expected_sha256": written["content_sha256"], "idempotency_key": "delete-file"}, "accepted")
	requireRuntimeOperation(t, server, token, removed)
	if len(call("sandbox_list_files", directory, "ok")["items"].([]any)) != 0 {
		t.Fatal("deleted file remained in Guest")
	}
	t.Log("verified MCP file digest, directory changes, metric, process cancellation, full snapshot and resident resume")
}
