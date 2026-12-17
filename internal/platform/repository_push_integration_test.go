package platform_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"runisle/contracts"
	"runisle/internal/httpapi"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

type pushAuth struct{ token string }

func (a pushAuth) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	req.Header.Set("Authorization", "Bearer "+a.token)
	return http.DefaultTransport.RoundTrip(req)
}

func pushConsoleServer(t *testing.T, f *platform.RepositoryPushFixture) *httptest.Server {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	registry, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	api := httpapi.New(f.Service, registry, logger)
	endpoint, err := mcpapi.HTTP(f.Service, registry, logger, "https://console.example.test")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	mux.Handle("/mcp", endpoint)
	root := "../../frontend/dist"
	mux.Handle("/assets/", http.FileServer(http.Dir(root)))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, root+"/index.html") })
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestPostgresRepositoryPushTransports(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	f := platform.NewRepositoryForkFixture(t, ctx, dsn)
	server := pushConsoleServer(t, f)
	client := mcp.NewClient(&mcp.Implementation{Name: "push-verification", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true, HTTPClient: &http.Client{Transport: pushAuth{f.Token}}}, &mcp.ClientSessionOptions{ProtocolVersion: mcpapi.ModernProtocol})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	in := f.Input
	path := "/api/v1/repositories/" + in.Repository
	nonce := platform.NewID("request")
	call := func(method, url, actor, key string, body any, want int) map[string]any {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, method, server.URL+url, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+actor)
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("If-Match", strconv.Quote(strconv.Itoa(f.Version)))
		req.Header.Set("Content-Type", "application/json")
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var result map[string]any
		if err = json.NewDecoder(res.Body).Decode(&result); err != nil || res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: expected %d, got %d", method, url, want, res.StatusCode)
		}
		return result
	}
	args := map[string]any{"project_id": in.Project, "workspace_id": in.Workspace, "source_revision": in.Source, "destination_ref": in.Destination, "remote_name": in.Remote}
	invoke := func(key string, wantError bool) map[string]any {
		t.Helper()
		params := map[string]any{"repository_id": in.Repository, "idempotency_key": key, "expected_version": f.Version}
		for name, value := range args {
			params[name] = value
		}
		reply, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "repository_push", Arguments: params})
		if err != nil || reply.IsError != wantError {
			t.Fatalf("MCP result error=%v", err)
		}
		data, err := json.Marshal(reply.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var envelope, decoded map[string]any
		if json.Unmarshal(data, &envelope) != nil || len(reply.Content) != 1 {
			t.Fatal("unexpected MCP envelope")
		}
		content, ok := reply.Content[0].(*mcp.TextContent)
		if !ok || json.Unmarshal([]byte(content.Text), &decoded) != nil || !reflect.DeepEqual(envelope, decoded) {
			t.Fatal("inconsistent push structured and text content")
		}
		category := "accepted"
		if wantError {
			problem, _ := envelope["error"].(map[string]any)
			if envelope["status"] != "error" || problem["code"] != "FORBIDDEN" || envelope["data"] != nil {
				t.Fatal("an absent or spent grant must be forbidden")
			}
			category = "FORBIDDEN"
		} else if envelope["status"] != category {
			t.Fatal("unexpected push status")
		}
		if os.Getenv("RUNISLE_TEST_MCP_MATRIX") == "1" {
			t.Logf("MCP_EVIDENCE repository_push http %s %s", session.InitializeResult().ProtocolVersion, category)
		}
		result, _ := envelope["data"].(map[string]any)
		return result
	}
	_, other, err := f.Service.Bootstrap(ctx, platform.NewID("outsider"), "Outside tenant", "Outside")
	if err != nil {
		t.Fatal(err)
	}
	probe := call("POST", "/api/v1/repositories/probe", f.Token, "check-parent", map[string]any{"repository_url": f.Parent, "check_remote": true}, 200)
	if probe["repository_id"] != in.Repository || probe["canonical_identity"] != "selfhost:synthetic-parent" || probe["remote_check_status"] != "accessible_with_refs" || f.ReadBytes.Load() == 0 {
		t.Fatalf("parent selected=%t mapped=%t status=%v bytes=%d", probe["repository_id"] == in.Repository, probe["canonical_identity"] == "selfhost:synthetic-parent", probe["remote_check_status"], f.ReadBytes.Load())
	}
	remotes := []platform.ResolveRemote{{Name: "origin", FetchURLs: []string{f.Parent}, PushURLs: []string{f.Secret.Remote}}}
	descriptor := map[string]any{"hints": platform.ResolveHints{Remotes: remotes}}
	reply, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "project_resolve", Arguments: descriptor})
	if err != nil || reply.IsError {
		t.Fatal("Git descriptor lookup failed")
	}
	var match struct{ Data platform.ProjectResolution }
	parsed, err := json.Marshal(reply.StructuredContent)
	if err != nil || json.Unmarshal(parsed, &match) != nil || match.Data.SelectedProject == nil || *match.Data.SelectedProject != in.Project {
		t.Fatal("fetch and publication targets were conflated")
	}
	if got := call("POST", "/api/v1/projects/resolve", other, "hidden", descriptor, 200); got["selected_project_id"] != nil || len(got["candidates"].([]any)) != 0 {
		t.Fatal("cross-tenant parent mapping")
	}
	args["confirmed"] = true
	call("POST", path+"/pushes", f.Token, nonce, args, 400)
	delete(args, "confirmed")
	call("POST", path+"/push-plans", other, nonce, args, 404)
	invoke("no-grant", true)
	if f.Posts.Load() != 0 || f.SentBytes.Load() != 0 || f.WrongEndpoint.Load() != 0 {
		t.Fatal("remote discovery granted write access")
	}
	plan := call("POST", path+"/push-plans", f.Token, nonce, args, 200)
	grant := call("POST", path+"/push-grants", f.Token, nonce, plan, 201)
	if grant["request_digest"] != plan["request_digest"] || plan["target_url"] != f.Secret.Remote || plan["credential_connection_id"] != f.Secret.ID || plan["secret_ref"] != f.Secret.Ref {
		t.Fatal("grant effect mismatch")
	}
	result := invoke(nonce, false)
	if call("POST", path+"/pushes", f.Token, nonce, args, 202)["operation_id"] != result["operation_id"] {
		t.Fatal("replay mismatch")
	}
	op := result["operation_id"].(string)
	call("GET", path+"/pushes/"+op, other, nonce, nil, 404)
	f.RunOne(t, ctx, op, false)
	f.VerifyBranch(t, ctx, in.Destination)
	f.VerifyReadSource(t, ctx)
	t.Logf("parent discovery bytes=%d fork receive bytes=%d write requests=%d", f.ReadBytes.Load(), f.SentBytes.Load(), f.Posts.Load())
	if call("GET", path+"/pushes/"+op, f.Token, nonce, nil, 200)["state"] != "confirmed" {
		t.Fatal("unconfirmed status")
	}
	invoke("spent-grant", true)
	if f.Posts.Load() != 1 {
		t.Fatal("duplicate send")
	}
}

func TestPostgresRepositoryPushConsole(t *testing.T) {
	if os.Getenv("RUNISLE_TEST_PUSH_UI") != "1" {
		t.Skip("set RUNISLE_TEST_PUSH_UI=1 with an isolated PostgreSQL database and a built console")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancel()
	f := platform.NewRepositoryPushFixture(t, ctx, os.Getenv("RUNISLE_TEST_DATABASE_URL"))
	server := pushConsoleServer(t, f)
	done := make(chan struct{})
	go func() { defer close(done); f.Service.RunWorker(ctx) }()
	defer func() { cancel(); <-done }()
	temp := t.TempDir()
	file := filepath.Join(temp, "auth.json")
	raw, _ := json.Marshal(map[string]string{"token": f.Token, "workspace": f.Input.Workspace, "head": f.Input.Source, "destination": f.Input.Destination, "remote": f.Secret.Remote})
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "node", "node_modules/@playwright/test/cli.js", "test", "tests/repository-push.spec.ts", "--output", filepath.Join(temp, "artifacts"), "--reporter", "line")
	cmd.Dir = "../../frontend"
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "RUNISLE_UI_TEST_URL=" + server.URL, "RUNISLE_PUSH_FIXTURE=" + file}
	if browsers := os.Getenv("PLAYWRIGHT_BROWSERS_PATH"); browsers != "" {
		cmd.Env = append(cmd.Env, "PLAYWRIGHT_BROWSERS_PATH="+browsers)
	}
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("push browser: %v\n%s", err, output)
	}
	t.Logf("push browser: %s", output)
	f.VerifyBranch(t, ctx, f.Input.Destination)
	if f.Posts.Load() != 1 {
		t.Fatal("unexpected publication count")
	}
}
