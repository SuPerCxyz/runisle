package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"runisle/internal/platform"
)

func TestConsoleProjection(t *testing.T) {
	for _, action := range []string{"sandbox.exec", "workspace.files", "workspace.diff", "workspace.export", "sandbox.file.read", "execution.get", "test_run_get", "agent.task", "project.revisions", "project.identity.bind"} {
		if consoleAction(action) {
			t.Fatal(action)
		}
	}
	raw := schema{"items": []any{schema{"identities": "private", "git_repositories": "private", "manifest_digest": "private", "result_source_import": "private", "error_message": "private", "result_checkpoint": schema{"notes": "private", "checkpoint_id": "cp", "checkpoint_generation": 2, "durability_scope": "host_local"}, "version": 9007199254740993}}}
	data, err := consoleResult("operation.get", raw)
	if err != nil {
		t.Fatal(err)
	}
	wire, _ := json.Marshal(data)
	if bytes.Contains(wire, []byte("private")) || !bytes.Contains(wire, []byte("9007199254740993")) || !bytes.Contains(wire, []byte("host_local")) {
		t.Fatal("metadata mismatch")
	}
	original, _ := json.Marshal(raw)
	if !bytes.Contains(original, []byte("private")) {
		t.Fatal("mutated REST response")
	}
}

func TestPostgresWebLogin(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	registry := openAPIRegistry(t)
	srv := startTestServer(t, ctx, dsn, registry, false, filepath.Join(t.TempDir(), "objects"))
	a, bearer, err := srv.Bootstrap(ctx, platform.NewID("tenant"), "Web", "Administrator")
	if err != nil {
		t.Fatal(err)
	}
	var initial string
	if err = srv.InitializeWebAdmin(ctx, a.TenantID, a.UserID, func(p string) error { initial = p; return nil }); err != nil {
		t.Fatal(err)
	}
	const origin = "https://studio.test:18899"
	digest := sha256.Sum256([]byte(rand.Text()))
	proxy := hex.EncodeToString(digest[:])
	var logs bytes.Buffer
	h, err := NewWeb(srv.Service, registry, slog.New(slog.NewTextHandler(&logs, nil)), a.TenantID, origin, proxy)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(h)
	defer server.Close()
	type auth struct{ cookie, csrf, bearer string }
	requestFor := func(method, path string, identity auth, input schema) *http.Request {
		var b bytes.Buffer
		if input != nil {
			if err := json.NewEncoder(&b).Encode(input); err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, server.URL+"/api/v1/"+path, &b)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-RunIsle-Console", "1")
		req.Header.Set("X-RunIsle-Proxy-Token", proxy)
		req.Header.Set("X-RunIsle-Proxy-Origin", origin)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if method != "GET" {
			req.Header.Set("Origin", origin)
		}
		if method == "PUT" {
			req.Header.Set("If-Match", `"1"`)
		}
		if identity.cookie != "" {
			req.AddCookie(&http.Cookie{Name: webCookie, Value: identity.cookie})
		}
		if identity.csrf != "" {
			req.Header.Set("X-CSRF-Token", identity.csrf)
		}
		if identity.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+identity.bearer)
		}
		return req
	}
	call := func(method, path string, identity auth, input schema, want int, edit ...func(*http.Request)) (schema, auth) {
		t.Helper()
		req := requestFor(method, path, identity, input)
		for _, fn := range edit {
			fn(req)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var value schema
		if err = json.NewDecoder(resp.Body).Decode(&value); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s wanted %d got %d code %v", method, path, want, resp.StatusCode, value["code"])
		}
		var result auth
		if path == "auth/login" && want == 200 {
			cookies := resp.Cookies()
			if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].Path != "/" || cookies[0].Domain != "" || cookies[0].SameSite != http.SameSiteStrictMode || time.Until(cookies[0].Expires) < 7*time.Hour {
				t.Fatal("cookie policy")
			}
			result = auth{cookies[0].Value, value["csrf_token"].(string), ""}
		}
		return value, result
	}
	login := func(name, pw string, status int) (schema, auth) {
		t.Helper()
		return call("POST", "auth/login", auth{}, schema{"username": name, "password": pw}, status)
	}
	change := func(actor auth, old, next string, status int) {
		t.Helper()
		call("POST", "auth/password", actor, schema{"current_password": old, "new_password": next}, status)
	}
	for _, header := range []string{"Origin", "X-RunIsle-Proxy-Origin", "X-RunIsle-Proxy-Token", "Sec-Fetch-Site", "X-RunIsle-Console"} {
		call("POST", "auth/login", auth{}, nil, 403, func(r *http.Request) { r.Header.Set(header, "invalid") })
	}
	invalid, _ := login("admin", rand.Text(), 401)
	if invalid["code"] != "UNAUTHORIZED" {
		t.Fatal("inconsistent failure")
	}
	session, first := login("admin", initial, 200)
	if session["must_change_password"] != true || session["user_id"] != a.UserID {
		t.Fatal("missing initial restriction")
	}
	call("GET", "auth/session", auth{cookie: first.cookie}, nil, 200)
	call("GET", "auth/session", auth{cookie: first.cookie, csrf: "invalid"}, nil, 403)
	call("GET", "me", first, nil, 403)
	call("GET", "me", auth{cookie: first.cookie, bearer: bearer}, nil, 403)
	pw := rand.Text()
	change(first, rand.Text(), pw, 403)
	change(first, initial, initial, 400)
	change(first, initial, pw, 200)
	call("GET", "auth/session", first, nil, 401)
	login("admin", initial, 401)
	_, admin := login("admin", pw, 200)
	call("GET", "me", auth{cookie: admin.cookie}, nil, 403)
	call("GET", "me", admin, nil, 200)
	call("GET", "me", auth{bearer: admin.cookie}, nil, 401)
	call("GET", "workspaces/test/files", admin, nil, 403)
	call("POST", "sandboxes/test/exec", admin, nil, 403)
	for _, cred := range []auth{admin, {bearer: bearer}} {
		for _, endpoint := range []string{"image-builds", "vm-images/builds"} {
			call("POST", endpoint, cred, schema{}, 403, func(r *http.Request) { r.Header.Set("Idempotency-Key", "no-console-build") })
		}
	}
	// The Agent creates a workspace and saves the baseline via REST. The
	// management session can restore a separate copy but cannot access files.
	project := requestJSON(t, srv, "POST", "/api/v1/projects", bearer, "create-source", 0, schema{"name": "Web recovery"}, 201)
	pid := project["project_id"].(string)
	ws := requestJSON(t, srv, "POST", "/api/v1/workspaces", bearer, "create-copy", 0, schema{"name": "Source", "project_id": pid, "base_revision": project["project_revision_manifest_id"]}, 201)
	path := "workspaces/" + ws["workspace_id"].(string)
	saved := requestJSON(t, srv, "POST", "/api/v1/"+path+"/checkpoints", bearer, "initial-save", 1, schema{"target_durability": "host_local"}, 201)
	cpID := saved["checkpoint_id"].(string)
	info, _ := call("GET", "projects/"+pid, admin, nil, 200)
	if _, found := info["identities"]; found {
		t.Fatal("console received project identities")
	}
	current, _ := call("GET", path, admin, nil, 200)
	history, _ := call("GET", path+"/checkpoints", admin, nil, 200)
	record := history["items"].([]any)[0].(schema)
	if record["checkpoint_id"] != cpID || record["manifest_digest"] != nil || record["git_repositories"] != nil {
		t.Fatal("checkpoint metadata projection")
	}
	status, _ := call("GET", path+"/storage?checkpoint_id="+cpID, admin, nil, 200)
	if status["recovery_state"] != "verified" {
		t.Fatal("unverified checkpoint")
	}
	call("GET", path+"/files", admin, nil, 403)
	restored, _ := call("POST", path+"/restore", admin, schema{"checkpoint_id": cpID, "name": "Recovered"}, 201, func(r *http.Request) {
		r.Header.Set("If-Match", strconv.Quote(strconv.Itoa(int(current["version"].(float64)))))
		r.Header.Set("Idempotency-Key", "recover-copy")
	})
	if restored["workspace_id"] == ws["workspace_id"] || restored["durability"] != "saved_local" {
		t.Fatal("restore did not create a durable copy")
	}
	copies, _ := call("GET", "workspaces?project_id="+pid, admin, nil, 200)
	if len(copies["items"].([]any)) != 2 {
		t.Fatal("source and restored copy must coexist")
	}
	keys, _ := call("GET", "api-keys", admin, nil, 200)
	if len(keys["items"].([]any)) != 1 {
		t.Fatal("web sessions in API key directory")
	}
	member := requestJSON(t, srv, "POST", "/api/v1/users", bearer, "make-user", 0, schema{"name": "Reader", "role": "viewer"}, 201)
	id := member["user_id"].(string)
	reset := "users/" + id + "/password"
	temp := rand.Text()
	input := schema{"username": "reader", "temporary_password": temp, "expected_password_version": 0}
	call("PUT", "users/"+a.UserID+"/password", admin, input, 403)
	for _, header := range []string{"Origin", "X-RunIsle-Proxy-Token", "X-RunIsle-Proxy-Origin", "X-RunIsle-Console"} {
		call("PUT", reset, auth{bearer: bearer}, input, 403, func(r *http.Request) { r.Header.Del(header) })
	}
	call("PUT", reset, auth{bearer: bearer}, input, 200)
	call("PUT", reset, admin, input, 409)
	_, viewer := login("reader", temp, 200)
	next := rand.Text()
	change(viewer, temp, next, 200)
	_, viewer = login("reader", next, 200)
	call("GET", "me", viewer, nil, 200)
	call("GET", "users", viewer, nil, 403)
	call("PUT", "users/"+a.UserID+"/password", viewer, input, 403)
	input["expected_password_version"] = 2
	input["temporary_password"] = rand.Text()
	call("PUT", reset, admin, input, 200)
	call("GET", "auth/session", viewer, nil, 401)
	_, viewer = login("reader", input["temporary_password"].(string), 200)
	for i, state := range []bool{true, false} {
		requestJSON(t, srv, "PATCH", "/api/v1/users/"+id+"/membership", bearer, platform.NewID("idem"), i+1, schema{"role": "viewer", "revoked": state}, 200)
		call("GET", "auth/session", viewer, nil, 401)
	}
	login("reader", input["temporary_password"].(string), 401)
	stream := requestFor("GET", "events", admin, nil)
	stream.Header.Set("Accept", "text/event-stream")
	streamCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	res, err := server.Client().Do(stream.WithContext(streamCtx))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal("missing event stream")
	}
	call("POST", "auth/logout", admin, nil, 200)
	if _, err = io.Copy(io.Discard, res.Body); err != nil {
		t.Fatal("stream did not close after logout")
	}
	call("GET", "auth/session", admin, nil, 401)
	call("GET", "me", auth{bearer: bearer}, nil, 200)
	for i := 0; i < 10; i++ {
		login("unknown", rand.Text(), 401)
	}
	login("unknown", rand.Text(), 429)
	audit := requestJSON(t, srv, "GET", "/api/v1/audit-logs", bearer, "", 0, nil, 200)
	wire, _ := json.Marshal(audit)
	combined := string(wire) + logs.String()
	for _, secret := range []string{proxy, bearer, initial, pw, temp, next, first.cookie, admin.csrf} {
		if strings.Contains(combined, secret) {
			t.Fatal("sensitive value in audit or logs")
		}
	}
	for _, action := range []string{"web.bootstrap", "web.login", "web.admin.reset", "web.password", "web.logout"} {
		if !strings.Contains(combined, action) {
			t.Fatal(action)
		}
	}
}
