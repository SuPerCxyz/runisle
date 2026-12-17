package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

// Enqueue both requests against two different stopped instances while no worker
// runs, then use competing claimants so the receiver has to fence one request.
func TestPostgresAttachmentContention(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("power"), "Power", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	guest := &powerFixture{sessionRuntimeFixture: &sessionRuntimeFixture{&taskGuestFixture{instances: map[string]runtime.Instance{}, roots: map[string]*os.Root{}, staging: t.TempDir()}}}
	defer func() {
		guest.mu.Lock()
		defer guest.mu.Unlock()
		for _, r := range guest.roots {
			if err := r.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "power-host", TemplateRevisionID: "power-template",
		BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: guest}); err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]string{"name": "Contended workspace"}, 201)
	ws := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "workspace", 0, map[string]any{"project_id": project["project_id"], "name": "Saved files", "base_revision": project["project_revision_manifest_id"]}, 201)
	path := "/api/v1/workspaces/" + ws["workspace_id"].(string)
	saved := requestJSON(t, server, "POST", path+"/checkpoints", token, "save", 1, map[string]string{"target_durability": "host_local"}, 201)
	get := func(url string) map[string]any {
		t.Helper()
		return requestJSON(t, server, "GET", url, token, "", 0, nil, 200)
	}
	type candidate struct {
		sandbox, request, operation string
		version                     int
		err                         error
	}
	var boxes [2]candidate
	func() {
		stop := runFixtureWorker(ctx, server.Service)
		defer stop()
		for i := range boxes {
			name := fmt.Sprint(i)
			op := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "new-"+name, 0, map[string]any{"project_id": project["project_id"], "template_id": "power-template", "lifecycle_policy": map[string]any{"max_runtime_seconds": 90}}, 202)
			requireRuntimeOperation(t, server, token, op)
			id := op["resource_id"].(string)
			url := "/api/v1/sandboxes/" + id
			last := requestJSON(t, server, "POST", url+"/stop", token, "stop-"+name, 0, map[string]any{}, 202)
			requireRuntimeOperation(t, server, token, last)
			boxes[i] = candidate{sandbox: id, request: "attach-" + name, version: int(get(url)["version"].(float64))}
		}
	}()
	post := func(box *candidate) error {
		body := fmt.Sprintf(`{"sandbox_id":%q}`, box.sandbox)
		req, err := http.NewRequestWithContext(ctx, "POST", server.URL+path+"/attachments", strings.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", box.request)
		req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, box.version))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 202 {
			return fmt.Errorf("wanted accepted, got %d", resp.StatusCode)
		}
		var op platform.Operation
		if err := json.NewDecoder(resp.Body).Decode(&op); err != nil {
			return err
		}
		box.operation = op.ID
		return nil
	}
	start := make(chan struct{})
	answers := make(chan candidate, len(boxes))
	for _, box := range boxes {
		go func() {
			<-start
			box.err = post(&box)
			answers <- box
		}()
	}
	close(start)
	for i := range boxes {
		box := <-answers
		if box.err != nil {
			t.Fatal(box.err)
		}
		boxes[i] = box
	}
	if boxes[0].operation == boxes[1].operation || get(path + "/storage")["attachment_state"] != "detached" {
		t.Fatal("queued requests changed physical ownership")
	}
	first := runFixtureWorker(ctx, server.Service)
	second := runFixtureWorker(ctx, server.Service)
	defer first()
	defer second()
	winner, loser := "", ""
	for _, box := range boxes {
		endpoint := "/api/v1/operations/" + box.operation
		var op map[string]any
		waitMatrixCondition(t, ctx, func() bool {
			op = get(endpoint)
			return op["state"] == "failed" || op["state"] == "succeeded"
		})
		switch op["state"] {
		case "succeeded":
			if op["observed_mount_state"] != "materialized" {
				t.Fatal("winner lacks import receipt")
			}
			winner = box.sandbox
		case "failed":
			if op["error_code"] != "WORKSPACE_BUSY" {
				t.Fatalf("unexpected contention code %v", op["error_code"])
			}
			loser = box.sandbox
		}
		replay := box
		if post(&replay) != nil || replay.operation != box.operation {
			t.Fatal("replay started a second operation")
		}
	}
	if winner == "" || loser == "" || winner == loser {
		t.Fatal("contention did not elect one writer")
	}
	status := get(path + "/storage")
	if status["attachment_state"] != "materialized" || status["attached_sandbox_id"] != winner || get(path)["last_checkpoint_id"] != saved["checkpoint_id"] {
		t.Fatal("published writer or saved checkpoint differs")
	}
	if get("/api/v1/sandboxes/" + loser)["state"] != "STOPPED" {
		t.Fatal("losing guest was started")
	}
	guest.mu.Lock()
	count := len(guest.instances)
	guest.mu.Unlock()
	if count != 3 {
		t.Fatalf("two stopped guests and exactly one launch expected, got %d", count)
	}
	t.Log("two queued targets, two workers, one import receipt; loser fenced, replay kept original operation and checkpoint")

	// PE-044. Expiring the lease does not prove that the old Guest stopped.
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	tag, err := db.Exec(ctx, `UPDATE workspaces SET writer_expires_at=clock_timestamp()-interval '1 second'
		WHERE tenant_id=$1 AND id=$2 AND writer_id IS NOT NULL`, owner.TenantID, ws["workspace_id"])
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("expire writer: %v", err)
	}
	if get("/api/v1/sandboxes/" + winner + "/readiness")["workspace_ready"] != false || get(path + "/storage")["attachment_state"] != "unverified" {
		t.Fatal("expired writer without shutdown was reported ready")
	}
	version := int(get("/api/v1/sandboxes/" + loser)["version"].(float64))
	rejection := requestJSON(t, server, "POST", path+"/attachments", token, "after-expiry", version, map[string]string{"sandbox_id": loser}, 409)
	if rejection["code"] != "ATTACHMENT_UNCERTAIN" {
		t.Fatalf("wrong reason %v", rejection["code"])
	}
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	callMCP(t, ctx, client, "workspace_attach", map[string]any{"workspace_id": ws["workspace_id"], "sandbox_id": loser, "expected_version": version, "idempotency_key": "expired-mcp"}, "error", "ATTACHMENT_UNCERTAIN")
	copyResult := callMCP(t, ctx, client, "workspace_restore", map[string]any{"workspace_id": ws["workspace_id"], "checkpoint_id": saved["checkpoint_id"], "mode": "new_workspace", "expected_version": get(path)["version"], "idempotency_key": "safe-copy"}, "ok", "")
	copyID := copyResult["resource_id"].(string)
	if copyID == ws["workspace_id"] || get("/api/v1/workspaces/" + copyID + "/storage")["attachment_state"] != "detached" || get(path + "/storage")["attachment_state"] != "unverified" ||
		get("/api/v1/sandboxes/" + loser)["state"] != "STOPPED" || get(path)["last_checkpoint_id"] != saved["checkpoint_id"] {
		t.Fatal("independent restore changed the uncertain source or its target")
	}
	t.Log("PE-044: blocked the expired attachment over REST and MCP, cloned the immutable checkpoint to a detached workspace")
}
