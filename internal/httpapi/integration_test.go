package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"runisle/contracts"
	"runisle/internal/platform"
)

type testServer struct {
	*httptest.Server
	*platform.Service
}

func startTestServer(t *testing.T, ctx context.Context, dsn string, registry *contracts.Registry, worker bool, objectDir string) *testServer {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc, err := platform.Open(ctx, dsn, logger)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Migrate(ctx); err != nil {
		svc.Close()
		t.Fatal(err)
	}
	if err := svc.ConfigureObjects(objectDir); err != nil {
		svc.Close()
		t.Fatal(err)
	}
	server := httptest.NewServer(New(svc, registry, logger))
	workerContext, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if worker {
			svc.RunWorker(workerContext)
		}
	}()
	t.Cleanup(func() {
		server.Close()
		cancel()
		<-done
		svc.Close()
	})
	return &testServer{server, svc}
}

func requestJSON(t *testing.T, server *testServer, method, path, token, key string, version int, payload any, wanted int) map[string]any {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", key)
	req.Header.Set("Content-Type", "application/json")
	if version > 0 {
		req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, version))
	}
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != wanted {
		t.Fatalf("%s %s: wanted %d, got %d, request %s", method, path, wanted, res.StatusCode, res.Header.Get("X-Request-ID"))
	}
	if wanted == 204 {
		return nil
	}
	out := map[string]any{}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPostgresControlPlaneHTTP(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	registry, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	a := startTestServer(t, ctx, dsn, registry, false, "")
	owner, token, err := a.Bootstrap(ctx, platform.NewID("tenant"), "Integration", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := a.Bootstrap(ctx, platform.NewID("tenant"), "Separate tenant", "Other admin")
	if err != nil {
		t.Fatal(err)
	}
	const prefix = "/api/v1"
	requestJSON(t, a, "GET", "/healthz", "", "", 0, nil, 204)
	requestJSON(t, a, "GET", "/readyz", "", "", 0, nil, 204)
	api := requestJSON(t, a, "GET", prefix+"/openapi.json", "", "", 0, nil, 200)
	if api["openapi"] != "3.1.0" {
		t.Fatal("OpenAPI document did not advertise 3.1")
	}
	requestJSON(t, a, "GET", prefix+"/projects", "", "", 0, nil, 401)
	requestJSON(t, a, "POST", prefix+"/projects", token, "bad-kind", 0, map[string]any{"name": "bad", "project_kind": "other"}, 400)
	requestJSON(t, a, "POST", prefix+"/projects", token, "bad-tenant", 0, map[string]any{"name": "bad", "tenant_id": "other"}, 400)
	project := requestJSON(t, a, "POST", prefix+"/projects", token, "new-project", 0,
		map[string]any{"name": "Durable project", "project_kind": "empty"}, 201)
	projectID := project["project_id"].(string)
	p := prefix + "/projects/" + projectID
	if project["project_revision_manifest_id"] == nil || len(project["identities"].([]any)) != 1 {
		t.Fatal("empty project has no platform manifest and verified identity")
	}
	requestJSON(t, a, "GET", p, outsider, "", 0, nil, 404)
	requestJSON(t, a, "PATCH", p, token, "patch-first", 1, map[string]any{"name": "Updated"}, 200)
	stale := requestJSON(t, a, "PATCH", p, token, "patch-stale", 1, map[string]any{"name": "Wrong"}, 409)
	if stale["code"] != "STALE_VERSION" {
		t.Fatalf("expected STALE_VERSION, got %v", stale["code"])
	}
	requestJSON(t, a, "POST", prefix+"/projects", token, "new-project", 0, map[string]any{"name": "different"}, 409)
	queued := requestJSON(t, a, "POST", p+"/archive", token, "archive", 2, nil, 202)
	opPath := prefix + "/operations/" + queued["operation_id"].(string)
	if queued["state"] != "pending" {
		t.Fatal("async archive was not pending before worker started")
	}
	a.Server.Close()

	b := startTestServer(t, ctx, dsn, registry, true, "")
	var state any
	for attempt := 0; attempt < 40; attempt++ {
		state = requestJSON(t, b, "GET", opPath, token, "", 0, nil, 200)["state"]
		if state == "succeeded" {
			break
		}
		if state == "failed" {
			t.Fatalf("archive worker failed after restart: %v", requestJSON(t, b, "GET", opPath, token, "", 0, nil, 200)["error_code"])
		}
		time.Sleep(50 * time.Millisecond)
	}
	if state != "succeeded" {
		t.Fatalf("pending operation did not complete after new worker started: %v", state)
	}
	archived := requestJSON(t, b, "GET", p, token, "", 0, nil, 200)
	if archived["name"] != "Updated" || archived["state"] != "archived" || archived["version"] != float64(3) {
		t.Fatal("archive did not commit exactly once against the expected version")
	}
	replay := requestJSON(t, b, "POST", prefix+"/projects", token, "new-project", 0, map[string]any{"name": "Durable project", "project_kind": "empty"}, 201)
	if replay["project_id"] != projectID {
		t.Fatal("project idempotency did not survive API restart")
	}
	identityID := project["identities"].([]any)[0].(map[string]any)["identity_id"].(string)
	changed := requestJSON(t, b, "DELETE", p+"/identities/"+identityID, token, "revoke-identity", 3, nil, 200)
	if changed["identities"].([]any)[0].(map[string]any)["verification"].(map[string]any)["state"] != "revoked" {
		t.Fatal("identity revoke did not persist")
	}
	events := requestJSON(t, b, "GET", prefix+"/events", token, "", 0, nil, 200)["items"].([]any)
	if len(events) < 5 {
		t.Fatal("expected persistent outbox events")
	}
	audit := requestJSON(t, b, "GET", prefix+"/audit-logs", token, "", 0, nil, 200)["items"].([]any)
	if len(audit) < 5 {
		t.Fatal("expected persistent audit events")
	}
	encoded, _ := json.Marshal(audit)
	if bytes.Contains(encoded, []byte(token)) {
		t.Fatal("audit output contained the credential")
	}

	t.Run("key-replay-and-revocation", func(t *testing.T) {
		var roleVersion = 1
		user := requestJSON(t, b, "POST", prefix+"/users", token, "member", 0,
			map[string]any{"name": "Member", "role": "member"}, 201)["user_id"].(string)
		payload := map[string]any{"name": "member-key", "user_id": user, "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}
		issued := requestJSON(t, b, "POST", prefix+"/api-keys", token, "issue", 0, payload, 201)
		memberToken := issued["token"].(string)
		reissued := requestJSON(t, b, "POST", prefix+"/api-keys", token, "issue", 0, payload, 200)
		if reissued["replayed"] != true || reissued["token"] != nil || reissued["api_key_id"] != issued["api_key_id"] {
			t.Fatal("key replay did not return original key metadata without token")
		}
		requestJSON(t, b, "GET", prefix+"/me", memberToken, "", 0, nil, 200)
		requestJSON(t, b, "GET", p, memberToken, "", 0, nil, 404)
		membership := prefix + "/users/" + user + "/membership"
		requestJSON(t, b, "PATCH", membership, token, "revoke-member", roleVersion, map[string]any{"role": "member", "revoked": true}, 200)
		roleVersion++
		member := requestJSON(t, b, "PATCH", membership, token, "edit-revoked-member", roleVersion, map[string]any{"role": "viewer"}, 200)
		if member["revoked_at"] == nil {
			t.Fatal("omitting revoked cleared the revocation timestamp")
		}
		roleVersion++
		requestJSON(t, b, "PATCH", membership, token, "restore-member", roleVersion, map[string]any{"role": "viewer", "revoked": false}, 200)
		requestJSON(t, b, "GET", prefix+"/me", memberToken, "", 0, nil, 401)
		newKey := requestJSON(t, b, "POST", prefix+"/api-keys", token, "replace", 0, payload, 201)["token"].(string)
		requestJSON(t, b, "POST", prefix+"/projects", newKey, "forbidden", 0, map[string]any{"name": "Viewer project"}, 403)
		requestJSON(t, b, "GET", prefix+"/audit-logs", newKey, "", 0, nil, 403)
	})

	t.Run("concurrent-quota", func(t *testing.T) {
		requestJSON(t, b, "PATCH", prefix+"/tenants/"+owner.TenantID, token, "quota", 1, map[string]any{"project_limit": 2}, 200)
		var w sync.WaitGroup
		results := make(chan int, 2)
		for _, key := range []string{"race-a", "race-b"} {
			w.Go(func() {
				req, err := http.NewRequest("POST", b.URL+prefix+"/projects", strings.NewReader(`{"name":"Quota"}`))
				if err != nil {
					t.Error(err)
					return
				}
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Idempotency-Key", key)
				res, err := b.Client().Do(req)
				if err != nil {
					t.Error(err)
					return
				}
				res.Body.Close()
				results <- res.StatusCode
			})
		}
		w.Wait()
		close(results)
		count := map[int]int{}
		for status := range results {
			count[status]++
		}
		if count[201] != 1 || count[429] != 1 {
			t.Fatalf("concurrent quota returned %v", count)
		}
	})
}
