package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

const matrixPolicy = "test-native-loopback"

const matrixApp = `
const http = require('node:http');
http.createServer((request, response) => {
  if (request.url === '/health') return response.end('ok');
  response.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
  response.end('<!doctype html><title>Matrix fixture</title><button onclick="document.querySelector(\'output\').textContent=\'saved\'">Save</button><output>pending</output>');
}).listen(Number(process.env.PORT), process.env.HOST);
`
const matrixPass = `module.exports = async ({ page, assert }) => {
  assert.equal(await page.locator('output').textContent(), 'pending');
  await page.getByRole('button', { name: 'Save' }).click({ timeout: 5000 });
  assert.equal(await page.locator('output').textContent(), 'saved');
};`
const matrixFail = `module.exports = async ({ page, assert }) => {
  await page.getByRole('button', { name: 'Save' }).click({ timeout: 5000 });
  assert.equal(await page.locator('output').textContent(), 'not saved');
};`

var matrixBrowsers = []struct{ engine, brand, version string }{
	{"chromium", "chromium", "151.0.7922.34"}, {"firefox", "playwright_firefox", "153.0"}, {"webkit", "playwright_webkit", "26.5"},
}

type matrixNativeGuest interface {
	runtime.Provider
	runtime.WorkspaceImporter
	runtime.GuestFiles
}

type matrixHold struct {
	created chan runtime.Instance
	failure chan error
	release chan struct{}
}

type matrixCleanupHold struct {
	started chan struct{}
	release chan struct{}
	failure bool
}

type matrixProvider struct {
	matrixNativeGuest
	hold        atomic.Pointer[matrixHold]
	cleanupHold atomic.Pointer[matrixCleanupHold]
	failNext    atomic.Bool
}

func (p *matrixProvider) Create(ctx context.Context, req runtime.CreateRequest) (runtime.Instance, error) {
	instance, err := p.matrixNativeGuest.Create(ctx, req)
	if hold := p.hold.Swap(nil); hold != nil {
		if err != nil {
			hold.failure <- err
			return instance, err
		}
		hold.created <- instance
		select {
		case <-hold.release:
		case <-ctx.Done():
			return runtime.Instance{}, ctx.Err()
		}
	}
	return instance, err
}

func (p *matrixProvider) Exec(ctx context.Context, ref runtime.Ref, cmd runtime.Command) (runtime.Exit, error) {
	if len(cmd.Args) == 2 && cmd.Args[0] == "/opt/runisle-browser/run.cjs" && p.failNext.Swap(false) {
		return runtime.Exit{Code: 2}, nil
	}
	return p.matrixNativeGuest.Exec(ctx, ref, cmd)
}

func (p *matrixProvider) Kill(ctx context.Context, ref runtime.Ref) error {
	if hold := p.cleanupHold.Swap(nil); hold != nil {
		close(hold.started)
		select {
		case <-hold.release:
		case <-ctx.Done():
			return ctx.Err()
		}
		if hold.failure {
			return &runtime.Error{Code: "PROVIDER_FORBIDDEN", Message: "The fixture Host cannot confirm termination.", Status: 403}
		}
	}
	return p.matrixNativeGuest.Kill(ctx, ref)
}

func prepareNativeMatrixSource(t *testing.T, server *testServer, token string) (string, string, string) {
	return prepareNativeFixtureSource(t, server, token,
		[]string{"app.cjs", "passing.cjs", "failing.cjs"}, []string{matrixApp, matrixPass, matrixFail})
}

func prepareNativeFixtureSource(t *testing.T, server *testServer, token string, paths, files []string) (string, string, string) {
	t.Helper()
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "matrix-project", 0,
		map[string]any{"name": "Isolated browser matrix", "project_kind": "empty"}, 201)
	pid := project["project_id"].(string)
	base := project["project_revision_manifest_id"].(string)
	var refs []platform.ObjectRef
	var changes []platform.FileChange
	for i, data := range files {
		ref := object([]byte(data))
		refs = append(refs, ref)
		changes = append(changes, platform.FileChange{Path: paths[i], File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}})
	}
	up := requestJSON(t, server, "POST", "/api/v1/uploads", token, "matrix-bytes", 0, map[string]any{"project_id": pid, "chunks": refs}, 201)
	for i, data := range files {
		rawRequest(t, server, "PUT", fmt.Sprintf("/api/v1/uploads/%s/chunks/%d", up["upload_id"], i), token, []byte(data), 204).Body.Close()
	}
	source := requestJSON(t, server, "POST", "/api/v1/projects/"+pid+"/sync", token, "matrix-source", 1,
		platform.SyncSource{SourceType: "directory", Name: "Matrix fixtures", MountPath: "suite", BaseRevisionID: &base, Changes: changes}, 201)
	return pid, source["source_id"].(string), source["project_revision_manifest_id"].(string)
}

func waitMatrixCondition(t *testing.T, ctx context.Context, check func() bool) {
	t.Helper()
	for !check() {
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for TestRun fixture: %v", ctx.Err())
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func waitMatrixOperation(t *testing.T, ctx context.Context, server *testServer, token string, op map[string]any) {
	t.Helper()
	waitMatrixCondition(t, ctx, func() bool {
		status := requestJSON(t, server, "GET", "/api/v1/operations/"+op["operation_id"].(string), token, "", 0, nil, 200)
		if status["state"] == "failed" || status["state"] == "cancelled" {
			t.Fatalf("Native matrix operation %v ended in %v (%v)", op["operation_id"], status["state"], status["error_code"])
		}
		return status["state"] == "succeeded"
	})
}

func exerciseNativeMatrix(t *testing.T, ctx context.Context, dsn string, binding platform.RuntimeBinding, guest matrixNativeGuest) {
	t.Helper()
	runNativeMatrix(t, ctx, dsn, binding, guest, nil)
}

func runNativeMatrix(t *testing.T, ctx context.Context, dsn string, binding platform.RuntimeBinding, guest matrixNativeGuest, recovery *matrixRecovery) {
	t.Helper()
	var server *testServer
	var owner platform.Actor
	var token string
	var err error
	if recovery == nil {
		server, _ = startMCPTest(t, ctx, dsn)
		owner, token, err = server.Bootstrap(ctx, platform.NewID("tenant"), "Browser matrix", "Owner")
	} else {
		server, _ = startMCPObjectTest(t, ctx, dsn, "/var/lib/runisle/objects")
		token = recovery.Token
		owner, err = server.Authenticate(ctx, token)
		if err != nil || owner.TenantID != "business-restore" || owner.Role != "admin" {
			t.Fatal("dedicated deployment test administrator required")
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Unrelated matrix", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	provider := &matrixProvider{matrixNativeGuest: guest}
	binding.TenantID, binding.Provider, binding.NativePlaywrightPolicy = owner.TenantID, provider, matrixPolicy
	var host *matrixHostFixture
	if fixture, ok := guest.(*matrixGuestFixture); ok {
		host = &matrixHostFixture{matrixProvider: provider, fixture: fixture}
		host.slots.Store(4)
		binding.Provider = host
	}
	if err := server.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	t.Cleanup(stop)
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	legacyClient := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.LegacyProtocol)
	outsideClient := connectMCP(t, ctx, mcpHTTP(server, outside), mcpapi.ModernProtocol)
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close(context.Background()) })
	project, source, revision := prepareNativeMatrixSource(t, server, token)
	t.Logf("fixed_project_revision=%s", revision)
	probeVM := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "matrix-probe-sandbox", 0,
		map[string]any{"project_id": project, "template_id": binding.TemplateRevisionID, "vcpu": 1, "memory_mb": 1024}, 202)
	waitMatrixOperation(t, ctx, server, token, probeVM)
	probePath := "/api/v1/sandboxes/" + probeVM["resource_id"].(string)
	probe := requestJSON(t, server, "POST", probePath+"/image-probe", token, "matrix-image-probe", 0, map[string]any{}, 202)
	waitMatrixOperation(t, ctx, server, token, probe)
	killProbe := requestJSON(t, server, "DELETE", probePath, token, "matrix-probe-cleanup", 0, map[string]any{}, 202)
	waitMatrixOperation(t, ctx, server, token, killProbe)

	targetSpec := map[string]any{"kind": "sandbox_service", "allowed_origins": []string{"http://127.0.0.1:3197"},
		"network_policy_id": matrixPolicy, "credential_secret_refs": []string{}, "health_path": "/health", "service_component_key": "runner"}
	target := requestJSON(t, server, "POST", "/api/v1/test-targets", token, "matrix-target", 0,
		map[string]any{"project_id": project, "name": "Guest application", "spec": targetSpec}, 201)
	targetID := target["target_id"].(string)
	createPreview := func(key, suite string, engines int, retry ...map[string]any) (map[string]any, map[string]any) {
		t.Helper()
		values := make([]map[string]any, engines)
		for i, browser := range matrixBrowsers[:engines] {
			values[i] = map[string]any{"value_id": browser.engine, "component_key": "runner", "kind": "browser", "browser": map[string]any{
				"engine": browser.engine, "brand": browser.brand, "version": browser.version, "os": map[string]any{"family": "linux", "architecture": "amd64"}}}
		}
		command := func(args ...string) map[string]any {
			return map[string]any{"executable": "/usr/bin/node", "args": args, "working_dir": "/workspace", "timeout_seconds": 40}
		}
		spec := map[string]any{
			"suite":     map[string]any{"kind": "project_source", "source_id": source, "project_revision_manifest_id": revision, "path": "."},
			"target_id": targetID, "expected_target_version": 1, "parallelism_limit": 1, "timeout_seconds": 210, "fail_fast": false,
			"environments": []map[string]any{{"component_key": "runner", "role": "test_runner", "scope": map[string]any{"kind": "project"},
				"environment_request": map[string]any{"mode": "auto"}, "depends_on": []string{}, "expose_ports": []int{3197},
				"start_command": command("/workspace/suite/app.cjs"), "test_command": command("/opt/runisle-browser/run.cjs", "/workspace/suite/"+suite)}},
			"browser_execution":   map[string]any{"location": "local", "framework": "playwright", "protocol": "playwright", "browser": values[0]["browser"]},
			"matrix":              map[string]any{"axes": []map[string]any{{"axis_id": "engine", "values": values}}, "exclude": []any{}, "optional_combinations": []any{}, "max_cells": engines},
			"test_data_isolation": map[string]any{"mode": "per_attempt_namespace"},
			"artifact_policy":     map[string]any{"collect_on": "always", "kinds": []string{"environment_proof", "screenshot"}, "retention_seconds": 3600, "redact_secrets": true},
		}
		if key == "partial" {
			spec["fail_fast"] = true
		}
		if key == "retry" || key == "capacity" {
			spec["parallelism_limit"] = 2
		}
		if len(retry) > 0 {
			spec["retry_policy"] = retry[0]
		}
		if key == "report-failure" || key == "report-passing" {
			kinds := []string{"junit", "html_report", "coverage"}
			if os.Getenv("RUNISLE_REPORT_UI") == "1" {
				kinds = append(kinds, "stdout", "trace")
			}
			spec["artifact_policy"] = map[string]any{"collect_on": "failure", "kinds": kinds,
				"retention_seconds": 3600, "redact_secrets": true}
		}
		plan := requestJSON(t, server, "POST", "/api/v1/test-plans", token, "matrix-plan-"+key, 0,
			map[string]any{"project_id": project, "name": "Matrix " + key, "spec": spec}, 201)
		preview := callMCP(t, ctx, client, "test_matrix_preview", map[string]any{"project_id": project, "test_plan_id": plan["test_plan_id"],
			"test_plan_revision_id": plan["test_plan_revision_id"], "project_revision_manifest_id": revision, "expected_version": 1, "idempotency_key": key}, "ok", "")
		if preview["required_supported"] != float64(engines) {
			t.Fatalf("fixed preview did not prove all %d supported engines: %v", engines, preview["cells"])
		}
		return plan, map[string]any{"project_id": project, "preview_id": preview["preview_id"], "expected_preview_sha256": preview["preview_sha256"],
			"execution_policy": "require_all_supported"}
	}
	const runs = "/api/v1/test-runs"
	start := func(key string, input map[string]any) string {
		t.Helper()
		run := requestJSON(t, server, "POST", runs, token, "matrix-start-"+key, 1, input, 200)
		if run["state"] != "queued" {
			t.Fatalf("expected queued execution: %v", run)
		}
		return run["test_run_id"].(string)
	}
	get := func(run string) map[string]any {
		return requestJSON(t, server, "GET", runs+"/"+run+"?project_id="+project, token, "", 0, nil, 200)
	}
	finished := func(runID, outcome string) map[string]any {
		t.Helper()
		var run map[string]any
		waitMatrixCondition(t, ctx, func() bool {
			run = get(runID)
			switch run["state"] {
			case "completed", "failed", "cancelled", "blocked":
				return true
			}
			return false
		})
		if run["outcome"] != outcome {
			t.Fatalf("run %s outcome=%v wanted=%s jobs=%v", runID, run["outcome"], outcome, run["jobs"])
		}
		queried := callMCP(t, ctx, client, "test_run_get", map[string]any{"project_id": project, "test_run_id": runID}, "ok", "")
		if queried["outcome"] != outcome {
			t.Fatal("MCP disagrees with the REST run projection")
		}
		return run
	}

	if host != nil && recovery == nil {
		_, rolling := createPreview("capacity", "passing.cjs", 2)
		host.assertMatrixAdmission(t, ctx, server, db, owner, token, project, binding.InstanceID, rolling)
	}
	_, input := createPreview("pass", "passing.cjs", len(matrixBrowsers))
	id := start("pass", input)
	if replay := requestJSON(t, server, "POST", runs, token, "matrix-start-replay", 1, input, 200); replay["test_run_id"] != id {
		t.Fatal("same preview started a second TestRun")
	}
	passed := finished(id, "all_passed")
	if legacy := callMCP(t, ctx, legacyClient, "test_run_get", map[string]any{"project_id": project, "test_run_id": id}, "ok", ""); legacy["outcome"] != "all_passed" {
		t.Fatal("legacy MCP disagrees with the complete TestRun")
	}
	engines, workspaces := map[string]bool{}, map[string]bool{}
	for _, raw := range passed["jobs"].([]any) {
		job := raw.(map[string]any)
		attempts := job["attempts"].([]any)
		if job["state"] != "passed" || len(attempts) != 1 {
			t.Fatalf("invalid successful cell: %v", job)
		}
		attempt := attempts[0].(map[string]any)
		browser := attempt["observed_browsers"].([]any)[0].(map[string]any)
		workspace := attempt["component_workspaces"].([]any)[0].(map[string]any)["workspace_id"].(string)
		if workspaces[workspace] || len(attempt["checkpoint_ids"].([]any)) != 1 || len(attempt["execution_ids"].([]any)) != 1 ||
			len(attempt["artifact_ids"].([]any)) != 3 || attempt["cleanup"].(map[string]any)["state"] != "completed" ||
			attempt["coverage"].(map[string]any)["complete"] != true {
			t.Fatalf("missing isolated workspace, receipt or evidence: %v", attempt)
		}
		engines[browser["engine"].(string)] = true
		workspaces[workspace] = true
		t.Logf("run=%s engine=%s version=%s workspace=%s cleanup=completed", id, browser["engine"], browser["version"], workspace)
	}
	if len(engines) != len(matrixBrowsers) {
		t.Fatalf("expected three browser observations, got %v", engines)
	}
	verifyMatrixArtifacts(t, ctx, server, client, outsideClient, db, token, outside, project, id)
	if recovery != nil {
		recovery.Project, recovery.Run = project, id
		// verifyMatrixArtifacts expires one screenshot and verifies the 404.
		rows, err := db.Query(ctx, `SELECT id,expires_at>clock_timestamp() FROM test_artifacts
			WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND result->>'kind'='screenshot'
			ORDER BY id`, owner.TenantID, project, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var retained bool
			if err := rows.Scan(&id, &retained); err != nil {
				t.Fatal(err)
			}
			if retained {
				recovery.Retained = append(recovery.Retained, id)
			} else {
				recovery.Expired = id
			}
		}
		if rows.Err() != nil || len(recovery.Retained) != 2 || recovery.Expired == "" {
			t.Fatal("incomplete artifact retention evidence")
		}
		return
	}
	firstJob := passed["jobs"].([]any)[0].(map[string]any)
	verifyMatrixWorkspaceScope(t, ctx, server, db, owner, token, outside, project, id, firstJob["attempts"].([]any)[0].(map[string]any))

	t.Log("scenario=assertion_failure")
	_, negative := createPreview("negative", "failing.cjs", 1)
	negativeID := start("negative", negative)
	t.Logf("assertion_failure_run=%s", negativeID)
	failed := finished(negativeID, "failed")
	failureJob := failed["jobs"].([]any)[0].(map[string]any)
	if failureJob["error_code"] != "ASSERTION_FAILED" || len(failureJob["artifact_ids"].([]any)) != 3 {
		t.Fatalf("assertion failure lost its exit or artifacts: %v", failureJob)
	}

	if os.Getenv("RUNISLE_TEST_MCP_MATRIX") == "1" {
		verifyMCPFailureReplay(t, ctx, server, token, project, negativeID, "failed", finished)
	}
	if fixture, ok := guest.(*matrixGuestFixture); ok {
		// PE-037. Real queue and summary, synthetic browser result.
		_, partial := createPreview("partial", "passing.cjs", len(matrixBrowsers))
		fixture.failFirefox.Store(true)
		partialID := start("partial", partial)
		mixed := finished(partialID, "failed")
		if mixed["coverage_complete"] != false || fixture.failFirefox.Load() {
			t.Fatal("partial browser matrix was marked complete, or did not execute Firefox")
		}
		pinned := requestJSON(t, server, "GET", runs+"/"+partialID+"/preview", token, "", 0, nil, 200)["preview"].(map[string]any)
		verifyPartialMatrix(t, pinned, mixed)
		for _, reader := range []*mcp.ClientSession{client, legacyClient} {
			observed := callMCP(t, ctx, reader, "test_run_get", map[string]any{"project_id": project, "test_run_id": partialID}, "ok", "")
			verifyPartialMatrix(t, pinned, observed)
		}
		evidenceLimit := time.Now().UTC().Add(3 * time.Minute).Truncate(time.Microsecond)
		if _, err := db.Exec(ctx, `UPDATE environment_image_probes SET expires_at=$2 WHERE tenant_id=$1`, owner.TenantID, evidenceLimit); err != nil {
			t.Fatal(err)
		}
		assertRetryMatrix(t, ctx, server, client, outsideClient, provider, token, outside, project, createPreview, start, finished)
		assertAutomaticMatrixRetry(t, ctx, server, db, fixture, provider, token, project, createPreview, start, get, finished)
		_, reportFailure := createPreview("report-failure", "failing.cjs", 1)
		reportRun := finished(start("report-failure", reportFailure), "failed")
		assertMatrixReports(t, ctx, server, client, outsideClient, db, token, outside, project, reportRun)
		_, reportPassing := createPreview("report-passing", "passing.cjs", 1)
		noReport := finished(start("report-passing", reportPassing), "all_passed")
		page := requestJSON(t, server, "GET", runs+"/"+noReport["test_run_id"].(string)+"/artifacts?project_id="+project, token, "", 0, nil, 200)
		for _, raw := range page["items"].([]any) {
			if raw.(map[string]any)["kind"] != "environment_proof" {
				t.Fatalf("failure-only policy yielded an unnecessary report: %v", raw)
			}
		}
	}

	t.Log("scenario=cancel_during_create")
	_, cancelInput := createPreview("cancel", "passing.cjs", 1)
	hold := &matrixHold{created: make(chan runtime.Instance, 1), failure: make(chan error, 1), release: make(chan struct{})}
	provider.hold.Store(hold)
	released := false
	defer func() {
		if !released {
			close(hold.release)
		}
	}()
	cancelID := start("cancel", cancelInput)
	t.Logf("cancel_run=%s phase=waiting_for_create_dispatch", cancelID)
	var instance runtime.Instance
	select {
	case instance = <-hold.created:
		t.Logf("cancel_run=%s phase=create_receipt_withheld provider_id=%s", cancelID, instance.ID)
	case err := <-hold.failure:
		t.Fatalf("cancelled creation failed before the provider receipt: %v", err)
	case <-ctx.Done():
		t.Fatalf("waiting for creation receipt of %s: %v", cancelID, ctx.Err())
	}
	current := get(cancelID)
	var verifyHistory func(schema)
	if _, fixture := guest.(*matrixGuestFixture); fixture {
		verifyHistory = observeKnowledgeTestRun(t, server, token, project, revision, current)
	}
	stopRequest := callMCP(t, ctx, client, "test_run_cancel", map[string]any{"project_id": project, "test_run_id": cancelID, "expected_version": current["version"], "idempotency_key": "matrix-cancel"}, "ok", "")
	cancelled := requestJSON(t, server, "POST", runs+"/"+cancelID+"/cancel", token, "matrix-cancel", int(current["version"].(float64)),
		map[string]any{"project_id": project}, 200)
	if stopRequest["test_run_id"] != cancelID || stopRequest["version"] != cancelled["version"] || stopRequest["state"] != "cancelling" || cancelled["state"] != "cancelling" {
		t.Fatalf("expected in-flight cancellation: %v", cancelled)
	}
	waitMatrixCondition(t, ctx, func() bool {
		var state string
		err := db.QueryRow(ctx, `SELECT child.status FROM operations child JOIN test_runs run ON
			(child.tenant_id,child.parent_test_operation_id)=(run.tenant_id,run.operation_id)
			WHERE run.tenant_id=$1 AND run.id=$2 AND child.kind='sandbox.create'`, owner.TenantID, cancelID).Scan(&state)
		return err == nil && state == "cancel_requested"
	})
	t.Logf("cancel_run=%s phase=child_cancel_requested", cancelID)
	close(hold.release)
	released = true
	cancelRun := finished(cancelID, "cancelled")
	if verifyHistory != nil {
		verifyHistory(cancelRun)
	}
	cancelJob := cancelRun["jobs"].([]any)[0].(map[string]any)
	attempt := cancelJob["attempts"].([]any)[0].(map[string]any)
	if cancelJob["state"] != "cancelled" || len(attempt["execution_ids"].([]any)) != 0 || attempt["cleanup"].(map[string]any)["state"] != "completed" {
		t.Fatalf("cancelled creation did not reconcile cleanup: %v", attempt)
	}
	ref := runtime.Ref{ID: instance.ID, CreationKey: instance.ID}
	if observed, err := guest.Get(ctx, ref); err != nil || observed.State != "stopped" {
		t.Fatalf("provider did not confirm the VM stopped: %v %v", observed, err)
	}

	t.Log("scenario=target_revision_changed")
	_, stale := createPreview("stale", "passing.cjs", 1)
	targetSpec["health_path"] = "/new-health"
	requestJSON(t, server, "PATCH", "/api/v1/test-targets/"+targetID, token, "matrix-target-change", 1,
		map[string]any{"project_id": project, "spec": targetSpec}, 200)
	if problem := requestJSON(t, server, "POST", runs, token, "matrix-stale", 1, stale, 409); problem["code"] != "ENVIRONMENT_REVALIDATION_REQUIRED" {
		t.Fatalf("stale target did not invalidate a fixed preview: %v", problem)
	}
	t.Logf("failed_assertion_run=%s cancelled_create_run=%s", failed["test_run_id"], cancelID)
}

func verifyMatrixWorkspaceScope(t *testing.T, ctx context.Context, server *testServer, db *pgx.Conn,
	owner platform.Actor, token, outside, project, run string, attempt map[string]any) {
	t.Helper()
	work := attempt["component_workspaces"].([]any)[0].(map[string]any)
	workspace := "/api/v1/workspaces/" + work["workspace_id"].(string)
	plan := "/api/v1/environments/plans/" + work["plan_id"].(string)
	requestJSON(t, server, "GET", workspace+"/files", token, "", 0, nil, 200)
	requestJSON(t, server, "GET", workspace+"/checkpoints", token, "", 0, nil, 200)
	requestJSON(t, server, "GET", plan, token, "", 0, nil, 200)
	lease := requestJSON(t, server, "POST", workspace+"/lease", token, "matrix-owner-lease", 0, map[string]any{"ttl_seconds": 30}, 200)
	requestJSON(t, server, "DELETE", workspace+"/lease", token, "matrix-owner-release", 0,
		map[string]any{"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"]}, 200)
	artifact := attempt["artifact_ids"].([]any)[0].(string)
	for _, role := range []string{"member", "admin"} {
		user := requestJSON(t, server, "POST", "/api/v1/users", token, "matrix-user-"+role, 0,
			map[string]any{"name": "Matrix collaborator " + role, "role": role}, 201)
		collaborator := requestJSON(t, server, "POST", "/api/v1/api-keys", token, "matrix-key-"+role, 0,
			map[string]any{"user_id": user["user_id"], "name": "Matrix collaborator", "expires_at": time.Now().Add(time.Hour).UTC()}, 201)["token"].(string)
		if role == "member" {
			if _, err := db.Exec(ctx, `INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,'editor')`,
				owner.TenantID, project, user["user_id"]); err != nil {
				t.Fatal(err)
			}
		}
		list := requestJSON(t, server, "GET", "/api/v1/workspaces?project_id="+project, collaborator, "", 0, nil, 200)
		if len(list["items"].([]any)) != 0 {
			t.Fatalf("private matrix workspaces showed up for a project %s", role)
		}
		requestJSON(t, server, "GET", workspace+"/files", collaborator, "", 0, nil, 404)
		requestJSON(t, server, "GET", workspace+"/checkpoints", collaborator, "", 0, nil, 404)
		requestJSON(t, server, "POST", workspace+"/lease", collaborator, "matrix-collaborator-lease", 0, map[string]any{"ttl_seconds": 30}, 404)
		requestJSON(t, server, "GET", plan, collaborator, "", 0, nil, 404)
		rawRequest(t, server, "GET", "/api/v1/test-runs/"+run+"/artifacts/"+artifact, collaborator, nil, 200).Body.Close()
	}
	requestJSON(t, server, "GET", workspace, outside, "", 0, nil, 404)
	requestJSON(t, server, "GET", plan, outside, "", 0, nil, 404)
	t.Log("attempt workspace and derived plan are private to the owner, with project artifact access")
}

func assertRetryMatrix(t *testing.T, ctx context.Context, server *testServer, client, outsideClient *mcp.ClientSession, provider *matrixProvider,
	token, outside, project string, preview func(string, string, int, ...map[string]any) (map[string]any, map[string]any), start func(string, map[string]any) string,
	finished func(string, string) map[string]any) {
	t.Helper()
	const base = "/api/v1/test-runs"
	_, input := preview("retry", "passing.cjs", 2)
	provider.failNext.Store(true)
	id := start("retry-source", input)
	source := finished(id, "failed")
	original := requestJSON(t, server, "GET", base+"/"+id+"/preview", token, "", 0, nil, 200)
	if original["original_required_total"] != float64(2) {
		t.Fatalf("original coverage missing: %v", original)
	}
	fixture := &mcp.ReadResourceParams{URI: "microvm://test-runs/" + id + "/preview"}
	if got, err := client.ReadResource(ctx, fixture); err != nil || len(got.Contents) != 1 || !strings.Contains(got.Contents[0].Text, id) &&
		!strings.Contains(got.Contents[0].Text, input["preview_id"].(string)) {
		t.Fatalf("locked MCP preview: %v", err)
	}
	if _, err := outsideClient.ReadResource(ctx, fixture); err == nil {
		t.Fatal("unrelated tenant read a run preview")
	}
	version := int(source["version"].(float64))
	retryPath := base + "/" + id + "/retry-previews"
	requestJSON(t, server, "POST", retryPath, outside, "cross-tenant-retry", version, nil, 404)
	requestJSON(t, server, "POST", retryPath, token, "stale-run-retry", version-1, nil, 409)
	derived := requestJSON(t, server, "POST", retryPath, token, "retry-failed-only", version, nil, 201)
	if same := requestJSON(t, server, "POST", retryPath, token, "retry-failed-only", version, nil, 201); fmt.Sprint(same) != fmt.Sprint(derived) {
		t.Fatal("retry preview was not idempotent")
	}
	if derived["derived_from_run_id"] != id || derived["original_required_total"] != float64(2) || derived["selected_required_total"] != float64(1) {
		t.Fatalf("retry did not retain original coverage: %v", derived)
	}
	fixed := derived["preview"].(map[string]any)
	prior := original["preview"].(map[string]any)
	if fixed["expires_at"] != prior["expires_at"] {
		t.Fatal("retry exceeded its environment evidence expiry")
	}
	t.Log("failed subset expiry capped by the original environment probe")
	if prior["budget"].(schema)["parallelism_limit"] != float64(2) || fixed["budget"].(schema)["parallelism_limit"] != float64(1) ||
		fixed["budget"].(schema)["max_cells"] != float64(1) {
		t.Fatal("retry did not reduce the wave to the failed subset")
	}
	var failedCell any
	for i, raw := range source["jobs"].([]any) {
		if raw.(schema)["state"] != "passed" {
			failedCell = prior["cells"].([]any)[i]
		}
	}
	if failedCell == nil || fixed["project_revision_manifest_id"] != prior["project_revision_manifest_id"] || fixed["test_plan_revision_id"] != prior["test_plan_revision_id"] ||
		fixed["dependency_fingerprint"] != prior["dependency_fingerprint"] || len(fixed["cells"].([]any)) != 1 ||
		fmt.Sprint(fixed["cells"].([]any)[0]) != fmt.Sprint(failedCell) {
		t.Fatal("failed-cell retry changed fixed inputs")
	}
	childID := start("retry-child", map[string]any{"project_id": project, "preview_id": fixed["preview_id"], "expected_preview_sha256": fixed["preview_sha256"],
		"execution_policy": "require_all_supported"})
	child := finished(childID, "incomplete")
	current := requestJSON(t, server, "GET", base+"/"+childID+"/preview", token, "", 0, nil, 200)
	if child["summary"].(map[string]any)["all_passed"] != false || current["derived_from_run_id"] != id ||
		child["jobs"].([]any)[0].(map[string]any)["state"] != "passed" {
		t.Fatalf("retry lost origin or misreported coverage: %v", child)
	}
	if latest := finished(id, "failed"); latest["version"] != source["version"] {
		t.Fatal("retry modified the original run")
	}
	if os.Getenv("RUNISLE_TEST_MCP_MATRIX") == "1" {
		verifyMCPFailureReplay(t, ctx, server, token, project, id, "all_passed", finished)
	}
	t.Logf("retry_source=%s retry_child=%s outcome=incomplete", id, childID)
}

func verifyMatrixArtifacts(t *testing.T, ctx context.Context, server *testServer, client, outsideClient *mcp.ClientSession, db *pgx.Conn,
	token, outside, project, run string) {
	t.Helper()
	base := "/api/v1/test-runs/" + run + "/artifacts"
	page := requestJSON(t, server, "GET", base+"?project_id="+project, token, "", 0, nil, 200)
	screenshots := 0
	for _, item := range page["items"].([]any) {
		meta := item.(map[string]any)
		if meta["kind"] != "screenshot" {
			continue
		}
		screenshots++
		id := meta["artifact_id"].(string)
		download := rawRequest(t, server, "GET", base+"/"+id, token, nil, 200)
		data, err := io.ReadAll(download.Body)
		download.Body.Close()
		if err != nil || download.Header.Get("Content-Disposition") != "attachment" ||
			fmt.Sprintf("%x", sha256.Sum256(data)) != meta["sha256"] || !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
			t.Fatalf("unexpected artifact bytes: %v", err)
		}
		params := &mcp.ReadResourceParams{URI: meta["resource_uri"].(string)}
		result, err := client.ReadResource(ctx, params)
		if err != nil || len(result.Contents) != 1 || result.Contents[0].MIMEType != "image/png" || !bytes.Equal(result.Contents[0].Blob, data) {
			t.Fatalf("MCP and REST artifact bytes differ: %v", err)
		}
		if screenshots == 1 {
			rawRequest(t, server, "GET", base+"/"+id, outside, nil, 404).Body.Close()
			if _, err := outsideClient.ReadResource(ctx, params); err == nil {
				t.Fatal("an unrelated tenant read a run artifact")
			}
			if _, err := db.Exec(ctx, `UPDATE test_artifacts SET expires_at=clock_timestamp()-interval '1 second' WHERE project_id=$1 AND run_id=$2 AND id=$3`, project, run, id); err != nil {
				t.Fatal(err)
			}
			rawRequest(t, server, "GET", base+"/"+id, token, nil, 404).Body.Close()
			if _, err := client.ReadResource(ctx, params); err == nil {
				t.Fatal("expired artifact is still readable")
			}
		}
		t.Logf("artifact=%s size=%d sha256=%s", id, len(data), meta["sha256"])
	}
	if screenshots != 3 {
		t.Fatalf("received %d screenshots instead of three", screenshots)
	}
}

func TestPostgresNativeMatrixProduct(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL instance")
	}
	timeout := 45 * time.Second
	if os.Getenv("RUNISLE_REPORT_UI") == "1" {
		timeout = 90 * time.Second
	}
	ctx, stop := context.WithTimeout(t.Context(), timeout)
	defer stop()
	exerciseNativeMatrix(t, ctx, dsn, fixtureMatrixBinding(), newMatrixGuest(t))
}

func fixtureMatrixBinding() platform.RuntimeBinding {
	const digest = "sha256:"
	binding := platform.RuntimeBinding{InstanceID: "native-matrix-fixture", TemplateRevisionID: "native-matrix-fixture-image",
		BuildRef: digest + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64),
		CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", FirecrackerVersion: runtime.NativeFirecrackerVersion,
			KernelDigest: digest + strings.Repeat("c", 64), RootFSDigest: digest + strings.Repeat("d", 64), GuestAgentDigest: digest + strings.Repeat("e", 64)}}
	return binding
}

// Reconstruct a standalone, explicit reproduction from a fresh protocol
// session. It must not overwrite or claim completion of the wider source run.
func verifyMCPFailureReplay(t *testing.T, ctx context.Context, server *testServer, token, project, sourceID, outcome string,
	finished func(string, string) map[string]any) {
	t.Helper()
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.LegacyProtocol)
	get := func(name string, args schema) schema {
		t.Helper()
		return callMCP(t, ctx, client, name, args, "ok", "")
	}
	runArgs := schema{"project_id": project, "test_run_id": sourceID}
	source := get("test_run_get", runArgs)
	if source["outcome"] != "failed" {
		t.Fatal("expected an actual failed run")
	}
	var job schema
	for _, v := range source["jobs"].([]any) {
		item := v.(schema)
		if item["state"] == "failed" || item["state"] == "error" || item["state"] == "timed_out" {
			if job != nil {
				t.Fatal("expected exactly one failed cell")
			}
			job = item
		}
	}
	if job == nil || len(job["attempts"].([]any)) != 1 {
		t.Fatal("failed job lacks its original attempt")
	}
	oldAttempt := job["attempts"].([]any)[0].(schema)
	if oldAttempt["cleanup"].(schema)["state"] != "completed" {
		t.Fatal("source Guest has not been cleaned up")
	}
	resource, err := client.ReadResource(ctx, &mcp.ReadResourceParams{URI: "microvm://test-runs/" + sourceID + "/preview"})
	var frozen schema
	if err != nil || len(resource.Contents) != 1 || json.Unmarshal([]byte(resource.Contents[0].Text), &frozen) != nil {
		t.Fatal("missing authorized run preview")
	}
	preview := frozen["preview"].(schema)
	if preview["preview_sha256"] != source["desired_preview_sha256"] || preview["project_revision_manifest_id"] != source["project_revision_manifest_id"] {
		t.Fatal("source run and locked preview differ")
	}
	var failed schema
	for _, v := range preview["cells"].([]any) {
		if item := v.(schema); item["cell_id"] == job["cell_id"] && item["cell_plan_id"] == job["cell_plan_id"] {
			failed = item
		}
	}
	if failed == nil {
		t.Fatal("failed cell is outside the frozen preview")
	}
	original := get("test_plan_get", schema{"project_id": project, "test_plan_id": source["test_plan_id"], "test_plan_revision_id": source["test_plan_revision_id"]})
	spec := original["spec"].(schema)
	matrix := spec["matrix"].(schema)
	matrix["generation"] = "include_only"
	matrix["include"] = []schema{{"selections": failed["selections"], "reason": "Reproduce the failed cell only"}}
	matrix["max_cells"] = 1
	spec["parallelism_limit"] = 1
	fixedID := failed["primary_runner_plan_id"]
	fixed := get("environment_plan_get", schema{"plan_id": fixedID})
	spec["environments"].([]any)[0].(schema)["environment_request"] = schema{"mode": "locked_plan", "plan_id": fixedID}
	key := "mcp-reproduce-" + sourceID
	child := get("test_plan_create", schema{"project_id": project, "name": "Reproduce one failed browser", "spec": spec, "idempotency_key": key})
	current := get("test_matrix_preview", schema{"project_id": project, "test_plan_id": child["test_plan_id"], "test_plan_revision_id": child["test_plan_revision_id"],
		"project_revision_manifest_id": source["project_revision_manifest_id"], "expected_version": 1, "idempotency_key": key})
	if current["required_supported"] != float64(1) || len(current["cells"].([]any)) != 1 {
		t.Fatal("isolated failed cell did not resolve")
	}
	selected := current["cells"].([]any)[0].(schema)
	for _, field := range []string{"selections", "target_id", "target_version", "target_spec_sha256", "suite"} {
		if !reflect.DeepEqual(failed[field], selected[field]) {
			t.Fatalf("changed fixed cell field %s", field)
		}
	}
	resolved := get("environment_plan_get", schema{"plan_id": selected["primary_runner_plan_id"]})
	if resolved["selection_origin"] != "locked_plan" {
		t.Fatal("rerun ignored the explicit plan lock")
	}
	for _, field := range []string{"runtime_instance_id", "template_revision_id", "project_revision_manifest_id", "dependency_fingerprint", "artifact", "selected_tools", "environment_context"} {
		if !reflect.DeepEqual(resolved[field], fixed[field]) {
			t.Fatalf("reproduction changed %s", field)
		}
	}
	args := schema{"project_id": project, "preview_id": current["preview_id"], "expected_preview_sha256": current["preview_sha256"], "execution_policy": "require_all_supported", "expected_version": 1, "idempotency_key": key}
	childRun := get("test_run_start", args)
	if childRun["state"] != "queued" || get("test_run_start", args)["test_run_id"] != childRun["test_run_id"] {
		t.Fatal("rerun did not queue exactly once")
	}
	result := finished(childRun["test_run_id"].(string), outcome)
	nextAttempt := result["jobs"].([]any)[0].(schema)["attempts"].([]any)[0].(schema)
	if nextAttempt["cleanup"].(schema)["state"] != "completed" || nextAttempt["component_workspaces"].([]any)[0].(schema)["workspace_id"] == oldAttempt["component_workspaces"].([]any)[0].(schema)["workspace_id"] {
		t.Fatal("retry did not use a fresh, cleaned Workspace")
	}
	unchanged := get("test_run_get", runArgs)
	if unchanged["version"] != source["version"] || unchanged["outcome"] != "failed" || unchanged["summary"].(schema)["all_passed"] != false {
		t.Fatal("reproduction rewrote source coverage")
	}
	t.Log("verified fresh MCP session, locked plan, explicit failed-cell reproduction and immutable original outcome")
}
