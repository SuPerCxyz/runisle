package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"runisle/internal/platform"
	"runisle/internal/runtime"
)

// Simulate an idempotent Host that committed one disk, but whose replies
// don't reach the worker until an authorized receipt lookup after restart.
type lostDiskReceipt struct {
	*volumeFixture
	writes, observations int
}

func (f *lostDiskReceipt) Volume(_ context.Context, r runtime.VolumeRequest) (runtime.VolumeReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.ObserveOnly {
		f.observations++
		return f.records[r.VolumeID], nil
	}
	if _, exists := f.records[r.VolumeID]; !exists {
		f.writes++
		f.records[r.VolumeID] = runtime.VolumeReceipt{VolumeID: r.VolumeID, SizeMiB: r.SizeMiB, FilesystemID: r.FilesystemID}
	}
	return runtime.VolumeReceipt{}, &runtime.Error{Code: "PROVIDER_UNAVAILABLE", Message: "The Host receipt was lost.", Uncertain: true, Status: 503}
}

func TestPostgresRetryLostVolumeReceipt(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, admin, err := server.Bootstrap(ctx, platform.NewID("operation"), "Recovery", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	guest := &lostDiskReceipt{volumeFixture: &volumeFixture{
		powerFixture: &powerFixture{sessionRuntimeFixture: &sessionRuntimeFixture{&taskGuestFixture{instances: map[string]runtime.Instance{}, roots: map[string]*os.Root{}, staging: t.TempDir()}}},
		records:      map[string]runtime.VolumeReceipt{},
	}}
	binding := platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "receipt-host", TemplateRevisionID: "receipt-template",
		BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: guest}
	if err := server.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	const prefix = "/api/v1"
	member := requestJSON(t, server, "POST", prefix+"/users", admin, "member", 0, map[string]any{"name": "Member", "role": "member"}, 201)
	issued := requestJSON(t, server, "POST", prefix+"/api-keys", admin, "issue", 0, map[string]any{
		"name": "dispatch", "user_id": member["user_id"], "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}, 201)
	token := issued["token"].(string)
	op := requestJSON(t, server, "POST", prefix+"/volumes", token, "create", 0, map[string]any{"name": "Recovery disk", "size_mb": 64}, 202)
	id := op["operation_id"].(string)
	path := prefix + "/operations/" + id
	disk := prefix + "/volumes/" + op["resource_id"].(string)
	get := func(path string) map[string]any {
		t.Helper()
		return requestJSON(t, server, "GET", path, admin, "", 0, nil, 200)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer func() { stop() }()
	waitRuntimeOperation(t, server, admin, op, "failed")
	stop()
	failed := get(path)
	version := int(failed["version"].(float64))
	if failed["error_code"] != "PROVIDER_UNAVAILABLE" || get(disk)["state"] != "uncertain" {
		t.Fatal("lost receipt did not retain the disk")
	}
	if v := requestJSON(t, server, "POST", path+"/retry", token, "stale", version-1, nil, 409); v["code"] != "STALE_VERSION" {
		t.Fatal("missing typed CAS error")
	}
	retry := func() map[string]any {
		return requestJSON(t, server, "POST", path+"/retry", token, "recover", version, nil, 202)
	}
	pending := retry()
	if pending["operation_id"] != id || pending["state"] != "pending" || retry()["version"] != pending["version"] {
		t.Fatal("retry replay changed the operation")
	}
	nextVersion := int(pending["version"].(float64))
	if v := requestJSON(t, server, "POST", path+"/cancel", token, "unsafe-cancel", nextVersion, nil, 409); v["code"] != "INVALID_STATE" {
		t.Fatal("lost receipt was treated as a fresh request")
	}
	if v := get(disk); v["state"] != "uncertain" || v["operation_id"] != id {
		t.Fatal("lost disk was released during retry")
	}
	requestJSON(t, server, "GET", "/metrics", token, "", 0, nil, 403)
	requestJSON(t, server, "GET", prefix+"/audit-logs", token, "", 0, nil, 403)
	requestJSON(t, server, "DELETE", prefix+"/api-keys/"+issued["api_key_id"].(string), admin, "revoke", 0, nil, 200)
	requestJSON(t, server, "POST", path+"/retry", token, "recover", version, nil, 401)
	// A replacement worker must recover from the durable record, with no
	// permission to issue a new write under a revoked credential.
	restarted, _ := startMCPTest(t, ctx, dsn)
	if err := restarted.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	stop = runFixtureWorker(ctx, restarted.Service)
	requireRuntimeOperation(t, restarted, admin, op)
	stop()
	if v := get(disk); v["state"] != "available" || v["operation_id"] != nil || guest.writes != 1 || guest.observations != 1 || len(guest.records) != 1 {
		t.Fatal("receipt recovery did not settle exactly one disk")
	}
	assertRecoveryViews(t, server, admin, token, id)
}

func assertRecoveryViews(t *testing.T, s *testServer, admin, token, id string) {
	t.Helper()
	get := func(path string) map[string]any {
		t.Helper()
		item := requestJSON(t, s, "GET", "/api/v1"+path, admin, "", 0, nil, 200)
		data, err := json.Marshal(item)
		if err != nil || bytes.Contains(data, []byte(token)) || bytes.Contains(data, []byte(admin)) {
			t.Fatal("sensitive observation payload")
		}
		return item
	}
	var retries, finishes int
	seen := map[string]bool{}
	next := "/audit-logs?limit=2"
	for page := 0; next != "" && page < 32; page++ {
		log := get(next)
		for _, entry := range log["items"].([]any) {
			item := entry.(map[string]any)
			key := item["audit_id"].(string)
			if seen[key] || item["request_id"] == "" {
				t.Fatal("invalid audit pagination")
			}
			seen[key] = true
			if item["resource_id"] == id && item["action"] == "operation.retry" {
				retries++
			}
			if item["resource_id"] == id && item["action"] == "operation.finished" && item["outcome"] == "succeeded" {
				finishes++
			}
		}
		next = ""
		if cursor, ok := log["next_cursor"].(string); ok {
			next = "/audit-logs?limit=2&cursor=" + cursor
		}
	}
	if next != "" || len(seen) < 4 || retries != 1 || finishes != 1 {
		t.Fatalf("audit mismatch, retries=%d finishes=%d", retries, finishes)
	}
	events := get("/events")
	retries, finishes = 0, 0
	for _, entry := range events["items"].([]any) {
		item := entry.(map[string]any)
		if item["operation_id"] != id {
			continue
		}
		if item["kind"] == "operation.retry" {
			retries++
		}
		if item["kind"] == "operation.finished" && item["state"] == "succeeded" {
			finishes++
		}
	}
	if retries != 1 || finishes != 1 {
		t.Fatal("outbox duplicated or dropped the recovery")
	}
	req, err := http.NewRequestWithContext(t.Context(), "GET", s.URL+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+admin)
	res, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	if err != nil || res.StatusCode != 200 || !bytes.Contains(data, []byte("runisle_operations{state=\"succeeded\"} 1\n")) || bytes.Contains(data, []byte(id)) || bytes.Contains(data, []byte(admin)) || bytes.Contains(data, []byte(token)) {
		t.Fatal("unexpected operations gauge or sensitive labels")
	}
}
