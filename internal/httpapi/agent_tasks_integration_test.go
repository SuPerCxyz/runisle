package httpapi

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresAgentTaskIsolationAndCancellation(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run AgentTask against PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tasks"), "Agent Tasks", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	editor, err := server.CreateUser(ctx, platform.Command{Actor: owner, Key: "editor", RequestID: "editor-request"}, "Project editor", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, editorToken, err := server.IssueKey(ctx, platform.Command{Actor: owner, Key: "editor-key", RequestID: "editor-key"}, editor.ID,
		"editor", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "Task fixture"}, 201)
	pid, revision := project["project_id"].(string), project["project_revision_manifest_id"].(string)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES($1,$2,$3,'editor')`,
		owner.TenantID, pid, editor.ID); err != nil {
		t.Fatal(err)
	}
	baseline := map[string]any{"project_revision_manifest_id": revision}
	session := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "session", 0, map[string]any{
		"explicit_project_id": pid, "resume_mode": "new_from_saved_revision", "baseline": baseline}, 200)
	sessionID := session["session_id"].(string)
	sessionPath := "/api/v1/sessions/" + sessionID
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	editorMCP := connectMCP(t, ctx, mcpHTTP(server, editorToken), mcpapi.LegacyProtocol)
	input := map[string]any{"session_id": sessionID, "project_id": pid, "goal": "Change isolated files", "max_parallel_agents": 2,
		"base_revision": revision, "idempotency_key": "agent-create"}
	created := callMCP(t, ctx, mcp, "agent_task_create", input, "ok", "")
	taskID := created["task_id"].(string)
	runIDs := created["agent_run_ids"].([]any)
	wsIDs := created["workspace_ids"].([]any)
	if created["state"] != "blocked" || len(runIDs) != 2 || len(wsIDs) != 2 || wsIDs[0] == wsIDs[1] ||
		len(created["checkpoint_ids"].([]any)) != 2 || len(created["environment_plan_ids"].([]any)) != 0 {
		t.Fatal("agent task did not prepare isolated verified checkpoints with blocked runtime status")
	}
	replay := callMCP(t, ctx, mcp, "agent_task_create", input, "ok", "")
	if replay["task_id"] != taskID || !slices.Equal(replay["workspace_ids"].([]any), wsIDs) {
		t.Fatal("retried task creation changed the workspaces")
	}
	taskPath := "/api/v1/agent-tasks/" + taskID
	requestJSON(t, server, "GET", taskPath, editorToken, "", 0, nil, 404)
	requestJSON(t, server, "GET", sessionPath, editorToken, "", 0, nil, 404)
	callMCP(t, ctx, editorMCP, "agent_run_get", map[string]any{"agent_run_id": runIDs[0]}, "error", "NOT_FOUND")
	list := callMCP(t, ctx, editorMCP, "agent_task_list", map[string]any{"project_id": pid}, "ok", "")
	if len(list["items"].([]any)) != 0 {
		t.Fatal("project editor discovered another principal's task")
	}
	for i, raw := range wsIDs {
		id := raw.(string)
		runPath := "/api/v1/agent-runs/" + runIDs[i].(string)
		run := requestJSON(t, server, "GET", runPath, token, "", 0, nil, 200)
		if run["workspace_id"] != id || run["state"] != "blocked" || run["result_summary"] == "" {
			t.Fatal("run did not report task workspace and missing runtime reason")
		}
		ws := "/api/v1/workspaces/" + id
		requestJSON(t, server, "GET", ws, editorToken, "", 0, nil, 404)
		requestJSON(t, server, "POST", ws+"/lease", editorToken, "steal-fence", 0, map[string]any{"ttl_seconds": 90}, 404)
		cp := run["checkpoint_id"]
		requestJSON(t, server, "POST", "/api/v1/projects/"+pid+"/import", editorToken, "steal-checkpoint", 1,
			map[string]any{"source_type": "workspace_checkpoint", "checkpoint_id": cp}, 404)

		lease := requestJSON(t, server, "POST", ws+"/lease", token, "lease-"+id, 0, map[string]any{"ttl_seconds": 90}, 200)
		data := []byte(fmt.Sprintf("private workspace %d", i+1))
		ref := object(data)
		upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "run-upload-"+id, 0,
			map[string]any{"project_id": pid, "chunks": []platform.ObjectRef{ref}}, 201)
		rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, data, 204).Body.Close()
		requestJSON(t, server, "PATCH", ws+"/files", token, "write-"+id, 0, map[string]any{
			"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"], "expected_generation": 0,
			"changes": []platform.FileChange{{Path: "same.txt", File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0600}}},
		}, 200)
	}

	latest := requestJSON(t, server, "GET", taskPath, token, "", 0, nil, 200)
	version := int(latest["version"].(float64))
	mcpTask := callMCP(t, ctx, mcp, "agent_task_get", map[string]any{"task_id": taskID}, "ok", "")
	if mcpTask["version"] != latest["version"] || mcpTask["task_id"] != taskID {
		t.Fatal("persisted agent task version differs across transports")
	}
	mcpCancel := callMCP(t, ctx, mcp, "agent_task_cancel", map[string]any{"task_id": taskID, "expected_version": version, "idempotency_key": "cancel-task"}, "accepted", "")
	req := requestJSON(t, server, "POST", taskPath+"/cancel", token, "cancel-task", version, map[string]any{}, 202)
	if req["state"] != "pending" || req["operation_id"] != mcpCancel["operation_id"] {
		t.Fatal("cancel did not create a durable operation")
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	requireRuntimeOperation(t, server, token, req)
	done := requestJSON(t, server, "GET", taskPath, token, "", 0, nil, 200)
	if done["state"] != "cancelled" || len(done["checkpoint_ids"].([]any)) != 2 {
		t.Fatal("task cancellation did not retain both checkpoints")
	}
	version = int(done["version"].(float64))
	for i, raw := range wsIDs {
		id := raw.(string)
		ws := "/api/v1/workspaces/" + id
		files := requestJSON(t, server, "GET", ws+"/files", token, "", 0, nil, 200)["files"].([]any)
		digest := object([]byte(fmt.Sprintf("private workspace %d", i+1))).SHA256
		if len(files) != 1 || files[0].(map[string]any)["sha256"] != digest {
			t.Fatal("one run overwrote another run's worktree")
		}
		requestJSON(t, server, "POST", ws+"/lease", token, "after-cancel-"+id, 0, map[string]any{"ttl_seconds": 90}, 409)
	}
	original := runIDs[0].(string)
	retry := requestJSON(t, server, "POST", "/api/v1/agent-runs/"+original+"/retry", token, "retry-run", version, nil, 201)
	if retry["agent_run_id"] == original || retry["workspace_id"] == wsIDs[0] || retry["state"] != "blocked" {
		t.Fatal("retry lost old attempt or reused its writable workspace")
	}
	oldRun := callMCP(t, ctx, mcp, "agent_run_get", map[string]any{"agent_run_id": original}, "ok", "")
	if oldRun["state"] != "cancelled" {
		t.Fatal("old attempt was overwritten")
	}
	newFiles := requestJSON(t, server, "GET", "/api/v1/workspaces/"+retry["workspace_id"].(string)+"/files", token, "", 0, nil, 200)["files"].([]any)
	if len(newFiles) != 1 || newFiles[0].(map[string]any)["sha256"] != object([]byte("private workspace 1")).SHA256 {
		t.Fatal("retry did not use the previous verified checkpoint")
	}
}
