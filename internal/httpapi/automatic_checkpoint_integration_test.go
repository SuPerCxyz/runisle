package httpapi

import (
	"archive/tar"
	"context"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type expiryWorkspaceFixture struct {
	*checkpointGuestFixture
	attachment runtime.NativeWorkspaceOwner
}

func (f *expiryWorkspaceFixture) Create(ctx context.Context, r runtime.CreateRequest) (runtime.Instance, error) {
	f.mu.Lock()
	if r.NativeWorkspace != nil {
		f.attachment = *r.NativeWorkspace
	}
	f.mu.Unlock()
	return f.taskGuestFixture.Create(ctx, r)
}
func (f *expiryWorkspaceFixture) StopAtDeadline(ctx context.Context, r runtime.Ref) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.instances[r.ID]
	b.State = "stopped"
	b.WorkspaceRecovery = &runtime.NativeWorkspaceRecovery{ID: r.ID, Size: 4096, PreservedAt: time.Now().UTC(), NativeWorkspaceOwner: f.attachment}
	f.instances[r.ID] = b
	return nil
}
func TestPostgresAutomaticCheckpointRecovery(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 38*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("expiry"), "Automatic checkpoint", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &expiryWorkspaceFixture{checkpointGuestFixture: newCheckpointGuestFixture(t)}
	var captures atomic.Int32
	blocked := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	fixture.afterCapture = func(ctx context.Context, ref runtime.Ref) error {
		switch captures.Add(1) {
		case 3:
			close(blocked)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
				return nil
			}
		}
		return nil
	}
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "expiry-fixture", TemplateRevisionID: "expiry-image",
		BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: fixture}); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	second := runFixtureWorker(ctx, server.Service)
	defer second()
	get := func(path string) map[string]any {
		t.Helper()
		return requestJSON(t, server, "GET", path, token, "", 0, nil, 200)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "p", 0, map[string]string{"name": "Auto-save"}, 201)
	ws := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "w", 0, map[string]any{"project_id": project["project_id"], "name": "Live", "base_revision": project["project_revision_manifest_id"]}, 201)
	workspace := "/api/v1/workspaces/" + ws["workspace_id"].(string)
	op := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "launch", 0, map[string]any{
		"project_id": project["project_id"], "template_id": "expiry-image", "workspace_ids": []any{ws["workspace_id"]},
	}, 202)
	requireRuntimeOperation(t, server, token, op)
	path := "/api/v1/sandboxes/" + op["resource_id"].(string)
	ready := func() map[string]any { return get(path + "/readiness") }
	if ready()["checkpoint_before_delete"] != true {
		t.Fatal("checkpoint policy not enabled")
	}
	fixture.mu.Lock()
	providerID := get(path)["provider_sandbox_id"].(string)
	root := fixture.roots[providerID]
	fixture.mu.Unlock()
	if err := root.WriteFile("marker", []byte("saved\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(".env", []byte("excluded\n"), 0600); err != nil {
		t.Fatal(err)
	}
	schedule := func(key string, seconds int, enabled bool) {
		t.Helper()
		deadline := time.Now().Add(time.Duration(seconds) * time.Second).UTC()
		requestJSON(t, server, "PATCH", path+"/lifecycle-policy", token, key, int(get(path)["version"].(float64)), map[string]any{"policy": map[string]any{"delete_at": deadline, "checkpoint_before_delete": enabled}}, 200)
	}
	baseline := get(workspace)
	activity := ready()["runtime_budget"].(map[string]any)["last_activity_at"]
	schedule("off", 14, false)
	if ready()["checkpoint_before_delete"] != false {
		t.Fatal("policy was not persisted")
	}
	schedule("first", 14, true)
	waitMatrixCondition(t, ctx, func() bool { return get(workspace)["last_checkpoint_id"] != baseline["last_checkpoint_id"] })
	applied := get(workspace)
	cp := applied["last_checkpoint_id"]
	if cp == nil || captures.Load() != 1 || applied["checkpoint_generation"] != applied["current_generation"] || applied["save_state"] != "idle" {
		t.Fatal("checkpoint not published once")
	}
	schedule("unchanged", 13, true)
	waitMatrixCondition(t, ctx, func() bool { return captures.Load() >= 2 && get(workspace)["save_state"] == "idle" })
	if v := get(workspace); v["last_checkpoint_id"] != cp || v["version"] != applied["version"] || ready()["runtime_budget"].(map[string]any)["last_activity_at"] != activity {
		t.Fatal("unchanged capture altered the checkpoint or refreshed idle")
	}
	if err := root.WriteFile("marker", []byte("unsaved\n"), 0644); err != nil {
		t.Fatal(err)
	}
	schedule("blocked", 5, true)
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("save was not scheduled")
	}
	if get(workspace)["save_state"] != "saving" {
		t.Fatal("in-flight save was hidden")
	}
	requestJSON(t, server, "POST", workspace+"/checkpoints", token, "manual", int(applied["version"].(float64)), map[string]any{"include_untracked": true, "target_durability": "host_local"}, 409)
	waitMatrixCondition(t, ctx, func() bool { return get(path)["state"] == "DELETED" })
	evidence, ok := ready()["hard_expiry"].(map[string]any)
	if !ok || evidence["save_state"] != "failed" || evidence["reason_code"] != "SAVE_FAILED_RETAINED" || evidence["last_checkpoint_id"] != cp || evidence["unconfirmed_since"] == nil || evidence["unconfirmed_until"] == nil || evidence["native_recovery"] == nil || evidence["unconfirmed_generation"] != nil {
		t.Fatalf("unexpected recovery evidence %v", evidence)
	}
	final := get(workspace)
	if final["last_checkpoint_id"] != cp || final["save_state"] != "failed" || final["durability"] != "saved_local" || final["checkpoint_error"] == nil || final["unconfirmed_since"] != evidence["unconfirmed_since"] || final["unconfirmed_until"] != evidence["unconfirmed_until"] {
		t.Fatalf("expiry evidence mismatch (receipt kept=%t save=%v durability=%v code=%v), since %v/%v, until %v/%v", final["last_checkpoint_id"] == cp, final["save_state"], final["durability"], final["checkpoint_error"], final["unconfirmed_since"], evidence["unconfirmed_since"], final["unconfirmed_until"], evidence["unconfirmed_until"])
	}
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	result := callMCP(t, ctx, client, "workspace_get", map[string]any{"workspace_id": ws["workspace_id"]}, "ok", "")
	if result["save_state"] != "failed" || result["last_checkpoint_id"] != cp {
		t.Fatal("MCP lost recovery state")
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM workspace_checkpoints WHERE tenant_id=$1 AND workspace_id=$2`, owner.TenantID, ws["workspace_id"]).Scan(&count); err != nil || count != 2 {
		t.Fatalf("unexpected checkpoint count %d, %v", count, err)
	}
	// PE-042. Verify the stopped Guest's only unconfirmed bytes and the last
	// completed checkpoint independently, including its filtered contents.
	observed, err := fixture.Get(ctx, runtime.Ref{ID: providerID, CreationKey: providerID})
	if err != nil || observed.State != "stopped" || observed.WorkspaceRecovery == nil || observed.WorkspaceRecovery.WorkspaceID != ws["workspace_id"] {
		t.Fatal("PE-042 compute still active or retained reference lost", err)
	}
	if data, err := root.ReadFile("marker"); err != nil || string(data) != "unsaved\n" {
		t.Fatal("PE-042 current bytes were discarded", err)
	}
	resp := rawRequest(t, server, "POST", workspace+"/exports", token, []byte(`{"format":"tar","checkpoint_id":"`+cp.(string)+`"}`), 200)
	defer resp.Body.Close()
	stream := tar.NewReader(resp.Body)
	entry, err := stream.Next()
	if err != nil || entry.Name != "marker" {
		t.Fatal("PE-042 previous checkpoint unreadable", err)
	}
	data, err := io.ReadAll(stream)
	if err != nil || string(data) != "saved\n" {
		t.Fatal("PE-042 previous checkpoint bytes changed", err)
	}
	if _, err = stream.Next(); err != io.EOF {
		t.Fatal("PE-042 previous checkpoint contains unexpected files", err)
	}
	t.Log("PE-042 stopped receipt + preserved current bytes + previous saved_local tar verified independently")
	var retained int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND action='workspace.recovery' AND outcome='SAVE_FAILED_RETAINED'`, owner.TenantID).Scan(&retained); err != nil || retained != 1 {
		t.Fatal("recovery reason missing from audit")
	}
}

func (*expiryWorkspaceFixture) AllowsGracefulStop() bool { return true }

func (f *expiryWorkspaceFixture) GracefulStop(ctx context.Context, ref runtime.Ref) error {
	return f.StopAtDeadline(ctx, ref)
}

// Use the original key to start the Guest and a second, longer-lived key for
// policy control. The scheduler must not borrow that second credential.
func TestPostgresIdleCheckpointAuthorization(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	for _, action := range []string{"stop", "delete"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			server, _ := startMCPTest(t, ctx, dsn)
			actor, token, err := server.Bootstrap(ctx, platform.NewID("expiry"), "Idle checkpoint", "Owner")
			if err != nil {
				t.Fatal(err)
			}
			fixture := &expiryWorkspaceFixture{checkpointGuestFixture: newCheckpointGuestFixture(t)}
			captureDeadline := make(chan time.Time, 1)
			fixture.afterCapture = func(call context.Context, ref runtime.Ref) error {
				deadline, _ := call.Deadline()
				select {
				case captureDeadline <- deadline:
				default:
				}
				if action == "stop" {
					<-call.Done()
					return call.Err()
				}
				return nil
			}
			if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: actor.TenantID, InstanceID: "idle-fixture", TemplateRevisionID: "idle-image", BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: fixture}); err != nil {
				t.Fatal(err)
			}
			stop := runFixtureWorker(ctx, server.Service)
			defer stop()
			project := requestJSON(t, server, "POST", "/api/v1/projects", token, "p", 0, map[string]string{"name": "Idle policy"}, 201)
			ws := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "w", 0, map[string]any{"project_id": project["project_id"], "name": "Retained", "base_revision": project["project_revision_manifest_id"]}, 201)
			launch := token
			until := time.Now().UTC().Add(7 * time.Second).Truncate(time.Microsecond)
			timeout := 6
			if action == "stop" {
				_, launch, err = server.IssueKey(ctx, platform.Command{Actor: actor, Key: platform.NewID("key"), RequestID: platform.NewID("req")}, actor.UserID, "Short launch key", until)
				if err != nil {
					t.Fatal(err)
				}
				timeout = 10
			}
			op := requestJSON(t, server, "POST", "/api/v1/sandboxes", launch, "launch", 0, map[string]any{"project_id": project["project_id"], "template_id": "idle-image", "workspace_ids": []any{ws["workspace_id"]}}, 202)
			requireRuntimeOperation(t, server, token, op)
			path := "/api/v1/sandboxes/" + op["resource_id"].(string)
			get := func(path string) map[string]any {
				t.Helper()
				return requestJSON(t, server, "GET", path, token, "", 0, nil, 200)
			}
			b := get(path)
			baseline := get("/api/v1/workspaces/" + ws["workspace_id"].(string))["last_checkpoint_id"]
			if baseline == nil {
				t.Fatal("launch did not create a baseline")
			}
			fixture.mu.Lock()
			root := fixture.roots[b["provider_sandbox_id"].(string)]
			fixture.mu.Unlock()
			if err := root.WriteFile("unsaved", []byte("attempt"), 0644); err != nil {
				t.Fatal(err)
			}
			requestJSON(t, server, "PATCH", path+"/lifecycle-policy", token, "idle", int(b["version"].(float64)), map[string]any{"policy": map[string]any{"idle_timeout_seconds": timeout, "idle_action": action}}, 200)
			select {
			case deadline := <-captureDeadline:
				if deadline.IsZero() || action == "stop" && deadline.After(until) {
					t.Fatal("guest capture outlived the issuing key")
				}
			case <-ctx.Done():
				t.Fatal("idle expiry did not start a checkpoint")
			}
			terminal := "DELETED"
			if action == "stop" {
				terminal = "STOPPED"
			}
			waitMatrixCondition(t, ctx, func() bool { return get(path)["state"] == terminal })
			evidence, ok := get(path + "/readiness")["hard_expiry"].(map[string]any)
			if !ok || evidence["reason"] != "idle_timeout_seconds" || evidence["idle_action"] != action || evidence["unconfirmed_until"] == nil {
				t.Fatal("idle deadline evidence missing")
			}
			result := get("/api/v1/workspaces/" + ws["workspace_id"].(string))
			if action == "stop" {
				if evidence["save_state"] != "failed" || evidence["reason_code"] != "SAVE_FAILED_RETAINED" || result["last_checkpoint_id"] != baseline {
					t.Fatal("expired key published a save or failed to retain original data")
				}
			} else if evidence["save_state"] != "idle" || result["last_checkpoint_id"] == baseline {
				t.Fatal("idle deletion missed the last capture")
			}
		})
	}
}
