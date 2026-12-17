package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// Hold a real admin quota lock until a short-lived, supported preview has
// expired. Waiting for pg_blocking_pids proves that admission reached the lock.
func verifyExpiryDuringQuotaLock(t *testing.T, ctx context.Context, server *testServer, db *pgx.Conn, token, tenant, project string,
	preview func(string, string) schema) {
	t.Helper()
	const runs = "/api/v1/test-runs"
	counts := func() [4]int {
		var c [4]int
		err := db.QueryRow(ctx, `SELECT (SELECT count(*) FROM test_runs WHERE tenant_id=$1 AND project_id=$2),
			(SELECT count(*) FROM operations WHERE tenant_id=$1 AND project_id=$2 AND (kind='test.run' OR parent_test_operation_id IS NOT NULL)),
			(SELECT count(*) FROM workspaces WHERE tenant_id=$1 AND project_id=$2),
			(SELECT count(*) FROM runtime_sandboxes WHERE tenant_id=$1 AND project_id=$2)`, tenant, project).Scan(&c[0], &c[1], &c[2], &c[3])
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	before := counts()
	deadline := time.Now().UTC().Add(2 * time.Second)
	if _, err := db.Exec(ctx, `UPDATE browser_provider_probes SET result=jsonb_set(result,'{expires_at}',to_jsonb($2::text)) WHERE tenant_id=$1`,
		tenant, deadline.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	p := preview("lock-expiration", "162.0")
	if p["required_supported"] != float64(1) || p["expires_at"] != deadline.Format(time.RFC3339Nano) {
		t.Fatal("preflight did not bind the short-lived browser probe")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var pid int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM test_matrix_quotas WHERE tenant_id=$1 FOR UPDATE`, tenant).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	input := schema{"project_id": project, "preview_id": p["preview_id"], "expected_preview_sha256": p["preview_sha256"], "execution_policy": "require_all_supported"}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", server.URL+runs, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Idempotency-Key", "deadline-lock")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", `"1"`)
	result := make(chan error, 1)
	go func() {
		res, err := server.Client().Do(req)
		if err != nil {
			result <- err
			return
		}
		defer res.Body.Close()
		var response schema
		if err := json.NewDecoder(res.Body).Decode(&response); err != nil {
			result <- err
			return
		}
		if res.StatusCode != 409 || response["code"] != "PLAN_EXPIRED" {
			result <- fmt.Errorf("expired start after quota wait: HTTP %d, code %v", res.StatusCode, response["code"])
			return
		}
		result <- nil
	}()
	waitMatrixCondition(t, ctx, func() bool {
		var blocked bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if !time.Now().Before(deadline) {
			t.Fatal("no quota wait observed before expiry")
		}
		return blocked
	})
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(time.Until(deadline) + 10*time.Millisecond):
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"deadline-lock", "deadline-after"} {
		if got := requestJSON(t, server, "POST", runs, token, key, 1, input, 409); got["code"] != "PLAN_EXPIRED" {
			t.Fatal("replay accepted an expired preflight")
		}
	}
	if after := counts(); after != before {
		t.Fatalf("expired start allocated resources: %v -> %v", before, after)
	}
	t.Log("supported preview expired while the quota row was locked, same/new key denied with PLAN_EXPIRED, no run/operation/workspace/VM allocation")
}
