package httpapi

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresNonGitTestMatrix(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for PostgreSQL matrix verification")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Matrices", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Unrelated matrices", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	outClient := connectMCP(t, ctx, mcpHTTP(server, outside), mcpapi.ModernProtocol)
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "test-project", 0,
		map[string]any{"name": "Independent test project", "project_kind": "target_only"}, 201)
	pid := project["project_id"].(string)
	projectVersion := int(project["version"].(float64))
	base := project["project_revision_manifest_id"].(string)
	other := requestJSON(t, server, "POST", "/api/v1/projects", token, "other-project", 0,
		map[string]any{"name": "Same URL", "project_kind": "target_only"}, 201)["project_id"].(string)
	targets := "/api/v1/test-targets"
	targetSpec := map[string]any{"kind": "external_url", "base_url": "https://demo.invalid/test", "allowed_origins": []string{"https://demo.invalid"},
		"network_policy_id": "test-egress", "ownership_proof_ref": "unverified-proof", "credential_secret_refs": []string{}}
	mcpTarget := callMCP(t, ctx, client, "test_target_create", schema{"project_id": pid, "name": "Staging", "spec": targetSpec, "idempotency_key": "target"}, "ok", "")
	target := requestJSON(t, server, "POST", targets, token, "target", 0,
		map[string]any{"project_id": pid, "name": "Staging", "spec": targetSpec}, 201)
	otherTarget := requestJSON(t, server, "POST", targets, token, "other-target", 0,
		map[string]any{"project_id": other, "name": "Other application", "spec": targetSpec}, 201)
	targetID := target["target_id"].(string)
	readTarget := callMCP(t, ctx, client, "test_target_get", schema{"project_id": pid, "target_id": targetID}, "ok", "")
	targetList := callMCP(t, ctx, client, "test_target_list", schema{"project_id": pid}, "ok", "")
	if mcpTarget["target_id"] != targetID || readTarget["target_id"] != targetID || len(targetList["items"].([]any)) != 1 {
		t.Fatal("MCP target creation did not survive REST replay and scoped discovery")
	}
	if targetID == otherTarget["target_id"] || target["verification_state"] != "unverified" {
		t.Fatal("an unverified external URL was authorized or merged across projects")
	}
	if listed := requestJSON(t, server, "GET", targets+"?project_id="+pid, token, "", 0, nil, 200); len(listed["items"].([]any)) != 1 {
		t.Fatal("target list includes another project's resource")
	}
	requestJSON(t, server, "GET", targets+"/"+targetID+"?project_id="+other, token, "", 0, nil, 404)
	requestJSON(t, server, "GET", targets+"/"+targetID+"?project_id="+pid, outside, "", 0, nil, 404)

	// PE-011. The contract only carries credential-free identity hints.
	// The same URL (including its digest) is never proof of target ownership.
	requestJSON(t, server, "POST", "/api/v1/projects/resolve", token, "", 0, schema{"hints": schema{"target_url": targetSpec["base_url"]}}, 400)
	urlHint := schema{"kind": "external_application", "issuer": "target-url", "credential_free_fingerprint": fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(targetSpec["base_url"].(string))))}
	weak := schema{"identity_hints": []schema{urlHint}, "project_kind": "target_only"}
	for _, discovery := range []schema{
		requestJSON(t, server, "POST", "/api/v1/projects/resolve", token, "", 0, schema{"hints": weak}, 200),
		callMCP(t, ctx, client, "project_resolve", schema{"hints": weak}, "unavailable", ""),
		callMCP(t, ctx, outClient, "project_resolve", schema{"hints": weak}, "unavailable", ""),
	} {
		if discovery["status"] != "unknown" || discovery["selected_project_id"] != nil || len(discovery["candidates"].([]any)) != 0 {
			t.Fatal("target URL became a verified project identity")
		}
	}
	callMCP(t, ctx, client, "session_open", schema{"hints": weak, "resume_mode": "new_from_saved_revision",
		"baseline": schema{"empty_project_manifest_id": base}, "idempotency_key": "no-url-open"}, "error", "IDENTITY_UNVERIFIED")

	opening := callMCP(t, ctx, client, "session_open", map[string]any{"explicit_project_id": pid, "resume_mode": "new_from_saved_revision",
		"baseline": map[string]any{"empty_project_manifest_id": base}, "idempotency_key": "empty-session"}, "needs_selection", "")
	ws := "/api/v1/workspaces/" + opening["workspace_ids"].([]any)[0].(string)
	data := []byte("test case: demo landing page\n")
	ref := object(data)
	up := requestJSON(t, server, "POST", "/api/v1/uploads", token, "test-objects", 0,
		map[string]any{"project_id": pid, "chunks": []platform.ObjectRef{ref}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+up["upload_id"].(string)+"/chunks/0", token, data, 204).Body.Close()
	lease := requestJSON(t, server, "POST", ws+"/lease", token, "test-lease", 0, map[string]int{"ttl_seconds": 60}, 200)
	fence := platform.WriteFence{LeaseID: lease["lease_id"].(string), Epoch: int64(lease["fencing_epoch"].(float64))}
	edit := requestJSON(t, server, "PATCH", ws+"/files", token, "test-edit", 0, platform.WorkspaceEdit{WriteFence: fence, ExpectedGeneration: 0,
		Changes: []platform.FileChange{{Path: "test.spec.txt", File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}}}}, 200)
	checkpoint := requestJSON(t, server, "POST", ws+"/checkpoints", token, "test-checkpoint", int(edit["version"].(float64)),
		map[string]any{"target_durability": "host_local", "writer": fence}, 201)
	imported := callMCP(t, ctx, client, "project_import", map[string]any{"project_id": pid, "source_type": "workspace_checkpoint", "project_kind": "target_only",
		"checkpoint_id": checkpoint["checkpoint_id"], "suite_registration": map[string]any{"name": "Landing page suite"},
		"expected_version": projectVersion, "idempotency_key": "register-suite"}, "ok", "")
	importReplay := requestJSON(t, server, "POST", "/api/v1/projects/"+pid+"/import", token, "register-suite", projectVersion,
		map[string]any{"source_type": "workspace_checkpoint", "project_kind": "target_only", "checkpoint_id": checkpoint["checkpoint_id"],
			"suite_registration": map[string]any{"name": "Landing page suite"}}, 201)
	if importReplay["operation_id"] != imported["operation_id"] {
		t.Fatal("the same checkpoint import was not replayed across REST and MCP")
	}
	observedImport := callMCP(t, ctx, client, "operation_get", map[string]any{"operation_id": imported["operation_id"]}, "ok", "")
	result := observedImport["result_source_import"].(map[string]any)
	if result["project_revision_manifest_id"] == base || result["test_suite_revision_id"] == result["source_revision_id"] {
		t.Fatal("checkpoint import did not publish independent suite and aggregate versions")
	}
	revision := result["project_revision_manifest_id"].(string)
	suite := map[string]any{"kind": "test_suite", "test_suite_id": result["test_suite_id"], "test_suite_revision_id": result["test_suite_revision_id"]}
	secondSession := callMCP(t, ctx, client, "session_open", map[string]any{"resume_mode": "new_from_saved_revision",
		"baseline": map[string]any{"test_suite_revision_id": suite["test_suite_revision_id"]}, "idempotency_key": "fresh-suite-session"}, "needs_selection", "")
	restored := requestJSON(t, server, "GET", "/api/v1/workspaces/"+secondSession["workspace_ids"].([]any)[0].(string), token, "", 0, nil, 200)
	if restored["base_revision"] != revision || secondSession["workspace_ready"] != false {
		t.Fatal("another session did not restore the saved logical suite with honest Guest readiness")
	}

	linux := func(engine, brand string) map[string]any {
		return map[string]any{"engine": engine, "brand": brand, "version": "from_suite_lock", "os": map[string]any{"family": "linux"}}
	}
	axisValue := func(id string, browser map[string]any) map[string]any {
		return map[string]any{"value_id": id, "kind": "browser", "component_key": "runner", "browser": browser}
	}
	axis := map[string]any{"axis_id": "engine", "values": []map[string]any{axisValue("webkit", linux("webkit", "playwright_webkit")),
		axisValue("chromium", linux("chromium", "chromium")), axisValue("firefox", linux("firefox", "playwright_firefox"))}}
	webKitSelection := []map[string]any{{"axis_id": "engine", "value_id": "webkit"}}
	matrix := map[string]any{"axes": []map[string]any{axis}, "exclude": []any{}, "optional_combinations": []map[string]any{
		{"selections": webKitSelection, "reason": "Optional browser for this fixture"},
	}, "max_cells": 2}
	runner := map[string]any{"component_key": "runner", "role": "test_runner", "scope": map[string]any{"kind": "project"},
		"environment_request": map[string]any{"mode": "auto"}, "depends_on": []string{}, "test_command": map[string]any{
			"executable": "/usr/bin/npx", "args": []string{"playwright", "test"}, "working_dir": "/workspace", "timeout_seconds": 60}}
	spec := map[string]any{"suite": suite, "target_id": targetID, "expected_target_version": 1, "environments": []map[string]any{runner},
		"browser_execution": map[string]any{"location": "local", "framework": "playwright", "protocol": "playwright", "browser": linux("chromium", "chromium")},
		"matrix":            matrix, "parallelism_limit": 2, "timeout_seconds": 120, "fail_fast": false,
		"artifact_policy": map[string]any{"collect_on": "always", "kinds": []string{"junit"}, "retention_seconds": 3600, "redact_secrets": true}}
	plans := "/api/v1/test-plans"
	mcpPlan := callMCP(t, ctx, client, "test_plan_create", schema{"project_id": pid, "name": "Three engines", "spec": spec, "idempotency_key": "oversize-plan"}, "ok", "")
	plan := requestJSON(t, server, "POST", plans, token, "oversize-plan", 0,
		map[string]any{"project_id": pid, "name": "Three engines", "spec": spec}, 201)
	planID := plan["test_plan_id"].(string)
	path := plans + "/" + planID
	previewPath := path + "/matrix-previews"
	previewRequest := map[string]any{"project_id": pid, "test_plan_revision_id": plan["test_plan_revision_id"], "project_revision_manifest_id": revision}
	limitError := requestJSON(t, server, "POST", previewPath, token, "budget", 1, previewRequest, 422)
	if limitError["code"] != "MATRIX_TOO_LARGE" {
		t.Fatal("expected server-side coverage budget rejection")
	}
	matrix["max_cells"] = 200
	for _, field := range []string{"parallelism_limit", "max_platform_attempts"} {
		if field == "parallelism_limit" {
			spec[field] = 5
		} else {
			spec["parallelism_limit"] = 2
			spec["retry_policy"] = schema{"max_platform_attempts": 3, "max_framework_retries": 0, "retry_on": []string{"assertion_failed"}, "preserve_failed_attempts": true}
		}
		oversize := requestJSON(t, server, "POST", plans, token, "oversize-"+field, 0, schema{"project_id": pid, "name": "Bound " + field, "spec": spec}, 201)
		bad := requestJSON(t, server, "POST", plans+"/"+oversize["test_plan_id"].(string)+"/matrix-previews", token, "reject-"+field, 1,
			schema{"project_id": pid, "test_plan_revision_id": oversize["test_plan_revision_id"], "project_revision_manifest_id": revision}, 422)
		if bad["code"] != "MATRIX_TOO_LARGE" || !strings.Contains(bad["message"].(string), field) {
			t.Fatalf("wrong over-budget failure: %v", bad)
		}
	}
	delete(spec, "retry_policy")
	matrix["max_cells"] = 3
	matrix["exclude"] = []map[string]any{{"selections": []map[string]any{{"axis_id": "engine", "value_id": "firefox"}}, "reason": "Excluded with evidence"}}
	mcpUpdate := callMCP(t, ctx, client, "test_plan_update", schema{"project_id": pid, "test_plan_id": planID, "name": "Two selected engines", "spec": spec, "idempotency_key": "plan-update", "expected_version": 1}, "ok", "")
	updated := requestJSON(t, server, "PATCH", path, token, "plan-update", 1, map[string]any{"project_id": pid, "name": "Two selected engines", "spec": spec}, 200)
	old := requestJSON(t, server, "GET", path+"?project_id="+pid+"&test_plan_revision_id="+plan["test_plan_revision_id"].(string), token, "", 0, nil, 200)
	mcpOld := callMCP(t, ctx, client, "test_plan_get", schema{"project_id": pid, "test_plan_id": planID, "test_plan_revision_id": plan["test_plan_revision_id"]}, "ok", "")
	if mcpPlan["test_plan_id"] != planID || mcpUpdate["test_plan_revision_id"] != updated["test_plan_revision_id"] || mcpOld["name"] != old["name"] {
		t.Fatal("MCP and REST disagree on the pinned test plan versions")
	}
	if old["name"] != "Three engines" || updated["test_plan_revision_id"] == old["test_plan_revision_id"] {
		t.Fatal("plan update changed the original fixed specification")
	}
	previewRequest["test_plan_revision_id"] = updated["test_plan_revision_id"]
	mcpPreview := callMCP(t, ctx, client, "test_matrix_preview", schema{"project_id": pid, "test_plan_id": planID, "test_plan_revision_id": updated["test_plan_revision_id"],
		"project_revision_manifest_id": revision, "expected_version": 2, "idempotency_key": "preview"}, "ok", "")
	preview := requestJSON(t, server, "POST", previewPath, token, "preview", 2, previewRequest, 200)
	if mcpPreview["preview_sha256"] != preview["preview_sha256"] || mcpPreview["preview_id"] != preview["preview_id"] {
		t.Fatal("REST did not replay the MCP preview")
	}
	if preview["raw_combination_count"] != float64(3) || preview["final_cell_count"] != float64(2) || preview["required_unverified"] != float64(1) ||
		len(preview["excluded_combinations"].([]any)) != 1 || preview["required_supported"] != float64(0) {
		t.Fatalf("unexpected matrix capability or coverage: %#v", preview)
	}
	secondPreview := requestJSON(t, server, "POST", previewPath, token, "second-preview", 2, previewRequest, 200)
	for i, raw := range preview["cells"].([]any) {
		cell := raw.(map[string]any)
		if cell["cell_id"] != secondPreview["cells"].([]any)[i].(map[string]any)["cell_id"] || cell["target_route"] != nil || cell["primary_runner_plan_id"] != nil {
			t.Fatal("preview cell IDs drifted or an unauthorized route/runtime was assigned")
		}
	}
	runs := "/api/v1/test-runs"
	start := map[string]any{"project_id": pid, "preview_id": preview["preview_id"], "expected_preview_sha256": strings.Repeat("f", 64),
		"execution_policy": "run_supported_and_report_blocked"}
	requestJSON(t, server, "POST", runs, token, "bad-digest", 2, start, 409)
	start["expected_preview_sha256"] = preview["preview_sha256"]
	requestJSON(t, server, "POST", runs, token, "wrong-version", 1, start, 409)
	quotaPath := "/api/v1/tenants/" + owner.TenantID + "/matrix-quota"
	for i, tc := range []struct {
		key       string
		low, high int
	}{{"max_cells", 1, 24}, {"parallelism_limit", 1, 4}, {"timeout_seconds", 119, 86400}} {
		requestJSON(t, server, "PATCH", quotaPath, token, "lower-"+tc.key, 2*i+1, schema{tc.key: tc.low}, 200)
		bad := requestJSON(t, server, "POST", previewPath, token, "limited-preview-"+tc.key, 2, previewRequest, 422)
		if bad["code"] != "MATRIX_TOO_LARGE" || !strings.Contains(bad["message"].(string), tc.key) {
			t.Fatalf("new preview did not honor %s: %v", tc.key, bad)
		}
		bad = requestJSON(t, server, "POST", runs, token, "limited-start-"+tc.key, 2, start, 409)
		if bad["code"] != "ENVIRONMENT_REVALIDATION_REQUIRED" || !strings.Contains(bad["message"].(string), tc.key) {
			t.Fatalf("pinned preview bypassed %s: %v", tc.key, bad)
		}
		requestJSON(t, server, "PATCH", quotaPath, token, "restore-"+tc.key, 2*i+2, schema{tc.key: tc.high}, 200)
	}
	run := requestJSON(t, server, "POST", runs, token, "start", 2, start, 200)
	runID := run["test_run_id"].(string)
	shared := callMCP(t, ctx, client, "test_run_start", schema{"project_id": pid, "preview_id": preview["preview_id"], "expected_preview_sha256": preview["preview_sha256"],
		"execution_policy": start["execution_policy"], "expected_version": 2, "idempotency_key": "start"}, "ok", "")
	if shared["test_run_id"] != runID {
		t.Fatal("same REST and MCP start did not share a run")
	}
	start["execution_policy"] = "require_all_supported"
	if result := requestJSON(t, server, "POST", runs, token, "start", 2, start, 409); result["code"] != "IDEMPOTENCY_CONFLICT" {
		t.Fatal("changed policy reused the idempotency key")
	}
	if result := requestJSON(t, server, "POST", runs, token, "change-policy", 2, start, 409); result["code"] != "PREVIEW_USED" {
		t.Fatal("a second key changed a consumed preview")
	}
	start["execution_policy"] = "run_supported_and_report_blocked"
	again := requestJSON(t, server, "POST", runs, token, "another-start-key", 2, start, 200)
	if again["test_run_id"] != runID || run["outcome"] != "blocked" || run["summary"].(map[string]any)["all_passed"] != false || len(run["jobs"].([]any)) != 2 {
		t.Fatal("blocked cells incorrectly passed or a duplicate run was created")
	}
	queried := callMCP(t, ctx, client, "test_run_get", map[string]any{"project_id": pid, "test_run_id": runID}, "ok", "")
	callMCP(t, ctx, outClient, "test_run_get", map[string]any{"project_id": pid, "test_run_id": runID}, "error", "NOT_FOUND")
	restRun := requestJSON(t, server, "GET", runs+"/"+runID+"?project_id="+pid, token, "", 0, nil, 200)
	listed := requestJSON(t, server, "GET", runs+"?project_id="+pid+"&state=blocked", token, "", 0, nil, 200)
	mcpRuns := callMCP(t, ctx, client, "test_run_list", schema{"project_id": pid, "state": "blocked"}, "ok", "")
	artifacts := callMCP(t, ctx, client, "test_artifact_list", schema{"project_id": pid, "test_run_id": runID}, "ok", "")
	if len(mcpRuns["items"].([]any)) != 1 || len(artifacts["items"].([]any)) != 0 {
		t.Fatal("blocked run discovery or artifact isolation failed")
	}
	if restRun["test_run_id"] != queried["test_run_id"] || len(listed["items"].([]any)) != 1 {
		t.Fatal("test run get and list disagree across the transports")
	}
	if len(queried["jobs"].([]any)) != 2 {
		t.Fatal("MCP failed to hydrate independently persisted cells")
	}
	for _, raw := range queried["jobs"].([]any) {
		job := raw.(map[string]any)
		if job["state"] != "blocked" || len(job["attempts"].([]any)) != 0 || len(job["artifact_ids"].([]any)) != 0 {
			t.Fatal("preflight produced fictitious attempts or artifacts")
		}
	}
	resource := &mcp.ReadResourceParams{URI: "microvm://test-runs/" + runID}
	if result, err := client.ReadResource(ctx, resource); err != nil || len(result.Contents) != 1 || !strings.Contains(result.Contents[0].Text, runID) {
		t.Fatalf("failed to read authorized run resource: %v", err)
	}
	if _, err := outClient.ReadResource(ctx, resource); err == nil {
		t.Fatal("unauthorized principal read a test run resource")
	}
	requestJSON(t, server, "GET", runs+"/"+runID+"/artifacts?project_id="+pid, token, "", 0, nil, 200)
	requestJSON(t, server, "POST", runs+"/"+runID+"/cancel", token, "cancel-finished", 1, map[string]any{"project_id": pid}, 409)

	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var vmCount int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM runtime_sandboxes WHERE tenant_id=$1 AND project_id=$2`, owner.TenantID, pid).Scan(&vmCount); err != nil || vmCount != 0 {
		t.Fatalf("preflight allocated %d VMs: %v", vmCount, err)
	}
	if _, err := db.Exec(ctx, `UPDATE test_matrix_previews SET result=jsonb_set(result,'{expires_at}',to_jsonb($4::text))
		WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, owner.TenantID, pid, secondPreview["preview_id"], time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	start["preview_id"], start["expected_preview_sha256"] = secondPreview["preview_id"], secondPreview["preview_sha256"]
	if expired := requestJSON(t, server, "POST", runs, token, "expired", 2, start, 409); expired["code"] != "PLAN_EXPIRED" {
		t.Fatal("expired preflight accepted")
	}
	for i, field := range []string{"{cells,0,required}", "{budget,max_platform_attempts}", "{required_unverified}"} {
		changed := requestJSON(t, server, "POST", previewPath, token, fmt.Sprintf("input-%d", i), 2, previewRequest, 200)
		if _, err := db.Exec(ctx, `UPDATE test_matrix_previews SET result=jsonb_set(result,$4::text[],$5::jsonb)
			WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, owner.TenantID, pid, changed["preview_id"], strings.Split(strings.Trim(field, "{}"), ","), []string{"false", "2", "0"}[i]); err != nil {
			t.Fatal(err)
		}
		start["preview_id"], start["expected_preview_sha256"] = changed["preview_id"], changed["preview_sha256"]
		if bad := requestJSON(t, server, "POST", runs, token, fmt.Sprintf("changed-%d", i), 2, start, 409); bad["code"] != "ENVIRONMENT_REVALIDATION_REQUIRED" {
			t.Fatalf("changed input %s was not rejected", field)
		}
	}
	var runCount, operationCount int
	if err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM test_runs WHERE tenant_id=$1 AND project_id=$2),
		(SELECT count(*) FROM operations WHERE tenant_id=$1 AND project_id=$2 AND kind IN ('test.run','sandbox.create'))`, owner.TenantID, pid).Scan(&runCount, &operationCount); err != nil || runCount != 1 || operationCount != 0 {
		t.Fatalf("unexpected allocation before validation: %d runs %d operations %v", runCount, operationCount, err)
	}
	third := requestJSON(t, server, "POST", previewPath, token, "third-preview", 2, previewRequest, 200)
	matrix["generation"] = "include_only"
	matrix["include"] = []map[string]any{{"selections": webKitSelection, "reason": "Reproduce WebKit only"}}
	matrix["optional_combinations"] = []any{}
	selectedPlan := requestJSON(t, server, "POST", plans, token, "include-only-plan", 0, map[string]any{"project_id": pid, "name": "Explicit WebKit", "spec": spec}, 201)
	selectedPreview := requestJSON(t, server, "POST", plans+"/"+selectedPlan["test_plan_id"].(string)+"/matrix-previews", token, "include-only-preview", 1,
		map[string]any{"project_id": pid, "test_plan_revision_id": selectedPlan["test_plan_revision_id"], "project_revision_manifest_id": revision}, 200)
	selected := selectedPreview["cells"].([]any)[0].(map[string]any)["selections"].([]any)[0].(map[string]any)
	if selectedPreview["raw_combination_count"] != float64(1) || selectedPreview["final_cell_count"] != float64(1) || selected["value_id"] != "webkit" {
		t.Fatal("include_only expanded cells outside the explicit selection")
	}
	runner["depends_on"] = []string{"runner"}
	requestJSON(t, server, "POST", plans, token, "cycle", 0, map[string]any{"project_id": pid, "name": "Cycle", "spec": spec}, 400)
	targetSpec["base_url"] = "https://demo.invalid/changed"
	callMCP(t, ctx, client, "test_target_update", schema{"project_id": pid, "target_id": targetID, "spec": targetSpec, "expected_version": 1, "idempotency_key": "target-edit"}, "ok", "")
	requestJSON(t, server, "PATCH", targets+"/"+targetID, token, "target-edit", 1, map[string]any{"project_id": pid, "spec": targetSpec}, 200)
	start["preview_id"], start["expected_preview_sha256"] = third["preview_id"], third["preview_sha256"]
	if stale := requestJSON(t, server, "POST", runs, token, "target-version-change", 2, start, 409); stale["code"] != "ENVIRONMENT_REVALIDATION_REQUIRED" {
		t.Fatalf("target change did not invalidate preflight: %s", fmt.Sprint(stale["code"]))
	}
	callMCP(t, ctx, client, "test_target_archive", schema{"project_id": pid, "target_id": targetID, "expected_version": 2, "idempotency_key": "archive-target"}, "ok", "")
	callMCP(t, ctx, client, "test_plan_archive", schema{"project_id": pid, "test_plan_id": planID, "expected_version": 2, "idempotency_key": "archive-plan"}, "ok", "")
	archivedTarget := requestJSON(t, server, "POST", targets+"/"+targetID+"/archive", token, "archive-target", 2, map[string]any{"project_id": pid}, 200)
	archivedPlan := requestJSON(t, server, "POST", path+"/archive", token, "archive-plan", 2, map[string]any{"project_id": pid}, 200)
	listedPlans := requestJSON(t, server, "GET", plans+"?project_id="+pid+"&state=archived", token, "", 0, nil, 200)
	archived := callMCP(t, ctx, client, "test_plan_list", schema{"project_id": pid, "state": "archived"}, "ok", "")
	if len(archived["items"].([]any)) != 1 {
		t.Fatal("archived test plan missing")
	}
	if archivedTarget["state"] != "archived" || archivedPlan["state"] != "archived" || len(listedPlans["items"].([]any)) != 1 {
		t.Fatal("target and plan archival were not persisted")
	}
	requestJSON(t, server, "POST", previewPath, token, "archived-preview", 3, previewRequest, 409)
}
