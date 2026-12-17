package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/contracts"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

const testMCPOrigin = "https://console.example.test"

type mcpCredentials struct{ token string }

func (c mcpCredentials) RoundTrip(request *http.Request) (*http.Response, error) {
	req := request.Clone(request.Context())
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Origin", testMCPOrigin)
	return http.DefaultTransport.RoundTrip(req)
}

func startMCPTest(t *testing.T, ctx context.Context, dsn string) (*testServer, *contracts.Registry) {
	t.Helper()
	return startMCPObjectTest(t, ctx, dsn, filepath.Join(t.TempDir(), "objects"))
}

func startMCPObjectTest(t *testing.T, ctx context.Context, dsn, dir string) (*testServer, *contracts.Registry) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	registry, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := platform.Open(ctx, dsn, logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.ConfigureObjects(dir); err != nil {
		t.Fatal(err)
	}
	endpoint, err := mcpapi.HTTP(svc, registry, logger, testMCPOrigin)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", endpoint)
	mux.Handle("/", New(svc, registry, logger))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &testServer{server, svc}, registry
}

func mcpHTTP(server *testServer, token string) mcp.Transport {
	return &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: mcpCredentials{token}}}
}

func mcpStdio(ctx context.Context, binary, dsn, token string) mcp.Transport {
	cmd := exec.CommandContext(ctx, binary, "mcp-stdio")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "RUNISLE_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "RUNISLE_DATABASE_URL="+dsn, "RUNISLE_EXTERNAL_WORKER=1", "RUNISLE_MCP_API_KEY="+token)
	return &mcp.CommandTransport{Command: cmd}
}

func connectMCP(t *testing.T, ctx context.Context, transport mcp.Transport, version string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "runisle-acceptance", Version: "1"}, nil)
	var methods []string
	client.AddSendingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			methods = append(methods, method)
			return next(ctx, method, req)
		}
	})
	session, err := client.Connect(ctx, transport, &mcp.ClientSessionOptions{ProtocolVersion: version})
	if err != nil {
		t.Fatalf("connect MCP using %s: %v", version, err)
	}
	t.Cleanup(func() { _ = session.Close() })
	if session.InitializeResult().ProtocolVersion != version {
		t.Fatalf("expected %s, negotiated %s", version, session.InitializeResult().ProtocolVersion)
	}
	caps := session.InitializeResult().Capabilities
	_, isHTTP := transport.(*mcp.StreamableClientTransport)
	mode := "stdio"
	if isHTTP {
		mode = "http"
	}
	observedMCPTransports.Store(session, mode)
	t.Cleanup(func() { observedMCPTransports.Delete(session) })
	canSubscribe := version == mcpapi.ModernProtocol || !isHTTP
	if caps == nil || caps.Tools == nil || caps.Resources == nil || caps.Prompts == nil ||
		caps.Tools.ListChanged || caps.Resources.ListChanged || caps.Prompts.ListChanged || caps.Resources.Subscribe != canSubscribe {
		t.Fatal("MCP discovery did not accurately describe the available capabilities")
	}
	wanted := []string{"server/discover"}
	if version == mcpapi.LegacyProtocol {
		wanted = []string{"initialize", "notifications/initialized"}
	}
	if !reflect.DeepEqual(methods, wanted) {
		t.Fatalf("unexpected %s handshake: %v", version, methods)
	}
	return session
}

func callMCP(t *testing.T, ctx context.Context, session *mcp.ClientSession, name string, args any, state, code string) map[string]any {
	t.Helper()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	payload, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var envelope map[string]any
	err = json.Unmarshal(payload, &envelope)
	if err != nil || envelope["status"] != state || result.IsError != (state == "error") {
		t.Fatalf("%s returned unexpected status %v or result shape", name, envelope["status"])
	}
	if len(result.Content) != 1 {
		t.Fatalf("%s did not return one text result", name)
	}
	content, ok := result.Content[0].(*mcp.TextContent)
	var decoded map[string]any
	if !ok || json.Unmarshal([]byte(content.Text), &decoded) != nil || !reflect.DeepEqual(envelope, decoded) {
		t.Fatalf("%s returned inconsistent structured and text content", name)
	}
	if code != "" {
		problem, _ := envelope["error"].(map[string]any)
		if problem["code"] != code || envelope["data"] != nil {
			t.Fatalf("%s returned error %v, want %s", name, problem["code"], code)
		}
	}
	if os.Getenv("RUNISLE_TEST_MCP_MATRIX") == "1" {
		mode, ok := observedMCPTransports.Load(session)
		if !ok {
			t.Fatal("untracked MCP test session")
		}
		category := state
		if state == "error" {
			category = code
		}
		if category != "" {
			t.Logf("MCP_EVIDENCE %s %s %s %s", name, mode, session.InitializeResult().ProtocolVersion, category)
		}
	}
	data, _ := envelope["data"].(map[string]any)
	return data
}

func checkMCPTools(t *testing.T, ctx context.Context, session *mcp.ClientSession, registry *contracts.Registry, count int) {
	t.Helper()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != count || list.NextCursor != "" {
		t.Fatalf("wanted %d discoverable tools, got %d", count, len(list.Tools))
	}
	for _, tool := range list.Tools {
		def, ok := registry.Definition(tool.Name)
		if !ok || def.Description != tool.Description {
			t.Fatalf("tool %s is absent from the canonical catalog", tool.Name)
		}
		for _, schema := range []struct {
			wire any
			spec json.RawMessage
		}{{tool.InputSchema, def.Input}, {tool.OutputSchema, def.Output}, {tool.Annotations, def.Annotations}} {
			encoded, err := json.Marshal(schema.wire)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := contracts.Decode(bytes.NewReader(encoded))
			spec, specErr := contracts.Decode(bytes.NewReader(schema.spec))
			if err != nil || specErr != nil || !reflect.DeepEqual(wire, spec) {
				t.Fatalf("tool %s differs from the canonical contract", tool.Name)
			}
		}
	}
}

func TestPostgresMCPTransports(t *testing.T) {
	dsn, binary := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_TEST_BINARY")
	if dsn == "" || binary == "" {
		t.Skip("use bash scripts/test-control-plane.sh for MCP wire and PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	t.Cleanup(cancel)
	server, registry := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "MCP", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	const name, key = "Cross-transport MCP project", "mcp-project-replay"
	var projectID string
	args := map[string]any{"name": name, "idempotency_key": key, "expected_version": json.Number("0.0")}
	for _, version := range []string{mcpapi.ModernProtocol, mcpapi.LegacyProtocol} {
		for _, mode := range []string{"http", "stdio"} {
			t.Run(version+"/"+mode, func(t *testing.T) {
				transport := mcpHTTP(server, token)
				if mode == "stdio" {
					transport = mcpStdio(ctx, binary, dsn, token)
				}
				session := connectMCP(t, ctx, transport, version)
				checkMCPTools(t, ctx, session, registry, 96)
				p := callMCP(t, ctx, session, "project_create", args, "ok", "")
				id, _ := p["project_id"].(string)
				if !platform.ValidID(id) || (projectID != "" && projectID != id) {
					t.Fatal("project creation was not idempotent across MCP modes")
				}
				projectID = id
			})
		}
	}
	rest := requestJSON(t, server, "POST", "/api/v1/projects", token, key, 0, map[string]any{"name": name}, http.StatusCreated)
	page, err := server.ListProjects(ctx, owner, platform.ProjectFilter{Name: name})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != projectID || rest["project_id"] != projectID {
		t.Fatal("REST and MCP did not produce one PostgreSQL project")
	}
	replay := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	callMCP(t, ctx, replay, "project_create", map[string]any{"name": "Different project", "idempotency_key": key}, "error", "IDEMPOTENCY_CONFLICT")
	callMCP(t, ctx, replay, "project_get", map[string]any{"project_id": projectID, "tenant_id": owner.TenantID}, "error", "INVALID_ARGUMENT")
	pageData := callMCP(t, ctx, replay, "project_list", map[string]any{"limit": json.Number("1.0")}, "ok", "")
	if len(pageData["items"].([]any)) != 1 {
		t.Fatal("integral JSON limit did not select one item")
	}
}

func TestPostgresMCPAuthorization(t *testing.T) {
	dsn, binary := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_TEST_BINARY")
	if dsn == "" || binary == "" {
		t.Skip("use bash scripts/test-control-plane.sh for MCP wire and PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	server, registry := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "MCP access", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	outsiderActor, outsider, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Outside", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	for _, probe := range []struct {
		token, origin, protocol string
		status                  int
	}{{"", "", "", http.StatusUnauthorized}, {token, "https://unauthorized.example.test", "", http.StatusForbidden},
		{token, testMCPOrigin, "2024-11-05", http.StatusBadRequest}} {
		request, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json, text/event-stream")
		request.Header.Set("Authorization", "Bearer "+probe.token)
		if probe.origin != "" {
			request.Header.Set("Origin", probe.origin)
		}
		request.Header.Set("MCP-Protocol-Version", probe.protocol)
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != probe.status {
			t.Fatalf("MCP transport status %d, want %d", response.StatusCode, probe.status)
		}
	}
	authorized := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	outside := connectMCP(t, ctx, mcpHTTP(server, outsider), mcpapi.ModernProtocol)
	project := callMCP(t, ctx, authorized, "project_create", map[string]any{"name": "Private", "idempotency_key": "create"}, "ok", "")
	projectID := project["project_id"].(string)
	workspace := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "private-workspace", 0,
		map[string]any{"project_id": projectID, "base_revision": project["project_revision_manifest_id"], "name": "Private WS"}, http.StatusCreated)
	wsArgs := map[string]any{"workspace_id": workspace["workspace_id"]}
	callMCP(t, ctx, authorized, "workspace_get", wsArgs, "ok", "")
	callMCP(t, ctx, authorized, "workspace_status", wsArgs, "ok", "")
	callMCP(t, ctx, authorized, "workspace_list", map[string]any{"project_id": projectID}, "ok", "")
	callMCP(t, ctx, authorized, "workspace_diff", wsArgs, "ok", "")
	checkpoint := requestJSON(t, server, "POST", "/api/v1/workspaces/"+workspace["workspace_id"].(string)+"/checkpoints",
		token, "host-local-checkpoint", int(workspace["version"].(float64)), map[string]any{"target_durability": "host_local"}, http.StatusCreated)
	saved := callMCP(t, ctx, authorized, "workspace_status", wsArgs, "ok", "")
	if saved["last_checkpoint_id"] != checkpoint["checkpoint_id"] || saved["durability"] != "saved_local" || saved["last_durable_checkpoint_id"] != nil {
		t.Fatal("MCP workspace status lost or overstated the host-local checkpoint")
	}
	callMCP(t, ctx, outside, "workspace_get", wsArgs, "error", "NOT_FOUND")
	callMCP(t, ctx, outside, "project_get", map[string]any{"project_id": projectID}, "error", "NOT_FOUND")
	listed, err := authorized.ListResources(ctx, nil)
	if err != nil || len(listed.Resources) != 1 || listed.Meta[mcp.MetaKeyServerInfo] == nil {
		t.Fatalf("modern resource list missed one visible project or response metadata: %v", err)
	}
	hidden, err := outside.ListResources(ctx, nil)
	if err != nil || len(hidden.Resources) != 0 {
		t.Fatalf("another tenant could enumerate private resources: %v", err)
	}
	templates, err := authorized.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatalf("MCP resource template discovery failed: %v", err)
	}
	if len(templates.ResourceTemplates) != 20 {
		t.Fatalf("wanted 20 resource templates, got %d", len(templates.ResourceTemplates))
	}
	for _, uri := range []string{"microvm://test-runs/{test_run_id}/artifacts/{artifact_id}", "microvm://test-runs/{test_run_id}/preview"} {
		if !slices.ContainsFunc(templates.ResourceTemplates, func(template *mcp.ResourceTemplate) bool { return template.URITemplate == uri }) {
			t.Fatalf("MCP discovery did not advertise %s", uri)
		}
	}
	resource := &mcp.ReadResourceParams{URI: "microvm://projects/" + projectID}
	read, err := authorized.ReadResource(ctx, resource)
	if err != nil || len(read.Contents) != 1 || !strings.Contains(read.Contents[0].Text, projectID) {
		t.Fatalf("project resource read failed: %v", err)
	}
	_, err = outside.ReadResource(ctx, resource)
	checkMCPDenied(t, err)
	prompts, err := authorized.ListPrompts(ctx, nil)
	wantPrompts := map[string]string{
		"coding_task": "project_id", "debug_task": "sandbox_id", "python_analysis": "project_id",
		"go_test_and_fix": "project_id", "sandbox_cleanup": "sandbox_id", "continue_project": "project_id",
		"parallel_agent_task": "project_id", "review_workspace_changes": "workspace_id",
		"resolve_task_environment": "project_id", "run_project_test_matrix": "test_plan_id",
	}
	if err != nil || len(prompts.Prompts) != len(wantPrompts) {
		t.Fatalf("MCP prompt discovery failed: %v", err)
	}
	for _, prompt := range prompts.Prompts {
		arg, ok := wantPrompts[prompt.Name]
		if !ok || len(prompt.Arguments) != 1 || !prompt.Arguments[0].Required || prompt.Arguments[0].Name != arg {
			t.Fatalf("unexpected prompt definition: %v", prompt)
		}
		delete(wantPrompts, prompt.Name)
		if arg != "project_id" {
			continue
		}
		params := &mcp.GetPromptParams{Name: prompt.Name, Arguments: map[string]string{arg: projectID}}
		workflow, err := authorized.GetPrompt(ctx, params)
		if err != nil || len(workflow.Messages) != 1 {
			t.Fatalf("project prompt %s failed: %v", prompt.Name, err)
		}
		content, ok := workflow.Messages[0].Content.(*mcp.TextContent)
		if !ok || !strings.Contains(content.Text, projectID) {
			t.Fatalf("project prompt %s failed to bind to the authorized project", prompt.Name)
		}
	}
	prompt := &mcp.GetPromptParams{Name: "review_workspace_changes", Arguments: map[string]string{"workspace_id": wsArgs["workspace_id"].(string)}}
	review, err := authorized.GetPrompt(ctx, prompt)
	if err != nil || len(review.Messages) != 1 {
		t.Fatalf("workspace prompt failed: %v", err)
	}
	_, err = outside.GetPrompt(ctx, prompt)
	checkMCPDenied(t, err)
	audit, err := server.Audit(ctx, outsiderActor, "", 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"workspace_get", "project_get", "resources/read", "prompts/get"} {
		denied := false
		for _, event := range audit.Items {
			denied = denied || (event.Action == action && event.Outcome == "denied" && event.ResourceID == "")
		}
		if !denied {
			t.Fatalf("missing tenant-scoped audit event for %s", action)
		}
	}

	makeCommand := func(key string) platform.Command {
		return platform.Command{Actor: owner, RequestID: platform.NewID("req"), Key: key}
	}
	reader, err := server.CreateUser(ctx, makeCommand("reader"), "Viewer", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	key, credential, err := server.IssueKey(ctx, makeCommand("reader-key"), reader.ID, "MCP viewer", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	viewer := connectMCP(t, ctx, mcpHTTP(server, credential), mcpapi.ModernProtocol)
	viewerStdio := connectMCP(t, ctx, mcpStdio(ctx, binary, dsn, credential), mcpapi.ModernProtocol)
	checkMCPTools(t, ctx, viewer, registry, 51)
	for _, principal := range []struct {
		session *mcp.ClientSession
		token   string
	}{{authorized, token}, {viewer, credential}} {
		visible, err := principal.session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		catalogue := requestJSON(t, server, "GET", "/api/v1/mcp/tools", principal.token, "", 0, nil, 200)
		names := make([]string, 0, len(visible.Tools))
		for _, entry := range catalogue["tools"].([]any) {
			names = append(names, entry.(map[string]any)["name"].(string))
		}
		expected := make([]string, 0, len(visible.Tools))
		for _, entry := range visible.Tools {
			expected = append(expected, entry.Name)
		}
		slices.Sort(expected)
		if !slices.Equal(expected, names) {
			t.Fatal("the console catalogue differs from the authenticated MCP tools list")
		}
	}
	requestJSON(t, server, "GET", "/api/v1/mcp/tools/project_create", credential, "", 0, nil, 404)
	requestJSON(t, server, "GET", "/api/v1/mcp/tools/project_create", token, "", 0, nil, 200)
	callMCP(t, ctx, viewer, "project_create", map[string]any{"name": "Denied", "idempotency_key": "denied"}, "error", "FORBIDDEN")
	callMCP(t, ctx, viewerStdio, "project_get", map[string]any{"project_id": projectID}, "error", "NOT_FOUND")
	if _, err := server.RevokeKey(ctx, makeCommand("revoke"), key.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := viewer.ListTools(ctx, nil); err == nil {
		t.Fatal("revoked credential retained HTTP access")
	}
	if _, err := viewerStdio.ListTools(ctx, nil); err == nil {
		t.Fatal("revoked credential retained stdio access")
	}
	requestJSON(t, server, "GET", "/api/v1/mcp/tools", credential, "", 0, nil, 401)
}

func checkMCPDenied(t *testing.T, err error) {
	t.Helper()
	var wire *jsonrpc.Error
	if !errors.As(err, &wire) || wire.Code != -32002 {
		t.Fatalf("wanted a tenant-safe resource error, got %v", err)
	}
}

func TestPostgresMCPRevisionSourceLimit(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for MCP revision tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	_, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "MCP manifest", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "source-project", 0, map[string]any{"name": "Repeated sources"}, 201)
	projectPath := "/api/v1/projects/" + project["project_id"].(string)
	base := project["project_revision_manifest_id"].(string)
	version := int(project["version"].(float64))
	var lastSource string
	for i := range platform.MaxProjectSources {
		name := fmt.Sprintf("source-%d", i)
		merged := requestJSON(t, server, "POST", projectPath+"/sync", token, name, version,
			platform.SyncSource{SourceType: "directory", Name: name, MountPath: name, BaseRevisionID: &base}, 201)
		base, version, lastSource = merged["project_revision_manifest_id"].(string), int(merged["project_version"].(float64)), merged["source_id"].(string)
	}
	overLimit := requestJSON(t, server, "POST", projectPath+"/sync", token, "excess", version,
		platform.SyncSource{SourceType: "directory", Name: "Excess", MountPath: "excess", BaseRevisionID: &base}, 409)
	if overLimit["code"] != "SOURCE_LIMIT_EXCEEDED" {
		t.Fatalf("65th source failed with %v", overLimit["code"])
	}
	// 更新一个已存在的来源应保留 64 个来源，并证明超限请求没有推进项目版本。
	updated := requestJSON(t, server, "POST", projectPath+"/sync", token, "update-source", version,
		platform.SyncSource{SourceType: "directory", SourceID: lastSource, MountPath: "updated", BaseRevisionID: &base}, 201)
	workspace := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "sources-workspace", 0,
		map[string]any{"project_id": project["project_id"], "base_revision": updated["project_revision_manifest_id"], "name": "All sources"}, 201)
	session := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	status := callMCP(t, ctx, session, "workspace_status", map[string]any{"workspace_id": workspace["workspace_id"]}, "ok", "")
	if len(status["per_source_revisions"].([]any)) != platform.MaxProjectSources {
		t.Fatal("MCP omitted sources from the immutable workspace revision")
	}
}

func TestPostgresMCPModernRequestCancellation(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for MCP cancellation tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "MCP request cancellation", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "cancel-project", 0, map[string]any{"name": "Locked project"}, 201)
	locker, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close(ctx)
	lock, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `SELECT 1 FROM projects WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, owner.TenantID, project["project_id"]); err != nil {
		t.Fatal(err)
	}
	session := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	args := map[string]any{"project_id": project["project_id"], "expected_version": project["version"], "idempotency_key": "cancel-http"}
	callCtx, cancelCall := context.WithCancel(ctx)
	defer cancelCall()
	done := make(chan error, 1)
	go func() {
		_, err := session.CallTool(callCtx, &mcp.CallToolParams{Name: "project_archive", Arguments: args})
		done <- err
	}()
	waitForLock := func(wanted bool) {
		t.Helper()
		deadline, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		ticker := time.NewTicker(15 * time.Millisecond)
		defer ticker.Stop()
		for {
			var blocked bool
			if err := lock.QueryRow(deadline, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
				WHERE datname=current_database() AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			if blocked == wanted {
				return
			}
			select {
			case <-deadline.Done():
				t.Fatalf("MCP query lock state did not become %v", wanted)
			case <-ticker.C:
			}
		}
	}
	waitForLock(true)
	cancelCall()
	waitForLock(false)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("disconnected MCP request ended with %v", err)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var queued bool
	if err := locker.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM operations WHERE tenant_id=$1 AND kind='project.archive')`, owner.TenantID).Scan(&queued); err != nil || queued {
		t.Fatalf("cancelled HTTP request left a queued mutation: %v", err)
	}
	callMCP(t, ctx, session, "project_archive", args, "accepted", "")
}

func TestPostgresMCPSharedOperations(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for MCP operation tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	t.Cleanup(cancel)
	server, registry := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "MCP runtime", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &providerFixture{sandboxes: make(map[string]string)}
	provider := httptest.NewServer(http.HandlerFunc(fixture.serve))
	t.Cleanup(provider.Close)
	if err := configureFixtureE2B(ctx, server.Service, owner.TenantID, provider.URL, "fixture-api"); err != nil {
		t.Fatal(err)
	}
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	checkMCPTools(t, ctx, client, registry, 110)
	project := callMCP(t, ctx, client, "project_create", map[string]any{"name": "Scoped runtime", "idempotency_key": "new-project"}, "ok", "")
	projectID := project["project_id"]
	archive := callMCP(t, ctx, client, "project_archive", map[string]any{"project_id": projectID, "expected_version": project["version"],
		"idempotency_key": "archive"}, "accepted", "")
	archiveArgs := map[string]any{"operation_id": archive["operation_id"]}
	callMCP(t, ctx, client, "sandbox_operation_get", archiveArgs, "error", "NOT_FOUND")
	callMCP(t, ctx, client, "operation_get", archiveArgs, "accepted", "")
	archiveArgs["idempotency_key"] = "cancel-archive"
	cancelled := callMCP(t, ctx, client, "operation_cancel", archiveArgs, "ok", "")
	if cancelled["state"] != "cancelled" || callMCP(t, ctx, client, "project_get", map[string]any{"project_id": projectID}, "ok", "")["state"] != "active" {
		t.Fatal("cancelling the queued archive changed the project")
	}

	op := callMCP(t, ctx, client, "sandbox_create", map[string]any{"project_id": projectID, "template_id": "template-1",
		"idempotency_key": "create-sandbox", "vcpu": json.Number("1e0")}, "accepted", "")
	opArgs := map[string]any{"operation_id": op["operation_id"]}
	callMCP(t, ctx, client, "sandbox_operation_get", opArgs, "accepted", "")
	boxID := op["resource_id"].(string)
	boxArgs := map[string]any{"sandbox_id": boxID}
	box := callMCP(t, ctx, client, "sandbox_get", boxArgs, "ok", "")
	health := callMCP(t, ctx, client, "sandbox_health_check", boxArgs, "ok", "")
	if box["guest_agent_ready"] != false || box["provider_sandbox_id"] != nil || health["guest_agent_ready"] != false {
		t.Fatal("MCP accepted creation incorrectly implied Guest readiness")
	}
	worker := runFixtureWorker(ctx, server.Service)
	defer func() { worker() }()
	requireRuntimeOperation(t, server, token, op)
	box = callMCP(t, ctx, client, "sandbox_get", boxArgs, "ok", "")
	health = callMCP(t, ctx, client, "sandbox_health_check", boxArgs, "ok", "")
	rest := requestJSON(t, server, "GET", "/api/v1/sandboxes/"+boxID+"/readiness", token, "", 0, nil, 200)
	if box["state"] != "RUNNING" || box["guest_agent_ready"] != true || health["guest_agent_ready"] != rest["guest_agent_ready"] ||
		health["state"] != box["state"] || health["version"] != box["version"] {
		t.Fatal("MCP did not observe a ready Sandbox after the pinned build probe")
	}
	data := callMCP(t, ctx, client, "sandbox_list", map[string]any{"project_id": projectID}, "ok", "")
	if items := data["items"].([]any); len(items) != 1 || items[0].(map[string]any)["sandbox_id"] != boxID {
		t.Fatal("MCP sandbox list missed the persisted instance")
	}
	worker()
	worker = func() {}

	command := map[string]any{"sandbox_id": boxID, "executable": "/usr/bin/printf", "args": []string{"hello"},
		"working_dir": ".", "timeout_seconds": json.Number("4.0"), "idempotency_key": "exec", "expected_version": 0}
	callMCP(t, ctx, client, "sandbox_exec_start", command, "error", "STALE_VERSION")
	command["expected_version"] = box["version"]
	waiting := callMCP(t, ctx, client, "sandbox_exec_start", command, "accepted", "")
	wrongBox := map[string]any{"execution_id": waiting["execution_id"], "sandbox_id": "sandbox-other"}
	callMCP(t, ctx, client, "sandbox_exec_get", wrongBox, "error", "NOT_FOUND")
	wrongBox["idempotency_key"] = "bad-cancel"
	callMCP(t, ctx, client, "sandbox_exec_cancel", wrongBox, "error", "NOT_FOUND")
	result := callMCP(t, ctx, client, "sandbox_exec_cancel", map[string]any{"execution_id": waiting["execution_id"],
		"sandbox_id": boxID, "idempotency_key": "cancel-exec"}, "ok", "")
	if result["state"] != "cancelled" {
		t.Fatal("MCP did not cancel the queued Guest execution")
	}

	delete(command, "expected_version")
	command["idempotency_key"] = "run-exec"
	legacy := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.LegacyProtocol)
	command["stdin"] = "unsupported input"
	callMCP(t, ctx, legacy, "sandbox_exec", command, "error", "UNSUPPORTED_CAPABILITY")
	delete(command, "stdin")
	pending := callMCP(t, ctx, legacy, "sandbox_exec", command, "accepted", "")
	if again := callMCP(t, ctx, client, "sandbox_exec_start", command, "accepted", ""); again["execution_id"] != pending["execution_id"] || again["operation_id"] != pending["operation_id"] {
		t.Fatalf("the compatibility tool and modern execution did not share the same operation: %v", again)
	}
	rest = requestJSON(t, server, "POST", "/api/v1/sandboxes/"+boxID+"/exec", token, "run-exec", 0, map[string]any{
		"executable": "/usr/bin/printf", "args": []string{"hello"}, "working_dir": "/workspace", "timeout_seconds": 4}, http.StatusAccepted)
	if rest["resource_id"] != pending["execution_id"] || rest["operation_id"] != pending["operation_id"] {
		t.Fatalf("REST did not replay the same durable execution: %v", rest)
	}
	worker = runFixtureWorker(ctx, server.Service)
	requireRuntimeOperation(t, server, token, pending)
	get := map[string]any{"sandbox_id": boxID, "execution_id": pending["execution_id"], "max_output_bytes": json.Number("4.0")}
	exit := callMCP(t, ctx, client, "sandbox_exec_get", get, "ok", "")
	if exit["state"] != "exited" || exit["outcome"] != "nonzero_exit" || exit["operation_state"] != "succeeded" || exit["output_mode"] != "legacy" || exit["exit_code"] != float64(7) || exit["stdout"] != "hell" || exit["output_truncated"] != true {
		t.Fatal("MCP exit result lost the stored exit code or output limit")
	}
	get["output_stream"] = "stdout"
	callMCP(t, ctx, client, "sandbox_exec_get", get, "error", "UNSUPPORTED_CAPABILITY")
	delete(get, "output_stream")
	lifecycle := callMCP(t, ctx, client, "sandbox_logs_get", map[string]any{"sandbox_id": boxID, "source": "lifecycle", "limit": 1}, "ok", "")
	if len(lifecycle["items"].([]any)) != 1 || lifecycle["next_cursor"] == nil || lifecycle["items"].([]any)[0].(map[string]any)["type"] != "sandbox.create" {
		t.Fatal("Missing sandbox lifecycle transition")
	}
	next := requestJSON(t, server, "GET", "/api/v1/sandboxes/"+boxID+"/logs?source=lifecycle&cursor="+lifecycle["next_cursor"].(string), token, "", 0, nil, 200)
	if len(next["items"].([]any)) == 0 {
		t.Fatal("REST cannot continue MCP log page")
	}
	execLog := callMCP(t, ctx, client, "sandbox_logs_get", map[string]any{"sandbox_id": boxID, "source": "execution"}, "ok", "")
	if len(execLog["items"].([]any)) == 0 {
		t.Fatal("Missing execution logs")
	}
	for _, raw := range execLog["items"].([]any) {
		event := raw.(map[string]any)
		if event["type"] != "sandbox.exec" || event["message"] == "hello" {
			t.Fatal("Logs exposed Guest output or unrelated events")
		}
	}
	callMCP(t, ctx, client, "sandbox_logs_get", map[string]any{"sandbox_id": boxID, "source": "host_agent"}, "error", "UNSUPPORTED_CAPABILITY")
	callMCP(t, ctx, client, "sandbox_process_list", boxArgs, "error", "UNSUPPORTED_CAPABILITY")
	callMCP(t, ctx, client, "sandbox_metrics_get", boxArgs, "error", "UNSUPPORTED_CAPABILITY")
	future := requestJSON(t, server, "GET", "/api/v1/sandboxes/"+boxID+"/logs?source=execution&since=2099-01-01T00:00:00Z", token, "", 0, nil, 200)
	if len(future["items"].([]any)) != 0 {
		t.Fatal("Log time filter ignored")
	}
	legacyResult := callMCP(t, ctx, legacy, "sandbox_exec", command, "ok", "")
	rest = requestJSON(t, server, "GET", "/api/v1/executions/"+pending["execution_id"].(string), token, "", 0, nil, 200)
	if !reflect.DeepEqual(legacyResult, rest) {
		t.Fatalf("legacy execution did not return the persisted REST result: %v %v", legacyResult, rest)
	}
	callMCP(t, ctx, client, "sandbox_operation_get", map[string]any{"operation_id": pending["operation_id"]}, "ok", "")
	const noAuthority = "self-issued-approval"
	member, err := server.CreateUser(ctx, platform.Command{Actor: owner, Key: "member", RequestID: "req-member"}, "Member", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, memberToken, err := server.IssueKey(ctx, platform.Command{Actor: owner, Key: "member-key", RequestID: "req-key"},
		member.ID, "MCP member", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	unauthorized := connectMCP(t, ctx, mcpHTTP(server, memberToken), mcpapi.LegacyProtocol)
	for _, task := range []string{"sandbox_kill", "sandbox_destroy"} {
		callMCP(t, ctx, unauthorized, task, map[string]any{"sandbox_id": boxID,
			"approval_token": noAuthority, "idempotency_key": "foreign-" + task}, "error", "FORBIDDEN")
	}
	stop := map[string]any{"sandbox_id": boxID, "idempotency_key": "runtime-cleanup", "save_workspace": true}
	callMCP(t, ctx, legacy, "sandbox_kill", stop, "error", "UNSUPPORTED_CAPABILITY")
	delete(stop, "save_workspace")
	end := callMCP(t, ctx, legacy, "sandbox_kill", stop, "accepted", "")
	rest = requestJSON(t, server, "POST", "/api/v1/sandboxes/"+boxID+"/kill", token, "runtime-cleanup", 0, map[string]any{}, http.StatusAccepted)
	if end["operation_id"] != rest["operation_id"] {
		t.Fatalf("REST repeated the kill operation: %v %v", end, rest)
	}
	requireRuntimeOperation(t, server, token, end)
	if health := callMCP(t, ctx, legacy, "sandbox_health_check", boxArgs, "ok", ""); health["guest_agent_ready"] != false {
		t.Fatalf("termination left the Guest remotely ready: %v", health)
	}
	destroyed := callMCP(t, ctx, legacy, "sandbox_create", map[string]any{"project_id": projectID,
		"template_id": "template-1", "idempotency_key": "create-to-destroy"}, "accepted", "")
	requireRuntimeOperation(t, server, token, destroyed)
	secondID := destroyed["resource_id"].(string)
	second := "/api/v1/sandboxes/" + secondID
	rest = requestJSON(t, server, "DELETE", second, token, "destroy-sandbox", 0, map[string]any{}, http.StatusAccepted)
	destroy := callMCP(t, ctx, legacy, "sandbox_destroy", map[string]any{"sandbox_id": secondID,
		"idempotency_key": "destroy-sandbox"}, "accepted", "")
	if rest["operation_id"] != destroy["operation_id"] {
		t.Fatalf("MCP repeated the destroy operation: %v %v", rest, destroy)
	}
	requireRuntimeOperation(t, server, token, destroy)
	eventPath := "/api/v1/sandboxes/" + boxID + "/events"
	first := requestJSON(t, server, "GET", eventPath+"?limit=2", token, "", 0, nil, 200)
	eventQuery := map[string]any{"sandbox_id": boxID, "limit": 2}
	events := callMCP(t, ctx, legacy, "sandbox_events_list", eventQuery, "ok", "")
	if !reflect.DeepEqual(first, events) || len(events["items"].([]any)) != 2 || events["next_cursor"] == nil {
		t.Fatalf("REST and MCP did not produce the same paginated Sandbox events: %v %v", first, events)
	}
	eventQuery["cursor"] = events["next_cursor"]
	secondPage := callMCP(t, ctx, client, "sandbox_events_list", eventQuery, "ok", "")
	if events["items"].([]any)[1].(map[string]any)["event_id"] == secondPage["items"].([]any)[0].(map[string]any)["event_id"] {
		t.Fatal("Sandbox event pagination repeated its cursor")
	}
	eventQuery["limit"] = 200
	delete(eventQuery, "cursor")
	all := callMCP(t, ctx, client, "sandbox_events_list", eventQuery, "ok", "")
	seenTermination := false
	for _, item := range all["items"].([]any) {
		event := item.(map[string]any)
		if event["operation_id"] == destroy["operation_id"] {
			t.Fatalf("another Sandbox's operation reached the lifecycle feed: %v", event)
		}
		if event["operation_id"] == end["operation_id"] && event["type"] == "sandbox.observed" {
			seenTermination = true
		}
	}
	if !seenTermination || all["next_cursor"] != nil {
		t.Fatalf("the persisted termination observation was absent: %v", all)
	}
	callMCP(t, ctx, unauthorized, "sandbox_events_list", eventQuery, "error", "NOT_FOUND")
	eventQuery["cursor"] = "-1"
	callMCP(t, ctx, client, "sandbox_events_list", eventQuery, "error", "INVALID_ARGUMENT")
	extra := callMCP(t, ctx, legacy, "project_create", map[string]any{"name": "Archivable", "idempotency_key": "new-archive-project"}, "ok", "")
	archived := callMCP(t, ctx, client, "project_archive", map[string]any{"project_id": extra["project_id"], "expected_version": extra["version"],
		"idempotency_key": "archive-extra"}, "accepted", "")
	requireRuntimeOperation(t, server, token, archived)
	receipt := callMCP(t, ctx, legacy, "operation_get", map[string]any{"operation_id": archived["operation_id"]}, "ok", "")
	if receipt["state"] != "succeeded" || callMCP(t, ctx, legacy, "project_get", map[string]any{"project_id": extra["project_id"]}, "ok", "")["state"] != "archived" {
		t.Fatal("archive operation did not persist the archived project across sessions")
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.createCalls != 2 || fixture.execCalls != 1 || fixture.deleteCalls != 2 || len(fixture.sandboxes) != 0 {
		t.Fatal("provider did not observe one execution and one lifecycle dispatch for each Sandbox")
	}
}
