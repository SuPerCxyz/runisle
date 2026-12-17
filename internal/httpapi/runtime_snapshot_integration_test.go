package httpapi

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type httpSnapshotFixture struct {
	runtime.Provider
	instance runtime.Instance
	ref      runtime.Ref
	reclaims int
	snapshot runtime.NativeSnapshot
}

func (*httpSnapshotFixture) Kind() string                      { return runtime.NativeKind }
func (*httpSnapshotFixture) Fingerprint() string               { return "http-native-snapshot" }
func (*httpSnapshotFixture) VerifyScope(context.Context) error { return nil }
func (*httpSnapshotFixture) AllowsFullSnapshot() bool          { return true }
func (f *httpSnapshotFixture) Create(_ context.Context, req runtime.CreateRequest) (runtime.Instance, error) {
	f.ref = runtime.Ref{ID: req.CreationKey, CreationKey: req.CreationKey}
	f.instance = runtime.Instance{ID: req.CreationKey, State: "running", CPUCount: 1, MemoryMB: 192, EndAt: time.Now().Add(req.Timeout - time.Second)}
	return f.instance, nil
}
func (f *httpSnapshotFixture) Get(_ context.Context, ref runtime.Ref) (runtime.Instance, error) {
	if ref != f.ref {
		return runtime.Instance{}, &runtime.Error{Code: "PROVIDER_NOT_FOUND", Status: 404}
	}
	return f.instance, nil
}
func (*httpSnapshotFixture) Probe(context.Context, runtime.Ref, string) (runtime.Readiness, error) {
	return runtime.Readiness{GuestAgentReady: true, BuildVerified: true}, nil
}
func (f *httpSnapshotFixture) Hibernate(_ context.Context, ref runtime.Ref, id string) (runtime.NativeSnapshot, error) {
	f.instance.State = "stopped"
	asset := runtime.SnapshotArtifact{Size: 1024, SHA256: strings.Repeat("c", 64)}
	f.snapshot = runtime.NativeSnapshot{ID: id, Source: ref, Host: f.Fingerprint(), Release: runtime.NativeFirecrackerVersion, Format: "11.0.0",
		BuildRef: "sha256:" + strings.Repeat("b", 64), Memory: asset, State: asset, WorkDisk: asset}
	return f.snapshot, nil
}
func (f *httpSnapshotFixture) GetSnapshot(context.Context, runtime.Ref, string) (runtime.NativeSnapshot, error) {
	return f.snapshot, nil
}
func (f *httpSnapshotFixture) RestoreSnapshot(_ context.Context, _ string, req runtime.CreateRequest) (runtime.Instance, error) {
	f.ref = runtime.Ref{ID: req.CreationKey, CreationKey: req.CreationKey}
	f.instance.ID, f.instance.State = req.CreationKey, "running"
	return f.instance, nil
}

func (f *httpSnapshotFixture) ReclaimSnapshot(_ context.Context, in runtime.SnapshotReclaim) error {
	f.reclaims++
	if f.reclaims == 1 || !strings.HasPrefix(in.Consumer, "restore-") {
		return &runtime.Error{Code: "SNAPSHOT_UNVERIFIED", Status: 409}
	}
	return nil
}

func TestPostgresSnapshotRESTMCP(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	actor, token, err := server.Service.Bootstrap(ctx, platform.NewID("snapshot"), "Native Runtime", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Service.Bootstrap(ctx, platform.NewID("foreign"), "Foreign Tenant", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	host := &httpSnapshotFixture{}
	if err := server.Service.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: actor.TenantID, InstanceID: "snapshot-host", TemplateRevisionID: "snap-build",
		BuildRef: "sha256:" + strings.Repeat("b", 64), BuildMarkerSHA256: strings.Repeat("a", 64), Provider: host}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	member, err := server.Service.CreateUser(ctx, platform.Command{Actor: actor, Key: "member", RequestID: platform.NewID("req")}, "Project owner", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, memberToken, err := server.Service.IssueKey(ctx, platform.Command{Actor: actor, Key: "member-key", RequestID: platform.NewID("req")},
		member.ID, "Project owner", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", memberToken, "project", 0, map[string]any{"name": "Native Snapshots"}, 201)
	created := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "create", 0, map[string]any{"project_id": project["project_id"], "template_id": "snap-build"}, 202)
	requireRuntimeOperation(t, server, token, created)
	id := created["resource_id"].(string)
	box := "/api/v1/sandboxes/" + id
	original := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	requestJSON(t, server, "POST", box+"/hibernate", token, "stale", 90000, map[string]any{}, 409)
	adminClient := connectMCP(t, ctx, mcpHTTP(server, token), "2025-11-25")
	sleep := callMCP(t, ctx, adminClient, "sandbox_hibernate", map[string]any{"sandbox_id": id, "idempotency_key": "hibernate"}, "accepted", "")
	hibernate := requestJSON(t, server, "POST", box+"/hibernate", token, "hibernate", 0, map[string]any{}, 202)
	if sleep["operation_id"] != hibernate["operation_id"] {
		t.Fatal("REST issued a second hibernate")
	}
	requireRuntimeOperation(t, server, token, hibernate)
	logs := requestJSON(t, server, "GET", box+"/logs?source=lifecycle", token, "", 0, nil, 200)
	matched := false
	for _, raw := range logs["items"].([]any) {
		event := raw.(map[string]any)
		if event["operation_id"] == hibernate["operation_id"] && event["type"] == "sandbox.hibernate_native" {
			matched = true
		}
	}
	if !matched {
		t.Fatal("lifecycle log omitted the actual Native hibernation operation")
	}
	requestJSON(t, server, "GET", box+"/snapshots", outsider, "", 0, nil, 404)
	list := requestJSON(t, server, "GET", box+"/snapshots?limit=1", token, "", 0, nil, 200)
	items := list["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["state"] != "ready" {
		t.Fatalf("snapshot listing: %v", list)
	}
	memberClient := connectMCP(t, ctx, mcpHTTP(server, memberToken), "2025-11-25")
	for _, toolset := range []struct {
		session *mcp.ClientSession
		allowed bool
	}{{adminClient, true}, {memberClient, false}} {
		tools, err := toolset.session.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, tool := range tools.Tools {
			found = found || tool.Name == "sandbox_snapshot_restore"
		}
		if found != toolset.allowed {
			t.Fatalf("unexpected restore tool discovery, allowed=%t", toolset.allowed)
		}
	}
	snapshotID := items[0].(map[string]any)["snapshot_id"]
	target := box + "/snapshots/" + snapshotID.(string)
	reclaim := func(auth, key string, want int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "DELETE", server.URL+target, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+auth)
		req.Header.Set("Idempotency-Key", key)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("reclaim %s status %d wanted %d", key, res.StatusCode, want)
		}
	}
	requestJSON(t, server, "DELETE", target, token, "unexpected-body", 0, nil, 400)
	reclaim(token, "unconsumed", 409)
	reclaim(outsider, "other", 404)
	const history = "/api/v1/sandbox-snapshots"
	for _, who := range []string{memberToken, outsider} {
		assertEmptySnapshotPage(t, requestJSON(t, server, "GET", history, who, "", 0, nil, 200))
	}
	requestJSON(t, server, "GET", history, "", "", 0, nil, 401)
	for _, query := range []string{"?limit=0", "?limit=201", "?limit=2&limit=3", "?cursor=%2F", "?sandbox_id=x"} {
		requestJSON(t, server, "GET", history+query, token, "", 0, nil, 400)
	}
	first := requestJSON(t, server, "GET", history, token, "", 0, nil, 200)["items"].([]any)[0].(map[string]any)
	if first["snapshot_id"] != snapshotID || first["sandbox_id"] != id || first["project_id"] != project["project_id"] ||
		first["project_name"] != "Native Snapshots" || first["kind"] != "vm_full" || first["state"] != "ready" ||
		first["size_bytes"] != float64(3072) || first["artifact_manifest_id"] != snapshotID || len(first) != 14 || first["can_reclaim"] != false || first["reclaim_blocked_reason"] != "NOT_CONSUMED" {
		t.Fatal("snapshot history did not match scoped snapshot")
	}
	if _, err := time.Parse(time.RFC3339Nano, first["created_at"].(string)); err != nil {
		t.Fatal(err)
	}
	if len(items[0].(map[string]any)) != 8 {
		t.Fatal("scoped snapshot shape changed")
	}
	callMCP(t, ctx, adminClient, "sandbox_snapshot_list", map[string]any{"sandbox_id": id}, "ok", "")
	callMCP(t, ctx, memberClient, "sandbox_snapshot_list", map[string]any{"sandbox_id": id}, "error", "NOT_FOUND")
	requestJSON(t, server, "POST", box+"/restore", memberToken, "forbidden", 0,
		map[string]any{"snapshot_id": snapshotID, "approval_token": "fabricated"}, 404)
	callMCP(t, ctx, memberClient, "sandbox_snapshot_restore", map[string]any{
		"sandbox_id": id, "snapshot_id": snapshotID, "idempotency_key": "forbidden", "approval_token": "fabricated",
	}, "error", "FORBIDDEN")
	if halted := requestJSON(t, server, "GET", box, token, "", 0, nil, 200); halted["state"] != "HIBERNATED" {
		t.Fatalf("denied restore changed sandbox state: %v", halted["state"])
	}
	restored := callMCP(t, ctx, adminClient, "sandbox_snapshot_restore", map[string]any{
		"sandbox_id": id, "snapshot_id": snapshotID, "idempotency_key": "wake",
	}, "accepted", "")
	requireRuntimeOperation(t, server, token, restored)
	replay := requestJSON(t, server, "POST", box+"/restore", token, "wake", 0, map[string]any{"snapshot_id": snapshotID}, 202)
	if replay["operation_id"] != restored["operation_id"] {
		t.Fatal("REST and MCP restore returned different operations")
	}
	state := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	if state["guest_agent_ready"] != true || state["incarnation_id"] == original["incarnation_id"] {
		t.Fatalf("restore readiness: %v", state)
	}
	reclaim(token, "in-use", 409)
	sleep = callMCP(t, ctx, adminClient, "sandbox_hibernate", map[string]any{"sandbox_id": id, "idempotency_key": "hibernate-again"}, "accepted", "")
	requireRuntimeOperation(t, server, token, sleep)
	wake := callMCP(t, ctx, adminClient, "sandbox_unhibernate", map[string]any{"sandbox_id": id, "idempotency_key": "wake-again"}, "accepted", "")
	requireRuntimeOperation(t, server, token, wake)
	ready := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	if ready["guest_agent_ready"] != true || ready["incarnation_id"] == state["incarnation_id"] {
		t.Fatal("unhibernate did not authorize a fresh incarnation")
	}

	// More than one sandbox, two consumed records on a deleted source, and
	// another user's record in the same tenant must paginate independently.
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	update := func(stmt string, args ...any) {
		t.Helper()
		tag, err := db.Exec(ctx, stmt, args...)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("snapshot fixture: %v %v", tag, err)
		}
	}
	update("UPDATE runtime_sandboxes SET state='DELETED', desired_state='DELETED' WHERE tenant_id=$1 AND id=$2", actor.TenantID, id)
	reclaim(memberToken, "other", 404)
	reclaim(token, "unverified", 503)
	reclaim(token, "unverified", 503)
	if host.reclaims != 1 {
		t.Fatal("failed receipt retried on replay")
	}
	reclaimed := callMCP(t, ctx, adminClient, "sandbox_snapshot_reclaim", map[string]any{"sandbox_id": id, "snapshot_id": snapshotID, "idempotency_key": "retry"}, "ok", "")
	if reclaimed["reclaim_state"] != "reclaimed" || reclaimed["state"] != "consumed" {
		t.Fatal("missing history")
	}
	reclaim(token, "retry", 200)
	reclaim(token, "success", 200)
	if host.reclaims != 2 {
		t.Fatal("repeated physical reclamation")
	}
	capture := func(key, auth string, projectID any) string {
		t.Helper()
		op := requestJSON(t, server, "POST", "/api/v1/sandboxes", auth, key, 0, map[string]any{"project_id": projectID, "template_id": "snap-build", "name": key}, 202)
		requireRuntimeOperation(t, server, auth, op)
		source := op["resource_id"].(string)
		hib := requestJSON(t, server, "POST", "/api/v1/sandboxes/"+source+"/hibernate", auth, key+"-hibernate", 0, map[string]any{}, 202)
		requireRuntimeOperation(t, server, auth, hib)
		return source
	}
	second := capture("another", token, project["project_id"])
	otherProject := requestJSON(t, server, "POST", "/api/v1/projects", token, "private", 0, map[string]any{"name": "Private snapshots"}, 201)["project_id"]
	update("INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,'editor')", actor.TenantID, otherProject, member.ID)
	memberBox := capture("member-box", memberToken, otherProject)
	requestJSON(t, server, "GET", "/api/v1/sandboxes/"+memberBox+"/snapshots", token, "", 0, nil, 403)
	seen := map[string]bool{}
	cursor := ""
	historical := 0
	for n := 0; n < 3; n++ {
		page := requestJSON(t, server, "GET", history+"?limit=1&cursor="+cursor, token, "", 0, nil, 200)
		rows := page["items"].([]any)
		if len(rows) != 1 {
			t.Fatalf("page %d rows=%d", n, len(rows))
		}
		row := rows[0].(map[string]any)
		key := row["snapshot_id"].(string)
		if seen[key] || row["project_id"] != project["project_id"] {
			t.Fatal("duplicate or foreign row")
		}
		seen[key] = true
		switch row["sandbox_id"] {
		case id:
			historical++
			if row["state"] != "consumed" {
				t.Fatal("consumed history omitted")
			}
		case second:
			if row["sandbox_name"] != "another" || row["state"] != "ready" {
				t.Fatal("wrong source")
			}
		default:
			t.Fatal("non-owner record exposed")
		}
		if n < 2 && page["next_cursor"] != key || n == 2 && page["next_cursor"] != nil {
			t.Fatal("incorrect history pagination")
		}
		cursor = key
	}
	if historical != 2 || !seen[snapshotID.(string)] {
		t.Fatal("history incomplete")
	}
	update("UPDATE projects SET state='archived' WHERE tenant_id=$1 AND id=$2", actor.TenantID, otherProject)
	own := requestJSON(t, server, "GET", history, memberToken, "", 0, nil, 200)["items"].([]any)
	if len(own) != 1 || own[0].(map[string]any)["sandbox_id"] != memberBox {
		t.Fatal("archived readable project mismatch")
	}
	update("DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3", actor.TenantID, otherProject, member.ID)
	assertEmptySnapshotPage(t, requestJSON(t, server, "GET", history, memberToken, "", 0, nil, 200))
}

func assertEmptySnapshotPage(t *testing.T, page map[string]any) {
	t.Helper()
	if len(page["items"].([]any)) != 0 || page["next_cursor"] != nil {
		t.Fatal("unexpected visible snapshots")
	}
}
