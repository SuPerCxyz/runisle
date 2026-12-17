package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func verifyEnvdTerminal(t *testing.T, ctx context.Context, s *testServer, binding platform.RuntimeBinding, config runtime.E2BConfig, token, outsider, id, key string, ready schema, legacy bool) {
	t.Helper()
	box := "/api/v1/sandboxes/" + id
	app := connectMCP(t, ctx, mcpHTTP(s, token), mcpapi.ModernProtocol)
	script := `test -t 0 && test "$(id -u)" != 0 || exit 41; stty -echo; stty size; (setsid /bin/sh -c 'echo $$ > /workspace/terminal-child; exec sleep 50' </dev/null >/dev/null 2>&1 &) ; while [ ! -s /workspace/terminal-child ]; do sleep 0.05; done; printf 'ready\n'; while IFS= read -r line; do printf '[input:%s]\n' "$line"; stty size; printf '\377'; done`
	args := schema{"sandbox_id": id, "executable": "/bin/sh", "working_dir": ".", "args": []string{"-c", script}, "rows": 26, "cols": 90, "idempotency_key": "envd-open"}
	if legacy {
		if ready["pty_supported"] != false {
			t.Fatal("legacy helper incorrectly advertised terminal support")
		}
		callMCP(t, ctx, app, "sandbox_pty_open", args, "error", "UNSUPPORTED_CAPABILITY")
		t.Log("legacy helper preserved exec and rejected unverified PTY")
		return
	}
	if ready["pty_supported"] != true {
		t.Fatal("supervisor and envd PTY probe was not confirmed")
	}
	terminal := callMCP(t, ctx, app, "sandbox_pty_open", args, "ok", "")["pty_id"].(string)
	if callMCP(t, ctx, app, "sandbox_pty_open", args, "ok", "")["pty_id"] != terminal {
		t.Fatal("terminal open was replayed as a new process")
	}
	uri := box + "/ptys/" + terminal
	requestJSON(t, s, "GET", uri, outsider, "", 0, nil, 404)
	other := requestJSON(t, s, "POST", "/api/v1/users", token, "second-pty-user", 0, schema{"name": "Other", "role": "admin"}, 201)
	otherKey := requestJSON(t, s, "POST", "/api/v1/api-keys", token, "second-pty-key", 0, schema{"user_id": other["user_id"], "name": "Second", "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}, 201)["token"].(string)
	requestJSON(t, s, "GET", box, otherKey, "", 0, nil, 200)
	requestJSON(t, s, "GET", uri, otherKey, "", 0, nil, 404)
	cursor, out := pollEnvdTerminal(t, ctx, s, token, uri, "0", []byte("ready\r\n"))
	if !bytes.Contains(out, []byte("26 90\r\n")) {
		t.Fatal("envd PTY lost dimensions")
	}
	callMCP(t, ctx, app, "sandbox_pty_resize", schema{"sandbox_id": id, "pty_id": terminal, "rows": 33, "cols": 112, "idempotency_key": "size"}, "ok", "")
	input := schema{"sandbox_id": id, "pty_id": terminal, "input": "héllo\n", "sequence": 0, "idempotency_key": "input-0"}
	callMCP(t, ctx, app, "sandbox_pty_write", input, "ok", "")
	callMCP(t, ctx, app, "sandbox_pty_write", input, "ok", "")
	cursor, out = pollEnvdTerminal(t, ctx, s, token, uri, cursor, []byte{0xff})
	if bytes.Count(out, []byte("[input:héllo]")) != 1 || !bytes.Contains(out, []byte("33 112\r\n")) {
		t.Fatal("terminal sequence or resize was not confirmed")
	}
	t.Log("E2B PTY non-root, raw bytes, resize, cursor, replay and cross-tenant isolation verified")
	next, err := runtime.NewE2B(config)
	if err != nil {
		t.Fatal(err)
	}
	resumed, _ := startMCPTest(t, ctx, os.Getenv("RUNISLE_TEST_DATABASE_URL"))
	binding.Provider = next
	if err := resumed.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	restored := requestJSON(t, resumed, "GET", uri+"?cursor="+cursor, token, "", 0, nil, 200)
	if restored["truncated"] != true || restored["next_input_sequence"] != float64(1) || restored["state"] != "running" {
		t.Fatal("fresh API did not expose the stream gap")
	}
	cursor = restored["output_cursor"].(string)
	second := connectMCP(t, ctx, mcpHTTP(resumed, token), mcpapi.LegacyProtocol)
	callMCP(t, ctx, second, "sandbox_pty_write", input, "ok", "")
	input["idempotency_key"] = "wrong-sequence"
	callMCP(t, ctx, second, "sandbox_pty_write", input, "error", "PTY_INPUT_SEQUENCE")
	input["idempotency_key"], input["sequence"], input["input"] = "input-1", 1, "reconnected\n"
	callMCP(t, ctx, second, "sandbox_pty_write", input, "ok", "")
	_, out = pollEnvdTerminal(t, ctx, resumed, token, uri, cursor, []byte{0xff})
	if !bytes.Contains(out, []byte("[input:reconnected]")) || bytes.Contains(out, []byte("[input:héllo]")) {
		t.Fatal("fresh API duplicated input or lost resumed output")
	}
	stop := callMCP(t, ctx, second, "sandbox_pty_close", schema{"sandbox_id": id, "pty_id": terminal, "idempotency_key": "close"}, "accepted", "")
	requireRuntimeOperation(t, s, token, stop)
	closed := requestJSON(t, resumed, "GET", uri, token, "", 0, nil, 200)
	if closed["state"] != "closed" || closed["eof"] != true || closed["next_input_sequence"] != float64(2) {
		t.Fatal("close did not fence the terminal")
	}
	t.Log("E2B PTY fresh API reconnect, restart gap, input deduplication, close and EOF verified")
	run := func(name, code string, timeout int) schema {
		return callMCP(t, ctx, app, "sandbox_exec_start", schema{"sandbox_id": id, "executable": "/bin/sh", "args": []string{"-c", code}, "working_dir": ".", "timeout_seconds": timeout, "idempotency_key": name}, "accepted", "")
	}
	read := func(op schema) schema {
		return callMCP(t, ctx, app, "sandbox_exec_get", schema{"sandbox_id": id, "execution_id": op["execution_id"]}, "ok", "")
	}
	check := run("check-terminal", `test ! -e "/proc/$(cat /workspace/terminal-child)" || exit 2; exit 221`, 5)
	requireRuntimeOperation(t, s, token, check)
	if read(check)["exit_code"] != float64(221) {
		t.Fatal("detached terminal child survived or user exit code collided with supervisor status")
	}
	for _, sig := range []string{"HUP", "TERM"} {
		signal := run("self-"+sig, "kill -"+sig+" \"$PPID\"; sleep 2", 5)
		waitRuntimeOperation(t, s, token, signal, "failed")
		if got := read(signal); got["state"] != "failed" || got["exit_code"] != nil {
			t.Fatal("process signal incorrectly became a cancellation")
		}
	}
	t.Log("E2B Guest self signals HUP and TERM refused as cancellation receipts")
	long := run("long", `(setsid /bin/sh -c 'echo $$ > /workspace/exec-child; exec sleep 50' </dev/null >/dev/null 2>&1 &) ; sleep 45`, 55)
	guest, err := next.FindCreation(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	ref := runtime.Ref{ID: guest.ID, CreationKey: key}
	deadline := time.Now().Add(7 * time.Second)
	for {
		result, err := next.Exec(ctx, ref, runtime.Command{Executable: "/usr/bin/test", Args: []string{"-s", "/workspace/exec-child"}, Directory: "/workspace", Timeout: time.Second})
		if err == nil && result.Code == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no live supervised process to cancel")
		}
		time.Sleep(75 * time.Millisecond)
	}
	cancel := schema{"sandbox_id": id, "execution_id": long["execution_id"], "idempotency_key": "cancel"}
	callMCP(t, ctx, second, "sandbox_exec_cancel", cancel, "accepted", "")
	waitRuntimeOperation(t, s, token, long, "cancelled")
	if got := read(long); got["state"] != "cancelled" || got["exit_code"] != nil {
		t.Fatal("unconfirmed cancellation status")
	}
	check = run("check-cancel", `test ! -e "/proc/$(cat /workspace/exec-child)"`, 5)
	requireRuntimeOperation(t, s, token, check)
	if read(check)["exit_code"] != float64(0) {
		t.Fatal("detached execution child survived")
	}
	timeout := run("timeout", "sleep 20", 2)
	waitRuntimeOperation(t, s, token, timeout, "failed")
	if read(timeout)["state"] != "timed_out" {
		t.Fatal("unconfirmed execution timeout")
	}
	t.Log("E2B execution pending cancel, process-tree cleanup, user exit-code preservation and timeout verified")
	me := requestJSON(t, s, "GET", "/api/v1/me", token, "", 0, nil, 200)
	spare := requestJSON(t, s, "POST", "/api/v1/api-keys", token, "temporary-pty-key", 0, schema{"user_id": me["user_id"], "name": "Temporary terminal", "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}, 201)
	temporary := spare["token"].(string)
	spareClient := connectMCP(t, ctx, mcpHTTP(s, temporary), mcpapi.ModernProtocol)
	args["idempotency_key"], args["args"] = "temporary-terminal", []string{"-i"}
	temporaryID := callMCP(t, ctx, spareClient, "sandbox_pty_open", args, "ok", "")["pty_id"].(string)
	temporaryPath := box + "/ptys/" + temporaryID
	requestJSON(t, s, "GET", temporaryPath, temporary, "", 0, nil, 200)
	requestJSON(t, s, "GET", temporaryPath, token, "", 0, nil, 404)
	requestJSON(t, s, "DELETE", "/api/v1/api-keys/"+spare["api_key_id"].(string), token, "revoke-pty", 0, nil, 200)
	requestJSON(t, resumed, "GET", temporaryPath, temporary, "", 0, nil, 401)
	requestJSON(t, resumed, "GET", temporaryPath, token, "", 0, nil, 404)
	stop = callMCP(t, ctx, second, "sandbox_pty_close", schema{"sandbox_id": id, "pty_id": temporaryID, "idempotency_key": "close-revoked"}, "accepted", "")
	requireRuntimeOperation(t, s, token, stop)
	t.Log("E2B PTY temporary key revocation fenced another API and permitted owner cleanup")
	if os.Getenv("RUNISLE_TEST_E2B_PTY_UI") == "1" {
		verifyEnvdConsole(t, ctx, s, id, token, outsider)
	}
}
func pollEnvdTerminal(t *testing.T, ctx context.Context, server *testServer, token, uri, cursor string, marker []byte) (string, []byte) {
	t.Helper()
	wait, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var output []byte
	waitMatrixCondition(t, wait, func() bool {
		result := requestJSON(t, server, "GET", uri+"?cursor="+cursor, token, "", 0, nil, 200)
		if result["truncated"] != false {
			t.Fatal("short output unexpectedly truncated")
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

func verifyEnvdConsole(t *testing.T, ctx context.Context, s *testServer, id, token, outsider string) {
	t.Helper()
	const frontend = "../../frontend"
	root, err := filepath.Abs(frontend + "/dist")
	if err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(root, "index.html")
	if _, err := os.Stat(index); err != nil {
		t.Fatal("build the frontend before enabling the E2B PTY UI test")
	}
	mux := http.NewServeMux()
	mux.Handle("/api/v1/", s.Config.Handler)
	mux.Handle("/assets/", http.FileServer(http.Dir(root)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, index) })
	console := httptest.NewServer(mux)
	defer console.Close()
	dir := t.TempDir()
	writeToken := func(name, value string) string {
		encoded, err := json.Marshal(map[string]string{"token": value})
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, encoded, 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	cmd := exec.CommandContext(ctx, "node", "node_modules/@playwright/test/cli.js", "test", "tests/management-console.spec.ts", "--grep", "^.*use and reconnect an E2B Guest terminal", "--reporter", "line", "--output", filepath.Join(dir, "artifacts"))
	cmd.Dir = frontend
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "RUNISLE_UI_TEST_URL=" + console.URL,
		"RUNISLE_UI_TEST_E2B_SANDBOX=" + id, "RUNISLE_UI_TEST_ADMIN_FILE=" + writeToken("admin", token),
		"RUNISLE_UI_TEST_OUTSIDER_FILE=" + writeToken("outside", outsider)}
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("1 passed")) {
		// Never emit browser traces or the authenticated transcript.
		loc := regexp.MustCompile(`management-console\.spec\.ts:[0-9]+:[0-9]+`).FindAll(out, 5)
		t.Fatalf("E2B PTY console did not pass, locations %s", loc)
	}
	t.Log("E2B PTY Chromium real input receipt retry, reconnect, mobile resize, explicit pending UI and Guest file verified")
}
