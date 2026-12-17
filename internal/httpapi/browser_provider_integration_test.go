package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
	"runisle/internal/webdriver"
)

func TestPostgresBrowserProviderProduct(t *testing.T) {
	exercisePostgresBrowserProvider(t, false)
}

func TestPostgresLiveWebDriverProduct(t *testing.T) {
	if os.Getenv("RUNISLE_TEST_GECKODRIVER") == "" || os.Getenv("RUNISLE_TEST_FIREFOX_VERSION") == "" {
		t.Skip("requires explicit local geckodriver and Firefox version")
	}
	exercisePostgresBrowserProvider(t, true)
}

func exercisePostgresBrowserProvider(t *testing.T, live bool) {
	t.Helper()
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, stop := context.WithTimeout(t.Context(), 45*time.Second)
	defer stop()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Browser provider", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Other", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "webdriver-project", 0,
		map[string]any{"name": "Remote browser suite", "project_kind": "empty"}, 201)
	projectID, base := project["project_id"].(string), project["project_revision_manifest_id"].(string)
	const suite = `{"steps":[{"action":"click","css":"button"},{"action":"assert_text","css":"output","text":"saved"}]}`
	suiteObject := object([]byte(suite))
	up := requestJSON(t, server, "POST", "/api/v1/uploads", token, "webdriver-upload", 0,
		map[string]any{"project_id": projectID, "chunks": []platform.ObjectRef{suiteObject}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+up["upload_id"].(string)+"/chunks/0", token, []byte(suite), 204).Body.Close()
	source := requestJSON(t, server, "POST", "/api/v1/projects/"+projectID+"/sync", token, "webdriver-source", 1,
		platform.SyncSource{SourceType: "directory", Name: "Tests", MountPath: "suite", BaseRevisionID: &base,
			Changes: []platform.FileChange{{Path: "webdriver.json", File: &platform.File{SHA256: suiteObject.SHA256, Size: suiteObject.Size, Mode: 0644}}}}, 201)
	revision := source["project_revision_manifest_id"].(string)
	guest := newMatrixGuest(t)
	binding := platform.RuntimeBinding{TenantID: owner.TenantID, Provider: guest, InstanceID: "webdriver-guest",
		TemplateRevisionID: "webdriver-guest-template", BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64),
		CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", FirecrackerVersion: runtime.NativeFirecrackerVersion,
			KernelDigest: "sha256:" + strings.Repeat("c", 64), RootFSDigest: "sha256:" + strings.Repeat("d", 64), GuestAgentDigest: "sha256:" + strings.Repeat("e", 64)}}
	if err := server.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	const endpointID, endpointRevision = "remote-firefox", "firefox-v1"
	targetURL, version := "https://webdriver-test.invalid", "162.0"
	var endpoint *httptest.Server
	var screenshot []byte
	var actions *browserFixtureActions
	if live {
		version = os.Getenv("RUNISLE_TEST_FIREFOX_VERSION")
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<!doctype html><title>WebDriver product</title><button onclick="document.querySelector('output').textContent='saved'">Save</button><output>pending</output>`)
		}))
		t.Cleanup(target.Close)
		targetURL = target.URL
		endpoint, actions = liveBrowserProductFixture(t, ctx, owner.TenantID)
	} else {
		endpoint, screenshot, actions = webdriverProductFixture(t, targetURL, owner.TenantID)
	}
	config := platform.BrowserProviderConfig{Driver: webdriver.Config{ID: endpointID, Revision: endpointRevision, Endpoint: endpoint.URL, CAFile: testBrowserCA(t, endpoint),
		CredentialRef: "webdriver-credential"}, TenantID: owner.TenantID, ProjectID: projectID, DisplayName: "Firefox",
		EndpointRef: "sandboxed-grid", NetworkPolicy: "private-browser-network", OwnershipProof: "approved-webdriver-target",
		Origins: []string{targetURL}, Engine: "firefox", Brand: "mozilla_firefox", BrowserVersion: version, OSFamily: "linux"}
	if err := server.ConfigureBrowserProviders([]platform.BrowserProviderConfig{config}, func(_ context.Context, ref string) (string, error) {
		if ref != "webdriver-credential" {
			return "", fmt.Errorf("unrecognized fixture credential")
		}
		return owner.TenantID, nil
	}); err != nil {
		t.Fatal(err)
	}
	stopWorker := runFixtureWorker(ctx, server.Service)
	t.Cleanup(stopWorker)
	probe := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "webdriver-guest-probe", 0,
		map[string]any{"project_id": projectID, "template_id": binding.TemplateRevisionID, "vcpu": 1, "memory_mb": 1024}, 202)
	waitMatrixOperation(t, ctx, server, token, probe)
	path := "/api/v1/sandboxes/" + probe["resource_id"].(string)
	waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "POST", path+"/image-probe", token, "webdriver-image-probe", 0, map[string]any{}, 202))
	waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "DELETE", path, token, "webdriver-probe-cleanup", 0, map[string]any{}, 202))

	providers := requestJSON(t, server, "GET", "/api/v1/browser-providers", token, "", 0, nil, 200)
	if rows := providers["items"].([]any); len(rows) != 1 || strings.Contains(fmt.Sprint(rows), endpoint.URL) {
		t.Fatalf("provider endpoint disclosure or missing registered provider: %v", rows)
	}
	if rows := requestJSON(t, server, "GET", "/api/v1/browser-providers", outside, "", 0, nil, 200)["items"].([]any); len(rows) != 0 {
		t.Fatalf("another tenant enumerated providers: %v", rows)
	}
	probeURL := "/api/v1/browser-providers/" + endpointID + "/probe"
	requestJSON(t, server, "POST", probeURL, outside, "foreign-probe", 0, nil, 404)
	measured := requestJSON(t, server, "POST", probeURL, token, "valid-probe", 0, nil, 200)
	if measured["state"] != "verified" || actions.quits.Load() != 1 {
		t.Fatalf("browser capability probe did not confirm cleanup: %v", measured)
	}

	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	foreign := connectMCP(t, ctx, mcpHTTP(server, outside), mcpapi.ModernProtocol)
	providerResource := &mcp.ReadResourceParams{URI: "microvm://browser-providers/" + endpointID}
	resource, err := client.ReadResource(ctx, providerResource)
	if err != nil || len(resource.Contents) != 1 || strings.Contains(resource.Contents[0].Text, endpoint.URL) {
		t.Fatalf("unexpected MCP browser provider response: %v", err)
	}
	_, err = foreign.ReadResource(ctx, providerResource)
	checkMCPDenied(t, err)
	target := requestJSON(t, server, "POST", "/api/v1/test-targets", token, "webdriver-target", 0, map[string]any{
		"project_id": projectID, "name": "Authorized target", "spec": map[string]any{"kind": "external_url", "base_url": targetURL,
			"network_policy_id": config.NetworkPolicy, "ownership_proof_ref": config.OwnershipProof,
			"allowed_origins": []string{targetURL}, "credential_secret_refs": []string{}}}, 201)
	newPlan := func(key string, browserVersion string) map[string]any {
		spec := map[string]any{"suite": map[string]any{"kind": "project_source", "source_id": source["source_id"],
			"project_revision_manifest_id": revision, "path": "webdriver.json"}, "target_id": target["target_id"], "expected_target_version": 1,
			"environments": []map[string]any{{"component_key": "runner", "role": "test_runner", "scope": map[string]any{"kind": "project"},
				"environment_request": map[string]any{"mode": "auto"}, "depends_on": []string{},
				"test_command": map[string]any{"executable": "/usr/bin/sha256sum", "args": []string{"/workspace/suite/webdriver.json"},
					"working_dir": "/workspace", "timeout_seconds": 15}}},
			"browser_execution": map[string]any{"location": "remote", "protocol": "webdriver", "framework": "webdriver", "provider_id": endpointID,
				"browser": map[string]any{"engine": "firefox", "brand": "mozilla_firefox", "version": browserVersion, "os": map[string]any{"family": "linux"}}},
			"matrix":            map[string]any{"axes": []any{}, "exclude": []any{}, "optional_combinations": []any{}, "max_cells": 1},
			"parallelism_limit": 1, "timeout_seconds": 60, "fail_fast": false, "test_data_isolation": map[string]any{"mode": "per_attempt_namespace"},
			"artifact_policy": map[string]any{"collect_on": "always", "kinds": []string{"environment_proof", "screenshot", "junit", "html_report", "stdout", "stderr"}, "retention_seconds": 3600, "redact_secrets": true}}
		plan := requestJSON(t, server, "POST", "/api/v1/test-plans", token, "webdriver-plan-"+key, 0,
			map[string]any{"project_id": projectID, "name": "Remote " + key, "spec": spec}, 201)
		return callMCP(t, ctx, client, "test_matrix_preview", map[string]any{"project_id": projectID, "test_plan_id": plan["test_plan_id"],
			"test_plan_revision_id": plan["test_plan_revision_id"], "project_revision_manifest_id": revision, "expected_version": 1, "idempotency_key": "preview-" + key}, "ok", "")
	}
	unmatched := newPlan("different-version", "0.0.0")
	if unmatched["required_supported"] != float64(0) {
		t.Fatalf("an unmatched browser version became executable: %v", unmatched)
	}
	start := func(key string, preview map[string]any) string {
		result := requestJSON(t, server, "POST", "/api/v1/test-runs", token, key, 1, map[string]any{"project_id": projectID,
			"preview_id": preview["preview_id"], "expected_preview_sha256": preview["preview_sha256"], "execution_policy": "require_all_supported"}, 200)
		return result["test_run_id"].(string)
	}
	finish := func(id string) map[string]any {
		var run map[string]any
		waitMatrixCondition(t, ctx, func() bool {
			run = requestJSON(t, server, "GET", "/api/v1/test-runs/"+id+"?project_id="+projectID, token, "", 0, nil, 200)
			return run["state"] == "completed" || run["state"] == "cancelled" || run["state"] == "failed" || run["state"] == "blocked"
		})
		return run
	}
	preview := newPlan("supported", version)
	if preview["required_supported"] != float64(1) {
		t.Fatalf("remote browser preview failed: %v", preview)
	}
	runID := start("webdriver-start", preview)
	run := finish(runID)
	if run["outcome"] != "all_passed" || actions.clicks.Load() != 1 || actions.quits.Load() != 2 {
		t.Fatalf("remote suite did not complete with a genuine cleanup receipt: %v", run)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	var state string
	if err := db.QueryRow(ctx, `SELECT state FROM test_webdriver_sessions WHERE run_id=$1`, runID).Scan(&state); err != nil || state != "closed" {
		t.Fatalf("remote browser cleanup was not persisted: %s %v", state, err)
	}
	artifacts := requestJSON(t, server, "GET", "/api/v1/test-runs/"+runID+"/artifacts?project_id="+projectID, token, "", 0, nil, 200)
	var screenshotID string
	var logsUnavailable bool
	reports := make(map[string]bool)
	for _, raw := range artifacts["items"].([]any) {
		artifact := raw.(map[string]any)
		if artifact["kind"] == "junit" || artifact["kind"] == "html_report" {
			reports[artifact["kind"].(string)] = true
		}
		kind := artifact["kind"].(string)
		if kind == "stdout" || kind == "stderr" || kind == "environment_proof" {
			path := "/api/v1/test-runs/" + runID + "/artifacts/" + artifact["artifact_id"].(string)
			response := rawRequest(t, server, "GET", path, token, nil, 200)
			body, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil || object(body).SHA256 != artifact["sha256"] || bytes.Contains(body, []byte("synthetic-hidden")) {
				t.Fatal("WebDriver logs were not safe to publish")
			}
			if kind == "environment_proof" {
				logsUnavailable = logsUnavailable || bytes.Contains(body, []byte("WEBDRIVER_LOGS_UNAVAILABLE")) || bytes.Contains(body, []byte("NO_BROWSER_OUTPUT"))
			} else {
				reports[kind] = true
				if !live && ((kind == "stdout" && !bytes.Contains(body, []byte("browser output observed"))) || (kind == "stderr" && !bytes.Contains(body, []byte("[REDACTED]")))) {
					t.Fatal("the observed browser logs were not retained")
				}
				rawRequest(t, server, "GET", path, outside, nil, 404).Body.Close()
			}
		}
		if artifact["kind"] == "screenshot" {
			path := "/api/v1/test-runs/" + runID + "/artifacts/" + artifact["artifact_id"].(string)
			authorizedFile := rawRequest(t, server, "GET", path, token, nil, 200)
			download, err := io.ReadAll(authorizedFile.Body)
			authorizedFile.Body.Close()
			if err != nil || artifact["sha256"] != object(download).SHA256 || !live && artifact["sha256"] != object(screenshot).SHA256 {
				t.Fatal("the product did not preserve the verified screenshot bytes")
			}
			if parsed, err := png.Decode(bytes.NewReader(download)); err != nil || parsed.Bounds().Empty() {
				t.Fatalf("no valid screenshot was persisted: %v", err)
			}
			rawRequest(t, server, "GET", path, outside, nil, 404).Body.Close()
			screenshotID = artifact["artifact_id"].(string)
			t.Logf("browser_version=%s screenshot_bytes=%d sha256=%s", version, len(download), artifact["sha256"])
		}
	}
	if !live && (!reports["stdout"] || !reports["stderr"]) || live && !logsUnavailable && !reports["stdout"] && !reports["stderr"] {
		t.Fatal("missing WebDriver logs and availability evidence")
	}
	t.Logf("webdriver console observed=%v unavailable=%v", reports["stdout"] || reports["stderr"], logsUnavailable)
	if screenshotID == "" || !reports["junit"] || !reports["html_report"] {
		t.Fatal("the WebDriver run did not retain the requested screenshot and reports")
	}
	t.Logf("run=%s screenshot=%s provider_session=closed", runID, screenshotID)
	if live {
		return
	}

	slow := newPlan("cancel", "162.0")
	actions.blockClick.Store(true)
	cancelID := start("webdriver-cancel-run", slow)
	select {
	case <-actions.clickEntered:
	case <-ctx.Done():
		t.Fatal("The browser did not reach the cancellable command.")
	}
	current := requestJSON(t, server, "GET", "/api/v1/test-runs/"+cancelID+"?project_id="+projectID, token, "", 0, nil, 200)
	requestJSON(t, server, "POST", "/api/v1/test-runs/"+cancelID+"/cancel", token, "webdriver-cancel", int(current["version"].(float64)),
		map[string]any{"project_id": projectID}, 200)
	if finished := finish(cancelID); finished["outcome"] != "cancelled" || actions.quits.Load() != 3 {
		t.Fatalf("cancellation did not settle the remote session: %v", finished)
	}
	if err := db.QueryRow(ctx, `SELECT state FROM test_webdriver_sessions WHERE run_id=$1`, cancelID).Scan(&state); err != nil || state != "closed" {
		t.Fatalf("remote browser cancellation was not persisted: %s %v", state, err)
	}
	t.Logf("cancellation run=%s provider_session=closed", cancelID)

	actions.blockClick.Store(false)
	actions.failText.Store(true)
	limit := time.Now().UTC().Add(3 * time.Minute).Format(time.RFC3339Nano)
	if _, err := db.Exec(ctx, `UPDATE browser_provider_probes SET result=jsonb_set(result,'{expires_at}',to_jsonb($2::text)) WHERE tenant_id=$1`, owner.TenantID, limit); err != nil {
		t.Fatal(err)
	}
	short := newPlan("short-browser-probe", "162.0")
	failed := finish(start("fail-limited", short))
	if failed["outcome"] != "failed" || short["expires_at"] != limit {
		t.Fatal("failed browser run was not tied to a short probe")
	}
	derived := requestJSON(t, server, "POST", "/api/v1/test-runs/"+failed["test_run_id"].(string)+"/retry-previews",
		token, "retry-limited", int(failed["version"].(float64)), nil, 201)["preview"].(schema)
	if derived["expires_at"] != limit {
		t.Fatal("retry preview outlived the original browser probe")
	}
	actions.failText.Store(false)
	if completed := finish(start("retry-limited-run", derived)); completed["outcome"] != "all_passed" {
		t.Fatal("bounded retry digest did not permit execution")
	}
	t.Log("failed WebDriver retry was capped by the original browser probe and executed with its updated preview digest")
	verifyExpiryDuringQuotaLock(t, ctx, server, db, token, owner.TenantID, projectID, newPlan)
	if replay := requestJSON(t, server, "POST", "/api/v1/test-runs", token, "retry-limited-run", 1, schema{
		"project_id": projectID, "preview_id": derived["preview_id"], "expected_preview_sha256": derived["preview_sha256"], "execution_policy": "require_all_supported"}, 200); replay["test_run_id"] == nil {
		t.Fatal("accepted run replay failed after the probe changed")
	}

	endpoint.Close()
	unavailable := requestJSON(t, server, "POST", probeURL, token, "unavailable-probe", 0, nil, 200)
	if unavailable["state"] != "unavailable" || unavailable["reason"] != "TRANSPORT_UNCERTAIN" {
		t.Fatalf("unreachable provider did not return a diagnostic: %v", unavailable)
	}
	if unmatched := newPlan("provider-down", "162.0"); unmatched["required_supported"] != float64(0) {
		t.Fatalf("unreachable provider became executable: %v", unmatched)
	}
}

func liveBrowserProductFixture(t *testing.T, ctx context.Context, credential string) (*httptest.Server, *browserFixtureActions) {
	t.Helper()
	reservation, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := reservation.Addr().String()
	reservation.Close()
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	process := exec.CommandContext(ctx, os.Getenv("RUNISLE_TEST_GECKODRIVER"), "--host", host, "--port", port)
	process.Env = append(os.Environ(), "MOZ_HEADLESS=1")
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = process.Process.Kill()
		_ = process.Wait()
	})
	origin := &url.URL{Scheme: "http", Host: address}
	transport := &http.Client{Timeout: 200 * time.Millisecond}
	waitMatrixCondition(t, ctx, func() bool {
		reply, err := transport.Get(origin.String() + "/status")
		if err != nil {
			return false
		}
		reply.Body.Close()
		return reply.StatusCode == http.StatusOK
	})
	proxy := &httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) {
		req.SetURL(origin)
		req.Out.Header.Del("Authorization")
	}}
	actions := &browserFixtureActions{}
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+credential {
			w.WriteHeader(401)
			return
		}
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/click") {
			actions.clicks.Add(1)
		}
		if r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/session/") {
			actions.quits.Add(1)
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(endpoint.Close)
	return endpoint, actions
}

func testBrowserCA(t *testing.T, endpoint *httptest.Server) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "provider-ca.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: endpoint.Certificate().Raw})
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

type browserFixtureActions struct {
	opens, quits, clicks atomic.Int32
	blockClick, failText atomic.Bool
	clickEntered         chan struct{}
}

func webdriverProductFixture(t *testing.T, target, credential string) (*httptest.Server, []byte, *browserFixtureActions) {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 14, 12))); err != nil {
		t.Fatal(err)
	}
	actions := &browserFixtureActions{clickEntered: make(chan struct{}, 1)}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+credential {
			w.WriteHeader(401)
			return
		}
		var value any
		switch r.Method + " " + r.URL.Path {
		case "GET /status":
			value = map[string]bool{"ready": true}
		case "POST /session":
			actions.opens.Add(1)
			value = map[string]any{"sessionId": "browser-session", "capabilities": map[string]string{
				"browserName": "firefox", "browserVersion": "162.0", "platformName": "linux", "moz:platformVersion": "7.0.0-42-generic"}}
		case "POST /session/browser-session/url":
			var input map[string]string
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input["url"] != target {
				t.Error("unexpected target navigation")
			}
		case "GET /session/browser-session/url":
			value = target
		case "POST /session/browser-session/element":
			value = map[string]string{"element-6066-11e4-a52e-4f735466cecf": "fixture-element"}
		case "POST /session/browser-session/element/fixture-element/click":
			actions.clicks.Add(1)
			if actions.blockClick.Load() {
				_, _ = io.Copy(io.Discard, r.Body)
				actions.clickEntered <- struct{}{}
				select {
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
				return
			}
		case "GET /session/browser-session/element/fixture-element/text":
			value = "saved"
			if actions.failText.Load() {
				value = "not-saved"
			}
		case "GET /session/browser-session/se/log/types":
			value = []string{"browser", "driver"}
		case "POST /session/browser-session/se/log":
			var input map[string]string
			if json.NewDecoder(r.Body).Decode(&input) != nil || input["type"] != "browser" {
				t.Error("requested logs outside browser scope")
			}
			value = []map[string]string{{"level": "INFO", "message": "browser output observed"}, {"level": "SEVERE", "message": "Cookie: public=one; private=synthetic-hidden"}}
		case "GET /session/browser-session/screenshot":
			value = base64.StdEncoding.EncodeToString(data.Bytes())
		case "DELETE /session/browser-session":
			actions.quits.Add(1)
		default:
			t.Errorf("unexpected WebDriver command %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"value": value})
	}))
	t.Cleanup(server.Close)
	return server, data.Bytes(), actions
}
