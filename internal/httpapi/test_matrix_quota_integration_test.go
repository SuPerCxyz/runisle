package httpapi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runisle/internal/platform"
)

func TestPostgresMatrixQuotas(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL instance")
	}
	ctx, stop := context.WithTimeout(t.Context(), 25*time.Second)
	defer stop()
	server := startTestServer(t, ctx, dsn, openAPIRegistry(t), false, filepath.Join(t.TempDir(), "objects"))
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Limits", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Other limits", "Other owner")
	if err != nil {
		t.Fatal(err)
	}
	member := requestJSON(t, server, "POST", "/api/v1/users", token, "member", 0, schema{"name": "Member", "role": "member"}, 201)
	key := requestJSON(t, server, "POST", "/api/v1/api-keys", token, "key", 0, schema{"user_id": member["user_id"], "name": "Member key", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)}, 201)
	memberToken := key["token"].(string)
	tenant := "/api/v1/tenants/" + owner.TenantID
	path := tenant + "/matrix-quota"
	get := func(path, bearer string, status int) schema {
		t.Helper()
		return requestJSON(t, server, "GET", path, bearer, "", 0, nil, status)
	}
	legacy := get(tenant, token, 200)
	if len(legacy) != 5 {
		t.Fatal("existing quota contract changed")
	}
	defaults := get(path, token, 200)
	if defaults["max_cells"] != float64(24) || defaults["parallelism_limit"] != float64(4) ||
		defaults["max_platform_attempts"] != float64(2) || defaults["timeout_seconds"] != float64(86400) || defaults["version"] != float64(1) {
		t.Fatalf("unexpected tenant matrix defaults: %v", defaults)
	}
	get(path, memberToken, 403)
	get(path, outside, 404)
	patch := schema{"max_cells": 12, "parallelism_limit": 2, "max_platform_attempts": 1, "timeout_seconds": 300}
	requestJSON(t, server, "PATCH", path, memberToken, "member", 1, patch, 403)
	requestJSON(t, server, "PATCH", path, outside, "outside", 1, patch, 404)
	for i, input := range []schema{{}, {"max_cells": 25}, {"max_cells": 0}, {"parallelism_limit": 5}, {"max_platform_attempts": 3}, {"timeout_seconds": 86401}, {"unknown": 2}} {
		requestJSON(t, server, "PATCH", path, token, fmt.Sprintf("bad-%d", i), 1, input, 400)
	}
	updated := requestJSON(t, server, "PATCH", path, token, "limits", 1, patch, 200)
	replay := requestJSON(t, server, "PATCH", path, token, "limits", 1, patch, 200)
	if updated["version"] != float64(2) || fmt.Sprint(updated) != fmt.Sprint(replay) || fmt.Sprint(updated) != fmt.Sprint(get(path, token, 200)) {
		t.Fatal("quota update was lost or replayed twice")
	}
	if got := requestJSON(t, server, "PATCH", path, token, "limits", 1, schema{"max_cells": 9}, 409); got["code"] != "IDEMPOTENCY_CONFLICT" {
		t.Fatal("quota accepted an idempotency key with different parameters")
	}
	if got := requestJSON(t, server, "PATCH", path, token, "stale", 1, patch, 409); got["code"] != "STALE_VERSION" {
		t.Fatal("stale quota update succeeded")
	}
	requestJSON(t, server, "PATCH", path, token, "partial", 2, schema{"max_cells": 9}, 200)
	current := get(path, token, 200)
	if current["version"] != float64(3) || current["max_cells"] != float64(9) || current["timeout_seconds"] != float64(300) ||
		fmt.Sprint(legacy) != fmt.Sprint(get(tenant, token, 200)) {
		t.Fatal("partial quota update affected other limits or legacy tenant version")
	}
	count, denied := 0, 0
	for _, raw := range get("/api/v1/audit-logs", token, 200)["items"].([]any) {
		entry := raw.(schema)
		if entry["action"] == "tenant.matrix_quota" {
			if entry["outcome"] == "denied" && entry["actor_id"] == member["user_id"] {
				denied++
				continue
			}
			count++
			if entry["resource_id"] != owner.TenantID || entry["actor_id"] != owner.UserID ||
				!strings.Contains(entry["outcome"].(string), "parallelism_limit=2 max_platform_attempts=1 timeout_seconds=300") {
				t.Fatal("quota audit missing the actor, tenant or effective limits")
			}
		}
	}
	if count != 2 || denied != 1 {
		t.Fatalf("wanted two committed and one denied audit event, got %d, %d", count, denied)
	}
}
