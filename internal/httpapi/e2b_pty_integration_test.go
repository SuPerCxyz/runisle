package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"runisle/internal/guestpty"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func TestPostgresEnvdTerminalInputLoss(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use an isolated PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("term"), "Terminals", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &providerFixture{sandboxes: map[string]string{}}
	var calls, starts atomic.Int32
	const helper = "/opt/runisle/bin/runisle-workspace"
	const pinned = "supervisor-v1-fixture"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/process.Process/") && r.URL.Path != "/files" && r.URL.Path != "/health" {
			fixture.serve(w, r)
			return
		}
		user, _, ok := r.BasicAuth()
		if !ok || user != "runisle" || r.Header.Get("X-Access-Token") != "fixture-envd" || r.Header.Get("X-API-Key") != "" {
			t.Error("wrong envd credential")
			w.WriteHeader(403)
			return
		}
		r.SetBasicAuth("agent", "")
		switch r.URL.Path {
		case "/files":
			if r.URL.Query().Get("path") == helper {
				fmt.Fprint(w, pinned)
				return
			}
		case "/process.Process/Start":
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if bytes.Contains(body, []byte(`"cmd":"`+helper+`"`)) {
				if bytes.Contains(body, []byte(`"probe"`)) {
					fixtureStream(w, fmt.Sprintf(`{"event":{"data":{"pty":%q}}}`, base64.StdEncoding.EncodeToString([]byte(guestpty.SupervisorVersion+"\r\n"))), `{"event":{"end":{"exited":true}}}`)
					return
				}
				starts.Add(1)
				w.Header().Set("Content-Type", "application/connect+json")
				fixtureWriteFrame(w, 0, `{"event":{"start":{"pid":5}}}`)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-ctx.Done():
				}
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		case "/process.Process/SendInput":
			calls.Add(1)
			wire, _, _ := w.(http.Hijacker).Hijack()
			wire.Close()
			return
		case "/process.Process/SendSignal":
			fmt.Fprint(w, "{}")
			return
		case "/process.Process/Connect":
			fixtureStream(w, "", `{"event":{"end":{"exited":true,"exitCode":221}}}`)
			return
		}
		fixture.serve(w, r)
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(cancel)
	cfg := runtime.E2BConfig{APIOrigin: upstream.URL, ProxyOrigin: upstream.URL, APIKey: "fixture-api", GuestUser: "runisle", TeamID: testE2BTeamID, WorkspaceHelperSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(pinned)))}
	setup := func(s *testServer) {
		provider, err := runtime.NewE2B(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "tty-guest", Provider: provider, TemplateRevisionID: "template-1", BuildRef: testBuildRef, BuildMarkerSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(testBuildMarker)))}); err != nil {
			t.Fatal(err)
		}
	}
	setup(server)
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "new", 0, schema{"name": "Terminal fixture"}, 201)
	op := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "create", 0, schema{"project_id": project["project_id"], "template_id": "template-1"}, 202)
	requireRuntimeOperation(t, server, token, op)
	id := op["resource_id"].(string)
	session := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	args := schema{"sandbox_id": id, "executable": "/bin/sh", "working_dir": ".", "args": []string{"-i"}, "rows": 24, "cols": 80, "idempotency_key": "open"}
	terminal := callMCP(t, ctx, session, "sandbox_pty_open", args, "ok", "")["pty_id"].(string)
	path := "/api/v1/sandboxes/" + id + "/ptys/" + terminal
	secret := "fixture-pending-terminal-input"
	input := schema{"sandbox_id": id, "pty_id": terminal, "input": secret, "sequence": 0, "idempotency_key": "unconfirmed"}
	callMCP(t, ctx, session, "sandbox_pty_write", input, "error", "PTY_INPUT_PENDING")
	restarted, _ := startMCPTest(t, ctx, dsn)
	setup(restarted)
	next := connectMCP(t, ctx, mcpHTTP(restarted, token), mcpapi.LegacyProtocol)
	callMCP(t, ctx, next, "sandbox_pty_write", input, "error", "PTY_INPUT_PENDING")
	input["idempotency_key"] = "other-key"
	callMCP(t, ctx, next, "sandbox_pty_write", input, "error", "PTY_INPUT_PENDING")
	if calls.Load() != 1 || starts.Load() != 1 {
		t.Fatal("unknown input or terminal dispatch was repeated")
	}
	_, other, err := server.IssueKey(ctx, platform.Command{Actor: owner, Key: "alternate", RequestID: "alternate"}, owner.UserID, "alternate", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requestJSON(t, server, "GET", path, other, "", 0, nil, 404)
	requestJSON(t, server, "POST", path+"/size", other, "foreign-resize", 0, schema{"rows": 22, "cols": 88}, 404)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var pending, private bool
	if err := pool.QueryRow(ctx, `SELECT t.envd_input_pending AND t.envd_next_input=0 AND t.resize_generation=0,position($3 in row_to_json(t)::text)=0
 AND NOT EXISTS(SELECT 1 FROM idempotency_keys k WHERE k.tenant_id=$1 AND position($3 in row_to_json(k)::text)>0)
 FROM runtime_ptys t WHERE t.tenant_id=$1 AND t.id=$2`, owner.TenantID, terminal, secret).Scan(&pending, &private); err != nil || !pending || !private {
		t.Fatal("a pending receipt or private input was persisted incorrectly")
	}
	closeOp := callMCP(t, ctx, next, "sandbox_pty_close", schema{"sandbox_id": id, "pty_id": terminal, "idempotency_key": "close"}, "accepted", "")
	requireRuntimeOperation(t, server, token, closeOp)
	if result := requestJSON(t, server, "GET", path, token, "", 0, nil, 200); result["state"] != "closed" || result["next_input_sequence"] != float64(0) {
		t.Fatal("close implied an unverified acknowledgement")
	}
	t.Log("verified one envd input request after response loss, API restart, same-key and different-key replays, owner key isolation, cleanup and metadata-only storage")
}
