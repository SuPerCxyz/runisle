package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type gitFixture struct{ *settingsFixture }

func (g *gitFixture) Exec(ctx context.Context, r runtime.Ref, c runtime.Command) (runtime.Exit, error) {
	if len(c.Args) == 4 && c.Args[2] == "check" {
		return runtime.Exit{Stdout: "git version 2.43.0"}, nil
	}
	return g.settingsFixture.Exec(ctx, r, c)
}

// This double never contacts a repository. The PG test ends at a simulated host mismatch.
func mockBroker(t *testing.T) <-chan struct{} {
	waiting := make(chan struct{})
	calls := 0
	dir := t.TempDir()
	if err := os.Chmod(dir, 0750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "b")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	if err = os.Chmod(path, 0660); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUNISLE_REPOSITORY_BROKER_SOCKET", path)
	go func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			var q struct {
				Method string
				Input  []byte
			}
			if json.NewDecoder(c).Decode(&q) == nil {
				code := "ok"
				if q.Method == "fetch" {
					calls++
					if calls == 2 {
						close(waiting)
						go func(conn net.Conn) {
							defer conn.Close()
							_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
							var one [1]byte
							_, _ = conn.Read(one[:])
						}(c)
						continue
					}
					code = "host"
				}
				hash := sha256.Sum256(q.Input)
				_ = json.NewEncoder(c).Encode(map[string]any{"Code": code, "Result": hash[:]})
			}
			c.Close()
		}
	}()
	return waiting
}
func TestPostgresRepositoryAccess(t *testing.T) {
	waiting := mockBroker(t)
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	server, registry := startMCPTest(t, ctx, dsn)
	owner, admin, err := server.Bootstrap(ctx, platform.NewID("dual"), "Timers", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	fixture := &settingsFixture{inactivityFixture: &inactivityFixture{&savedFileFixture{&protectedFileGuest{taskGuestFixture: &taskGuestFixture{instances: map[string]runtime.Instance{}}, root: root}}}}
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "timer-host", TemplateRevisionID: "timer-template", BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: &gitFixture{fixture}}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	sql := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", admin, "project", 0, map[string]any{"name": "Timers"}, 201)["project_id"].(string)
	editor := func(name string) (string, string) {
		user := requestJSON(t, server, "POST", "/api/v1/users", admin, name, 0, map[string]any{"name": name, "role": "member"}, 201)["user_id"].(string)
		sql("INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,'editor')", owner.TenantID, project, user)
		return user, requestJSON(t, server, "POST", "/api/v1/api-keys", admin, name+"key", 0, map[string]any{"user_id": user, "name": name, "expires_at": time.Now().Add(time.Hour)}, 201)["token"].(string)
	}
	user, token := editor("creator")
	_, other := editor("editor")
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	adminClient := connectMCP(t, ctx, mcpHTTP(server, admin), mcpapi.LegacyProtocol)
	_, outside, err := server.Bootstrap(ctx, platform.NewID("outside"), "Another", "Other")
	if err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/me/repository-access"
	const origin = "https://studio.test:18899"
	proxy := strings.Repeat("a", 64)
	web, err := NewWeb(server.Service, registry, slog.Default(), owner.TenantID, origin, proxy)
	if err != nil {
		t.Fatal(err)
	}
	sample := rand.Text()
	write := func(method, resource, actor, key string, version int, payload any, status int) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(payload)
		if payload == nil {
			raw = nil
		}
		req := httptest.NewRequest(method, resource, bytes.NewReader(raw))
		req.RemoteAddr = "127.0.0.1:31000"
		for h, v := range map[string]string{"Authorization": "Bearer " + actor, "Origin": origin, "X-RunIsle-Proxy-Origin": origin, "X-RunIsle-Proxy-Token": proxy, "X-RunIsle-Console": "1", "Content-Type": "application/json", "Idempotency-Key": key} {
			req.Header.Set(h, v)
		}
		if version > 0 {
			req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, version))
		}
		res := httptest.NewRecorder()
		web.ServeHTTP(res, req)
		var out map[string]any
		if json.Unmarshal(res.Body.Bytes(), &out) != nil || strings.Contains(res.Body.String(), sample) || strings.Contains(res.Body.String(), "ciphertext") || res.Code != status {
			t.Fatalf("web %s wanted %d got %d code=%v", key, status, res.Code, out["code"])
		}
		return out
	}
	body := map[string]any{"name": "sample", "project_id": project, "host": "example.test", "port": 443, "username": "git", "repository_path": "org/repo.git", "host_key_sha256": "SHA256:" + strings.Repeat("A", 43), "auth_type": "ssh_password", "secret": sample, "enabled": true}
	requestJSON(t, server, "POST", path, token, "direct", 0, body, 403)
	item := write("POST", path, token, "createGrant", 0, body, 201)
	access := item["access_id"].(string)
	if write("POST", path, token, "createGrant", 0, body, 201)["access_id"] != access {
		t.Fatal("replay")
	}
	body["secret"] = rand.Text()
	write("POST", path, token, "createGrant", 0, body, 409)
	for _, k := range []string{admin, other, outside} {
		if len(requestJSON(t, server, "GET", path, k, "", 0, nil, 200)["items"].([]any)) != 0 {
			t.Fatal("grant visible across users")
		}
	}
	key2 := requestJSON(t, server, "POST", "/api/v1/api-keys", admin, "secondKey", 0, map[string]any{"user_id": user, "name": "second", "expires_at": time.Now().Add(time.Hour)}, 201)["token"].(string)
	list := callMCP(t, ctx, client, "repository_access_list", map[string]any{}, "ok", "")
	raw, _ := json.Marshal(list)
	if !bytes.Contains(raw, []byte(access)) || bytes.Contains(raw, []byte(sample)) || len(requestJSON(t, server, "GET", path, key2, "", 0, nil, 200)["items"].([]any)) != 1 {
		t.Fatal("bad metadata projection")
	}
	policy := map[string]any{"mode": "allowlist", "allow": []any{map[string]any{"protocol": "tcp", "target": "example.test", "port": 443}}}
	callMCP(t, ctx, adminClient, "project_outbound_set", map[string]any{"project_id": project, "enabled": true, "outbound": policy, "expected_version": 0, "idempotency_key": "grant"}, "ok", "")
	create := callMCP(t, ctx, client, "sandbox_create", map[string]any{"project_id": project, "template_id": "timer-template", "idempotency_key": "create", "outbound": policy}, "accepted", "")
	requireRuntimeOperation(t, server, token, create)
	sandbox := create["resource_id"].(string)
	imp := "/api/v1/sandboxes/" + sandbox + "/repository-imports"
	in := map[string]any{"access_id": access, "expected_version": 1, "ref": "HEAD", "directory": "source"}
	check := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM sandbox_repository_bindings WHERE sandbox_id=$1", sandbox).Scan(&n); err != nil || n != want {
			t.Fatalf("bindings %d %v", n, err)
		}
	}
	check(1)
	if out := requestJSON(t, server, "POST", imp, token, "import", 0, in, 409); !strings.Contains(fmt.Sprint(out), "REPOSITORY_HOST_MISMATCH") {
		t.Fatalf("unexpected import result %v", out["code"])
	}
	resource := path + "/" + access
	write("PATCH", resource, other, "other", 1, map[string]any{"enabled": false}, 404)
	// Rotate while the broker is awaiting a remote response. The caller
	// must cancel the read rather than waiting for a remote timeout.
	raw, _ = json.Marshal(in)
	req, err := http.NewRequestWithContext(ctx, "POST", server.URL+imp, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", "concurrent")
	status := make(chan int, 1)
	go func() {
		res, e := server.Client().Do(req)
		if e != nil {
			status <- 0
			return
		}
		defer res.Body.Close()
		status <- res.StatusCode
	}()
	select {
	case <-waiting:
	case <-time.After(3 * time.Second):
		t.Fatal("no in-flight fetch")
	}
	write("PATCH", resource, key2, "rotate", 1, map[string]any{"auth_type": "ssh_password", "secret": sample}, 200)
	select {
	case code := <-status:
		if code != 409 {
			t.Fatalf("concurrent rotate returned %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stale read not cancelled")
	}

	write("PATCH", resource, token, "stale", 1, map[string]any{"enabled": false}, 409)
	in["expected_version"] = 2
	if out := requestJSON(t, server, "POST", imp, token, "staleGrant", 0, in, 409); !strings.Contains(fmt.Sprint(out), "REPOSITORY_NOT_BOUND") {
		t.Fatal("rotated grant still bound")
	}
	sql("DELETE FROM project_members WHERE tenant_id=$1 AND user_id=$2", owner.TenantID, user)
	write("PATCH", resource, token, "disable", 2, map[string]any{"enabled": false}, 200)
	write("PATCH", resource, token, "enable", 3, map[string]any{"enabled": true}, 404)
	write("DELETE", resource, token, "revoke", 3, nil, 200)
	check(0)
}
