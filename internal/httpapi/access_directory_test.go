package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"runisle/internal/platform"
)

func TestPostgresAccessDirectory(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	s := startTestServer(t, ctx, dsn, openAPIRegistry(t), false, filepath.Join(t.TempDir(), "objects"))
	admin, token, err := s.Bootstrap(ctx, platform.NewID("tenant"), "Directory", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	other, outsider, err := s.Bootstrap(ctx, platform.NewID("tenant"), "Other", "Other admin")
	if err != nil {
		t.Fatal(err)
	}
	const users = "/api/v1/users"
	const keys = "/api/v1/api-keys"
	get := func(path, bearer string, status int) map[string]any {
		t.Helper()
		return requestJSON(t, s, http.MethodGet, path, bearer, "", 0, nil, status)
	}
	created := requestJSON(t, s, http.MethodPost, users, token, "new-member", 0, schema{"name": "Member", "role": "member"}, 201)
	id := created["user_id"].(string)
	if get(users+"/"+id, token, 200)["name"] != "Member" {
		t.Fatal("directory lookup failed")
	}
	get(users+"/"+id, outsider, 404)
	get(users+"?limit=201", token, 400)
	get(users+"?tenant_id="+other.TenantID, token, 400)
	get(keys+"?user_id="+id+"&user_id="+id, token, 400)
	get(keys+"?cursor=bad%20value", token, 400)
	page := get(users+"?limit=1", token, 200)
	if page["next_cursor"] != id || get(users+"?cursor="+id, token, 200)["items"].([]any)[0].(schema)["user_id"] != admin.UserID {
		t.Fatal("member pages did not follow creation order")
	}
	if len(get(users+"?cursor="+id, outsider, 200)["items"].([]any)) != 0 {
		t.Fatal("foreign cursor exposed membership")
	}
	input := schema{"user_id": id, "name": "Browser", "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}
	issued := requestJSON(t, s, http.MethodPost, keys, token, "key", 0, input, 201)
	memberToken := issued["token"].(string)
	keyID := issued["api_key_id"].(string)
	for _, path := range []string{users, users + "/" + id, keys, keys + "?user_id=" + id} {
		get(path, memberToken, 403)
	}
	foreign := get(keys+"?user_id="+id, outsider, 200)
	if len(foreign["items"].([]any)) != 0 {
		t.Fatal("foreign user filter disclosed credentials")
	}
	requestJSON(t, s, http.MethodDelete, keys+"/"+keyID, outsider, "foreign-revoke", 0, nil, 404)
	page = get(keys+"?limit=1", token, 200)
	key := page["items"].([]any)[0].(schema)
	if page["next_cursor"] != keyID || key["user_id"] != id || key["state"] != "active" || key["current"] != false || key["role"] != "member" {
		t.Fatal("invalid first key page")
	}
	for _, field := range []string{"token", "key_hash", "hash", "resolver_ref"} {
		if _, exists := key[field]; exists {
			t.Fatalf("credential material exposed by %s", field)
		}
	}
	own := get(keys+"?cursor="+keyID, token, 200)["items"].([]any)[0].(schema)
	if own["current"] != true || own["api_key_id"] != admin.KeyID {
		t.Fatal("current credential not marked")
	}
	get(keys+"?cursor="+keyID, outsider, 200)
	path := users + "/" + id + "/membership"
	requestJSON(t, s, http.MethodPatch, path, token, "promote", 1, schema{"role": "admin"}, 200)
	cached, err := s.Authenticate(ctx, memberToken)
	if err != nil || cached.Role != "admin" {
		t.Fatal("promotion did not take effect")
	}
	get(keys, memberToken, 200)
	requestJSON(t, s, http.MethodPatch, path, token, "stale", 1, schema{"role": "viewer"}, 409)
	requestJSON(t, s, http.MethodPatch, path, token, "demote", 2, schema{"role": "viewer"}, 200)
	get(keys, memberToken, 403)
	if _, err := s.ListAPIKeys(ctx, cached, "", "", 10); err == nil {
		t.Fatal("cached role authorized credential enumeration")
	}

	// Sign and revoke against the same membership. A credential issued before
	// revocation must be invalidated and cannot revive after reactivation.
	var wg sync.WaitGroup
	var racing string
	var issueErr, roleErr error
	wg.Go(func() {
		_, racing, issueErr = s.IssueKey(ctx, platform.Command{Actor: admin, RequestID: "issue", Key: "race-key"}, id, "Race", time.Now().Add(time.Hour))
	})
	wg.Go(func() {
		revoke := true
		_, roleErr = s.SetRole(ctx, platform.Command{Actor: admin, RequestID: "disable", Key: "race-disable"}, id, 3, "viewer", &revoke)
	})
	wg.Wait()
	var problem *platform.Error
	if roleErr != nil || issueErr != nil && (!errors.As(issueErr, &problem) || problem.Status != 404) {
		t.Fatalf("unexpected race outcome: %v / %v", roleErr, issueErr)
	}
	requestJSON(t, s, http.MethodPost, keys, token, "denied-after-revoke", 0, input, 404)
	requestJSON(t, s, http.MethodPatch, path, token, "restore", 4, schema{"role": "viewer", "revoked": false}, 200)
	get("/api/v1/me", memberToken, 401)
	if racing != "" {
		get("/api/v1/me", racing, 401)
	}
	for _, item := range get(keys+"?user_id="+id, token, 200)["items"].([]any) {
		if item.(schema)["state"] != "revoked" {
			t.Fatal("restoration re-enabled an older credential")
		}
	}
	until := time.Now().UTC().Add(1100 * time.Millisecond)
	input["expires_at"] = until.Format(time.RFC3339Nano)
	short := requestJSON(t, s, http.MethodPost, keys, token, "short", 0, input, 201)
	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(time.Until(until) + 50*time.Millisecond):
	}
	get("/api/v1/me", short["token"].(string), 401)
	if get(keys+"?user_id="+id, token, 200)["items"].([]any)[0].(schema)["state"] != "expired" {
		t.Fatal("expired key appeared active")
	}
	audit := get("/api/v1/audit-logs", token, 200)
	data, err := json.Marshal(audit)
	if err != nil || bytes.Contains(data, []byte(memberToken)) || !bytes.Contains(data, []byte("key.issue")) || !bytes.Contains(data, []byte("user.role")) {
		t.Fatal("unexpected directory audit result")
	}
	quotaUser := requestJSON(t, s, http.MethodPost, users, token, "quota-member", 0, schema{"name": "Quota", "role": "member"}, 201)
	quotaID := quotaUser["user_id"].(string)
	if quotaUser["artifact_quota_bytes"] != float64(platform.DefaultArtifactQuotaBytes) ||
		get(users+"/"+quotaID, token, 200)["artifact_quota_bytes"] != float64(platform.DefaultArtifactQuotaBytes) {
		t.Fatal("default artifact quota missing", quotaUser)
	}
	quotaPath := users + "/" + quotaID + "/membership"
	updated := requestJSON(t, s, http.MethodPatch, quotaPath, token, "quota-set", 1, schema{"role": "member", "artifact_quota_bytes": 12345}, 200)
	if updated["artifact_quota_bytes"] != float64(12345) || updated["version"] != float64(2) {
		t.Fatal("artifact quota update failed", updated)
	}
	preserved := requestJSON(t, s, http.MethodPatch, quotaPath, token, "quota-preserve", 2, schema{"role": "viewer"}, 200)
	if preserved["artifact_quota_bytes"] != float64(12345) {
		t.Fatal("role-only update changed artifact quota", preserved)
	}
	requestJSON(t, s, http.MethodPatch, quotaPath, token, "quota-stale", 2, schema{"role": "viewer", "artifact_quota_bytes": 1}, 409)
	for _, invalid := range []int64{-1, platform.MaxArtifactQuotaBytes + 1} {
		requestJSON(t, s, http.MethodPatch, quotaPath, token, "quota-invalid-"+time.Now().Format("150405.000000"), 3,
			schema{"role": "viewer", "artifact_quota_bytes": invalid}, 400)
	}
}
