package httpapi

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

func assertAutomaticMatrixRetry(t *testing.T, ctx context.Context, server *testServer, db *pgx.Conn,
	guest *matrixGuestFixture, provider *matrixProvider, token, project string,
	preview func(string, string, int, ...map[string]any) (map[string]any, map[string]any), start func(string, map[string]any) string,
	get func(string) map[string]any, finished func(string, string) map[string]any) {
	t.Helper()
	policy := map[string]any{"max_platform_attempts": 2, "max_framework_retries": 0,
		"retry_on": []string{"assertion_failed"}, "preserve_failed_attempts": true}
	_, input := preview("auto-retry", "passing.cjs", 1, policy)
	guest.failAssertion.Store(true)
	id := start("auto-retry", input)
	job := finished(id, "all_passed")["jobs"].([]any)[0].(map[string]any)
	attempts := job["attempts"].([]any)
	if len(attempts) != 2 || job["flaky"] != true || len(job["artifact_ids"].([]any)) != 6 {
		t.Fatalf("the automatic retry did not preserve both attempts, artifacts and flaky state: %v", job)
	}
	first, second := attempts[0].(map[string]any), attempts[1].(map[string]any)
	if first["attempt_number"] != float64(1) || first["state"] != "failed" || first["error_code"] != "ASSERTION_FAILED" ||
		second["attempt_number"] != float64(2) || second["state"] != "passed" || second["framework_retry_count"] != float64(0) {
		t.Fatalf("unexpected attempt outcomes: %v", attempts)
	}
	firstWork := first["component_workspaces"].([]any)[0].(map[string]any)
	secondWork := second["component_workspaces"].([]any)[0].(map[string]any)
	for _, field := range []string{"workspace_id", "sandbox_id", "plan_id"} {
		if firstWork[field] == nil || secondWork[field] == nil || firstWork[field] == secondWork[field] {
			t.Fatalf("retry reused a private %s: %v", field, attempts)
		}
	}
	if first["checkpoint_ids"].([]any)[0] == second["checkpoint_ids"].([]any)[0] ||
		first["cleanup"].(map[string]any)["state"] != "completed" || second["cleanup"].(map[string]any)["state"] != "completed" {
		t.Fatalf("retry reused a checkpoint or did not confirm cleanup: %v", attempts)
	}
	var ordered bool
	if err := db.QueryRow(ctx, `SELECT count(*) FILTER(WHERE o.kind='sandbox.create')=2
		AND max(o.completed_at) FILTER (WHERE o.kind='sandbox.destroy' AND o.test_attempt_id=$2 AND o.status='succeeded')
		<= min(o.created_at) FILTER (WHERE o.kind='sandbox.create' AND o.test_attempt_id=$3)
		FROM operations o JOIN test_runs r ON (o.tenant_id,o.parent_test_operation_id)=(r.tenant_id,r.operation_id)
		WHERE r.id=$1`, id, first["attempt_id"], second["attempt_id"]).Scan(&ordered); err != nil || !ordered {
		t.Fatalf("second attempt was not allocated after the first destroy receipt: %t %v", ordered, err)
	}
	t.Logf("automatic_retry_run=%s first_attempt=%s second_attempt=%s flaky=true", id, first["attempt_id"], second["attempt_id"])

	_, input = preview("quota-before-auto-retry", "passing.cjs", 1, policy)
	gate := &matrixCleanupHold{started: make(chan struct{}), release: make(chan struct{})}
	provider.cleanupHold.Store(gate)
	guest.failAssertion.Store(true)
	id = start("quota-before-auto-retry", input)
	select {
	case <-gate.started:
	case <-ctx.Done():
		close(gate.release)
		t.Fatal(ctx.Err())
	}
	matrixQuotaPath := "/api/v1/tenants/" + requestJSON(t, server, "GET", "/api/v1/me", token, "", 0, nil, 200)["tenant_id"].(string) + "/matrix-quota"
	func() {
		defer close(gate.release)
		requestJSON(t, server, "PATCH", matrixQuotaPath, token, "restrict-attempts", 1, schema{"max_platform_attempts": 1}, 200)
	}()
	job = finished(id, "failed")["jobs"].([]any)[0].(schema)
	if len(job["attempts"].([]any)) != 1 || job["error_code"] != "ASSERTION_FAILED" {
		t.Fatalf("quota change allowed another attempt or erased the original failure: %v", job)
	}
	requestJSON(t, server, "PATCH", matrixQuotaPath, token, "restore-attempts", 2, schema{"max_platform_attempts": 2}, 200)
	t.Log("lowered quota during cleanup prevented the automatic retry and preserved its predecessor")

	_, input = preview("cancel-auto-retry", "passing.cjs", 1, policy)
	hold := &matrixCleanupHold{started: make(chan struct{}), release: make(chan struct{})}
	provider.cleanupHold.Store(hold)
	released := false
	defer func() {
		if !released {
			close(hold.release)
		}
	}()
	guest.failAssertion.Store(true)
	id = start("cancel-auto-retry", input)
	select {
	case <-hold.started:
	case <-ctx.Done():
		t.Fatalf("first attempt never began cleanup: %v", ctx.Err())
	}
	current := get(id)
	job = current["jobs"].([]any)[0].(map[string]any)
	if len(job["attempts"].([]any)) != 1 || job["state"] != "collecting_artifacts" {
		t.Fatalf("a retry started before cleanup was verified: %v", job)
	}
	requestJSON(t, server, "POST", "/api/v1/test-runs/"+id+"/cancel", token, "cancel-retry-while-cleaning",
		int(current["version"].(float64)), map[string]any{"project_id": project}, 200)
	close(hold.release)
	released = true
	job = finished(id, "cancelled")["jobs"].([]any)[0].(map[string]any)
	attempts = job["attempts"].([]any)
	if len(attempts) != 1 || attempts[0].(map[string]any)["error_code"] != "ASSERTION_FAILED" ||
		attempts[0].(map[string]any)["cleanup"].(map[string]any)["state"] != "completed" {
		t.Fatalf("cancellation during cleanup dispatched a retry or lost the assertion evidence: %v", job)
	}
	t.Logf("cancelled_retry_run=%s attempts=1 cleanup=completed", id)

	_, input = preview("unconfirmed-retry", "passing.cjs", 1, policy)
	hold = &matrixCleanupHold{started: make(chan struct{}), release: make(chan struct{}), failure: true}
	close(hold.release)
	provider.cleanupHold.Store(hold)
	guest.failAssertion.Store(true)
	id = start("unconfirmed-retry", input)
	job = finished(id, "failed")["jobs"].([]any)[0].(map[string]any)
	attempts = job["attempts"].([]any)
	if len(attempts) != 1 || attempts[0].(map[string]any)["error_code"] != "ASSERTION_FAILED" ||
		attempts[0].(map[string]any)["cleanup"].(map[string]any)["state"] != "failed" {
		t.Fatalf("unconfirmed cleanup dispatched a retry or lost the assertion evidence: %v", job)
	}
	workspace := attempts[0].(map[string]any)["component_workspaces"].([]any)[0].(map[string]any)
	var state, providerID string
	var stillLeased bool
	if err := db.QueryRow(ctx, `SELECT b.state,b.provider_sandbox_id,w.writer_lease_id IS NOT NULL FROM runtime_sandboxes b
		JOIN workspaces w ON (w.tenant_id,w.id)=(b.tenant_id,b.workspace_id) WHERE b.id=$1 AND w.id=$2`,
		workspace["sandbox_id"], workspace["workspace_id"]).Scan(&state, &providerID, &stillLeased); err != nil || state != "CLEANUP_FAILED" || !stillLeased {
		t.Fatalf("unconfirmed cleanup discarded provider or writer evidence: %s %t %v", state, stillLeased, err)
	}
	if err := guest.Kill(ctx, runtime.Ref{ID: providerID, CreationKey: providerID}); err != nil {
		t.Fatalf("fixture cleanup: %v", err)
	}
	t.Logf("unconfirmed_cleanup_run=%s attempts=1 cleanup=failed", id)
}

func verifyPartialMatrix(t *testing.T, preview, run map[string]any) {
	t.Helper()
	summary := run["summary"].(map[string]any)
	jobs := run["jobs"].([]any)
	if run["state"] != "completed" || run["outcome"] != "failed" || summary["all_passed"] != false ||
		summary["required_total"] != float64(3) || summary["required_passed"] != float64(1) ||
		summary["required_failed"] != float64(1) || summary["required_skipped"] != float64(1) || len(jobs) != 3 {
		t.Fatal("mixed browser outcomes were lost in the run summary")
	}
	expected := map[string]string{"chromium": "passed", "firefox": "failed", "webkit": "skipped"}
	engines := make(map[any]string)
	for _, raw := range preview["cells"].([]any) {
		cell := raw.(map[string]any)
		selection := cell["selections"].([]any)[0].(map[string]any)
		if selection["axis_id"] != "engine" {
			t.Fatal("unexpected browser axis")
		}
		engines[cell["cell_id"]] = selection["value_id"].(string)
	}
	for _, raw := range jobs {
		job := raw.(map[string]any)
		engine := engines[job["cell_id"]]
		if expected[engine] == "" || job["state"] != expected[engine] || job["required"] != true {
			t.Fatalf("wrong or duplicate required cell for %q", engine)
		}
		delete(expected, engine)
		attempts := job["attempts"].([]any)
		if engine == "webkit" {
			if job["error_code"] != "FAIL_FAST" || len(attempts) != 0 || len(job["execution_ids"].([]any)) != 0 ||
				len(job["component_workspaces"].([]any)) != 0 || len(job["artifact_ids"].([]any)) != 0 {
				t.Fatal("WebKit was not skipped before dispatch")
			}
			continue
		}
		if len(attempts) != 1 || engine == "firefox" && job["error_code"] != "ASSERTION_FAILED" {
			t.Fatalf("missing attempt or assertion evidence for %s", engine)
		}
		attempt := attempts[0].(map[string]any)
		if attempt["state"] != job["state"] || attempt["cleanup"].(map[string]any)["state"] != "completed" ||
			attempt["observed_browsers"].([]any)[0].(map[string]any)["engine"] != engine {
			t.Fatalf("mismatched observation or cleanup for %s", engine)
		}
	}
	t.Log("PE-037 PostgreSQL and guest fixture: chromium=passed firefox=failed webkit=skipped(FAIL_FAST, zero attempts), all_passed=false")
}
