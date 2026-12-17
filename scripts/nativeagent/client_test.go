//go:build linux && amd64

package nativeagent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"runisle/contracts"
	"runisle/internal/httpapi"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

const (
	instance = "agent-test-host"
	template = "agent-test-git"
	origin   = "https://agent.example.invalid"
	memory   = 256
)

type row = map[string]any
type client struct {
	*testing.T
	ctx                                   context.Context
	server                                *httptest.Server
	mcp                                   *mcp.ClientSession
	tenant, user, token, outsider, digest string
}
type auth struct{ token string }

func (a auth) RoundTrip(request *http.Request) (*http.Response, error) {
	req := request.Clone(request.Context())
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Origin", origin)
	return http.DefaultTransport.RoundTrip(req)
}

func start(t *testing.T) *client {
	t.Helper()
	if os.Getenv("RUNISLE_AGENT_GIT_KVM") != "1" {
		t.Skip("requires scripts/test-native-agent-git.sh and a dedicated Native Host")
	}
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if os.Geteuid() == 0 || !regexp.MustCompile(`^postgres://runisle_agent:[0-9a-f]{48}@127\.0\.0\.1:[0-9]{1,5}/runisle_agent\?sslmode=disable$`).MatchString(dsn) {
		t.Fatal("expected dedicated loopback fixture and non-root client")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 165*time.Second)
	t.Cleanup(cancel)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := platform.Open(ctx, dsn, logger)
	if err != nil {
		t.Fatal("database unavailable")
	}
	t.Cleanup(svc.Close)
	if err := svc.Migrate(ctx); err != nil {
		t.Fatal("database migrations failed")
	}
	if err := svc.ConfigureObjects(filepath.Join(t.TempDir(), "objects")); err != nil {
		t.Fatal(err)
	}
	owner, token, err := svc.Bootstrap(ctx, platform.NewID("tenant"), "Parallel agents", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := svc.Bootstrap(ctx, platform.NewID("tenant"), "Isolated", "Outside")
	if err != nil {
		t.Fatal(err)
	}
	native, info, err := runtime.NewNativeClient(ctx, os.Getenv("RUNISLE_NATIVE_SOCKET"))
	if err != nil {
		t.Fatal(err)
	}
	artifact := platform.PinnedEnvironmentArtifact{
		Kind: "firecracker", KernelDigest: "sha256:" + info.KernelSHA256, RootFSDigest: "sha256:" + info.RootFSSHA256,
		GuestAgentDigest: "sha256:" + os.Getenv("RUNISLE_NATIVE_GUEST_AGENT_SHA256"), FirecrackerVersion: runtime.NativeFirecrackerVersion}
	if err := svc.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, TemplateRevisionID: template, InstanceID: instance, BuildRef: info.BuildRef, BuildMarkerSHA256: info.MarkerSHA256, Provider: native, CatalogArtifact: artifact}); err != nil {
		t.Fatal(err)
	}
	endpoint, err := mcpapi.HTTP(svc, reg, logger, origin)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", endpoint)
	mux.Handle("/", httpapi.New(svc, reg, logger))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	worker, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { svc.RunWorker(worker) })
	}
	t.Cleanup(func() { stop(); wg.Wait() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "agent-test", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true, HTTPClient: &http.Client{Transport: auth{token}}}, &mcp.ClientSessionOptions{ProtocolVersion: mcpapi.ModernProtocol})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return &client{t, ctx, server, session, owner.TenantID, owner.UserID, token, outside, artifact.RootFSDigest}
}

func (c *client) tool(name string, body row, want string) row {
	c.Helper()
	result, err := c.mcp.CallTool(c.ctx, &mcp.CallToolParams{Name: name, Arguments: body})
	if err != nil {
		c.Fatalf("MCP %s unavailable", name)
	}
	data, err := json.Marshal(result.StructuredContent)
	var envelope row
	if err != nil || json.Unmarshal(data, &envelope) != nil || result.IsError || envelope["status"] != want {
		problem, _ := envelope["error"].(row)
		c.Fatalf("MCP %s returned %v %v", name, envelope["status"], problem["code"])
	}
	return envelope["data"].(row)
}

func (c *client) send(method, path string, body any, status int, version ...int) row {
	c.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		c.Fatal(err)
	}
	if body == nil {
		data = nil
	}
	req, err := http.NewRequestWithContext(c.ctx, method, c.server.URL+"/api/v1"+path, bytes.NewReader(data))
	if err != nil {
		c.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if len(version) == 1 {
		req.Header.Set("If-Match", strconv.Quote(strconv.Itoa(version[0])))
	}
	if method != "GET" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", platform.NewID("request"))
	}
	resp, err := c.server.Client().Do(req)
	if err != nil {
		c.Fatalf("%s request failed", method)
	}
	defer resp.Body.Close()
	var out row
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&out); err != nil {
		c.Fatal(err)
	}
	if resp.StatusCode != status {
		c.Fatalf("%s %s returned %d %v, want %d", method, path, resp.StatusCode, out["code"], status)
	}
	return out
}
func (c *client) get(path string) row { c.Helper(); return c.send("GET", path, nil, 200) }
func (c *client) wait(op row) {
	c.Helper()
	for {
		got := c.get("/operations/" + op["operation_id"].(string))
		switch got["state"] {
		case "succeeded":
			return
		case "failed", "cancelled":
			c.Fatalf("operation %v ended %v %v", got["kind"], got["state"], got["error_code"])
		}
		select {
		case <-c.ctx.Done():
			c.Fatal(c.ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}
func (c *client) capacity(count float64) {
	c.Helper()
	h := c.send("POST", "/hosts/"+instance+"/probe", row{}, 200)
	if h["reserved_guests"] != count || h["capacity"].(row)["active_guests"] != count {
		c.Fatalf("host registrations and live guests differ from %g", count)
	}
}
