package httpapi

import (
	"context"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"

	"github.com/jackc/pgx/v5/pgxpool"
)

type sessionRuntimeFixture struct{ *taskGuestFixture }

func (f *sessionRuntimeFixture) Kill(_ context.Context, ref runtime.Ref) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	box, ok := f.instances[ref.ID]
	if !ok || ref.CreationKey != ref.ID {
		return &runtime.Error{Code: "PROVIDER_NOT_FOUND", Status: 404}
	}
	box.State = "stopped"
	f.instances[ref.ID] = box
	return nil
}

func TestPostgresSessionOpenLaunchesAndContinuesWorkspace(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires the isolated PostgreSQL test database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("session"), "Session runtime", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("foreign"), "Separate tenant", "Other owner")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &sessionRuntimeFixture{&taskGuestFixture{
		instances: make(map[string]runtime.Instance), roots: make(map[string]*os.Root), staging: t.TempDir(),
	}}
	t.Cleanup(func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		for _, root := range fixture.roots {
			root.Close()
		}
	})
	const template = "session-fixture-template"
	digest := "sha256:" + strings.Repeat("a", 64)
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "session-fixture",
		TemplateRevisionID: template, BuildRef: digest, BuildMarkerSHA256: strings.Repeat("c", 64), Provider: fixture,
		CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: digest, RootFSDigest: digest,
			GuestAgentDigest: "sha256:" + taskGuestDigest, FirecrackerVersion: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]string{"name": "Session input"}, 201)
	pid, base := project["project_id"].(string), project["project_revision_manifest_id"].(string)
	const marker = "persisted session workspace bytes\n"
	ref := object([]byte(marker))
	upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "upload", 0,
		map[string]any{"project_id": pid, "chunks": []platform.ObjectRef{ref}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, []byte(marker), 204).Body.Close()
	revision := requestJSON(t, server, "POST", "/api/v1/projects/"+pid+"/sync", token, "source", 1, platform.SyncSource{
		SourceType: "directory", Name: "Fixed source", MountPath: ".", BaseRevisionID: &base,
		Changes: []platform.FileChange{{Path: "marker", File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0600}}},
	}, 201)
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	seed := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "seed", 0,
		map[string]any{"project_id": pid, "template_id": template, "vcpu": 1, "memory_mb": 320}, 202)
	requireRuntimeOperation(t, server, token, seed)
	seedPath := "/api/v1/sandboxes/" + seed["resource_id"].(string)
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "POST", seedPath+"/image-probe", token, "probe", 0, map[string]any{}, 202))
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", seedPath, token, "seed-cleanup", 0, map[string]any{}, 202))
	stop()

	expiry := time.Now().Add(5 * time.Minute).UTC().Truncate(time.Second)
	open := map[string]any{"explicit_project_id": pid, "resume_mode": "new_from_saved_revision", "requested_memory_mb": 320,
		"baseline":         map[string]any{"project_revision_manifest_id": revision["project_revision_manifest_id"]},
		"lifecycle_policy": map[string]any{"hard_expires_at": expiry.Format(time.RFC3339), "max_runtime_seconds": 240}}
	start := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "open", 0, open, 200)
	if start["stage"] != "starting_sandbox" || start["workspace_ready"] != false || start["guest_agent_ready"] != false ||
		start["operation_id"] == nil || start["sandbox_id"] == nil || start["plan_id"] == nil {
		t.Fatalf("launch must expose the durable operation while it is pending: %v", start)
	}
	sessionID, sandboxID := start["session_id"].(string), start["sandbox_id"].(string)
	workspace := start["workspace_ids"].([]any)[0]
	sessionPath, sandboxPath := "/api/v1/sessions/"+sessionID, "/api/v1/sandboxes/"+sandboxID
	if got := requestJSON(t, server, "GET", sessionPath, token, "", 0, nil, 200); got["sandbox_id"] != sandboxID {
		t.Fatalf("session did not persist the sandbox link: %v", got)
	}
	requestJSON(t, server, "GET", sessionPath, outsider, "", 0, nil, 404)
	requestJSON(t, server, "GET", sandboxPath, outsider, "", 0, nil, 404)

	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	filter := map[string]any{"session_id": sessionID, "project_id": pid, "limit": 1}
	listPath := "/api/v1/sandboxes?session_id=" + sessionID + "&project_id=" + pid + "&limit=1"
	page := requestJSON(t, server, "GET", listPath, token, "", 0, nil, 200)
	items := page["items"].([]any)
	if len(items) != 1 || page["next_cursor"] != nil || items[0].(map[string]any)["sandbox_id"] != sandboxID ||
		items[0].(map[string]any)["session_id"] != sessionID {
		t.Fatalf("session filtering exposed the wrong Sandbox: %v", page)
	}
	wire := callMCP(t, ctx, client, "sandbox_list", filter, "ok", "")
	// Each list query obtains its own statement timestamp. Check it independently
	// and compare every other field in the two projections.
	var previous time.Time
	for _, result := range []map[string]any{page, wire} {
		records, ok := result["items"].([]any)
		if !ok || len(records) != 1 {
			t.Fatal("expected one visible sandbox")
		}
		item := records[0].(map[string]any)
		budget := item["runtime_budget"].(map[string]any)
		stamp, e := time.Parse(time.RFC3339Nano, budget["server_time"].(string))
		created, ce := time.Parse(time.RFC3339Nano, item["created_at"].(string))
		if e != nil || ce != nil || stamp.Before(previous) || stamp.Before(created) || stamp.After(time.Now().Add(2*time.Second)) {
			t.Fatal("invalid runtime budget query clock")
		}
		previous = stamp
		delete(budget, "server_time")
	}
	if !reflect.DeepEqual(wire, page) {
		t.Fatalf("MCP and REST did not return the same authorized Session page: %v %v", wire, page)
	}
	requestJSON(t, server, "GET", listPath, outsider, "", 0, nil, 404)
	peer, err := server.CreateUser(ctx, platform.Command{Actor: owner, Key: "peer", RequestID: "req-peer"}, "Another tenant admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, peerToken, err := server.IssueKey(ctx, platform.Command{Actor: owner, Key: "peer-key", RequestID: "req-peer-key"},
		peer.ID, "Separate session identity", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	requestJSON(t, server, "GET", listPath, peerToken, "", 0, nil, 404)
	if box := requestJSON(t, server, "GET", sandboxPath, peerToken, "", 0, nil, 200); box["session_id"] != nil {
		t.Fatalf("shared project visibility exposed a private business Session: %v", box)
	}
	peerMCP := connectMCP(t, ctx, mcpHTTP(server, peerToken), mcpapi.LegacyProtocol)
	callMCP(t, ctx, peerMCP, "sandbox_list", filter, "error", "NOT_FOUND")
	mcpOpen := make(map[string]any, len(open)+1)
	for key, value := range open {
		mcpOpen[key] = value
	}
	mcpOpen["idempotency_key"] = "open"
	replay := callMCP(t, ctx, client, "session_open", mcpOpen, "accepted", "")
	if replay["session_id"] != sessionID || replay["sandbox_id"] != sandboxID || replay["operation_id"] != start["operation_id"] {
		t.Fatalf("MCP and REST should share the same launch receipt: %v", replay)
	}
	continueInput := map[string]any{"resume_mode": "continue_workspace", "workspace_id": workspace}
	if busy := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "other-session", 0, continueInput, 409); busy["code"] != "WORKSPACE_BUSY" {
		t.Fatalf("a separate session obtained an owned workspace: %v", busy)
	}
	continueInput["session_id"] = sessionID
	stillStarting := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "resume-pending", 0, continueInput, 200)
	if stillStarting["stage"] != "starting_sandbox" || stillStarting["operation_id"] != start["operation_id"] {
		t.Fatalf("continuing a pending workspace should reuse its operation: %v", stillStarting)
	}

	stop = runFixtureWorker(ctx, server.Service)
	defer stop()
	requireRuntimeOperation(t, server, token, start)
	ready := callMCP(t, ctx, client, "session_open", mcpOpen, "ok", "")
	if ready["stage"] != "ready" || ready["sandbox_id"] != sandboxID || ready["workspace_ready"] != true ||
		ready["guest_agent_ready"] != true || ready["image_ready"] != true || ready["tools_ready"] != true ||
		len(ready["verification_artifact_ids"].([]any)) != 1 {
		t.Fatalf("session did not project the verified Guest state: %v", ready)
	}
	continued := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "resume-ready", 0, continueInput, 200)
	if continued["stage"] != "ready" || continued["plan_id"] != start["plan_id"] || continued["operation_id"] != start["operation_id"] {
		t.Fatalf("ready continuation created new resources: %v", continued)
	}
	conflictingPolicy := map[string]any{"resume_mode": "continue_workspace", "workspace_id": workspace, "session_id": sessionID,
		"lifecycle_policy": map[string]any{"max_runtime_seconds": nil}}
	conflict := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "runtime-budget-conflict", 0, conflictingPolicy, 409)
	if conflict["code"] != "WORKSPACE_BUSY" {
		t.Fatalf("different budget was silently reused: %v", conflict)
	}
	observed := requestJSON(t, server, "GET", sandboxPath, token, "", 0, nil, 200)
	observedExpiry, err := time.Parse(time.RFC3339, observed["hard_expires_at"].(string))
	if err != nil || observed["memory_mb"] != float64(320) || !observedExpiry.Equal(expiry) {
		t.Fatalf("runtime inputs were not applied: %v", observed)
	}
	read := requestJSON(t, server, "POST", sandboxPath+"/exec", token, "read-marker", 0,
		map[string]any{"executable": "/bin/cat", "args": []string{"marker"}, "working_dir": "/workspace", "timeout_seconds": 5}, 202)
	requireRuntimeOperation(t, server, token, read)
	execution := requestJSON(t, server, "GET", "/api/v1/executions/"+read["resource_id"].(string), token, "", 0, nil, 200)
	if execution["stdout"] != marker {
		t.Fatalf("the Guest fixture did not read the materialized bytes: %v", execution)
	}
	history := callMCP(t, ctx, client, "project_environment_history", map[string]any{"project_id": pid, "session_id": sessionID}, "ok", "")
	if len(history["items"].([]any)) != 2 {
		t.Fatalf("session launch did not record requested and ready evidence: %v", history)
	}
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", sandboxPath, token, "cleanup", 0, map[string]any{}, 202))
	if got := requestJSON(t, server, "GET", sessionPath, token, "", 0, nil, 200); got["sandbox_id"] != nil {
		t.Fatalf("terminated sandbox was still current: %v", got)
	}
	terminated := requestJSON(t, server, "GET", listPath+"&state=DELETED", token, "", 0, nil, 200)
	if items := terminated["items"].([]any); len(items) != 1 || items[0].(map[string]any)["sandbox_id"] != sandboxID {
		t.Fatalf("the Session's terminated Sandbox was not searchable: %v", terminated)
	}
	ended := callMCP(t, ctx, client, "session_open", mcpOpen, "unavailable", "")
	if ended["stage"] != "failed" || ended["workspace_ready"] != false || ended["operation_id"] != start["operation_id"] {
		t.Fatalf("a replay reported readiness after deletion: %v", ended)
	}

	delete(continueInput, "session_id")
	recovered := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "next-session", 0, continueInput, 200)
	if recovered["session_id"] == sessionID || recovered["sandbox_id"] == sandboxID || recovered["workspace_ids"].([]any)[0] != workspace {
		t.Fatalf("recovery did not reuse the existing workspace independently: %v", recovered)
	}
	requireRuntimeOperation(t, server, token, recovered)
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE",
		"/api/v1/sandboxes/"+recovered["sandbox_id"].(string), token, "next-cleanup", 0, map[string]any{}, 202))

	stop()
	resolved := requestJSON(t, server, "POST", "/api/v1/environments/resolve", token, "project-plan", 0, map[string]any{
		"project_id": pid, "project_revision_manifest_id": revision["project_revision_manifest_id"],
		"environment_context": map[string]any{
			"scope": map[string]any{"kind": "project"}, "task_kind": "develop", "role": "workspace",
		},
	}, 200)
	projectPlan := resolved["plan"].(map[string]any)["plan_id"]
	locked := map[string]any{"resume_mode": "continue_workspace", "workspace_id": workspace,
		"environment_request": map[string]any{"mode": "locked_plan", "plan_id": projectPlan}}
	planned := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "locked-session", 0, locked, 200)
	if planned["plan_id"] == nil || planned["plan_id"] == projectPlan || planned["stage"] != "starting_sandbox" {
		t.Fatalf("a project plan was not pinned to the selected workspace: %v", planned)
	}
	locked["session_id"] = planned["session_id"]
	continued = requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "locked-continue", 0, locked, 200)
	if continued["operation_id"] != planned["operation_id"] {
		t.Fatalf("the workspace-pinned plan did not preserve the parent plan's identity: %v", continued)
	}
	prepared := callMCP(t, ctx, client, "workspace_prepare", map[string]any{
		"project_id": pid, "base_revision": revision["project_revision_manifest_id"], "mode": "fork_project_revision",
		"plan_id": projectPlan, "session_id": planned["session_id"], "idempotency_key": "prepare-pinned",
	}, "ok", "")
	preparedID := prepared["resource_id"].(string)
	preparedWorkspace := callMCP(t, ctx, client, "workspace_get", map[string]any{"workspace_id": preparedID}, "ok", "")
	preparedPlan := preparedWorkspace["plan_id"]
	if preparedPlan == nil || preparedPlan == projectPlan {
		t.Fatalf("preparation did not pin the authorized project plan to the new workspace: %v", preparedWorkspace)
	}
	pinned := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "prepared-next-session", 0,
		map[string]any{"resume_mode": "continue_workspace", "workspace_id": preparedID}, 200)
	if pinned["stage"] != "starting_sandbox" || pinned["plan_id"] != preparedPlan {
		t.Fatalf("new session did not launch the explicitly prepared environment: %v", pinned)
	}
	cancelled := requestJSON(t, server, "POST", "/api/v1/operations/"+planned["operation_id"].(string)+"/cancel", token,
		"cancel-before-start", 0, map[string]any{}, 200)
	restart := runFixtureWorker(ctx, server.Service)
	defer restart()
	waitRuntimeOperation(t, server, token, cancelled, "cancelled")
	requireRuntimeOperation(t, server, token, pinned)
	pinnedBoxPath := "/api/v1/sandboxes/" + pinned["sandbox_id"].(string)
	activeBox := requestJSON(t, server, "GET", pinnedBoxPath, token, "", 0, nil, 200)
	fixture.mu.Lock()
	root := fixture.roots[activeBox["provider_sandbox_id"].(string)]
	fixture.mu.Unlock()
	if err := root.WriteFile("marker", []byte("ordinary changes in prepared session"), 0600); err != nil {
		t.Fatal(err)
	}
	savePrepared := func(key string) {
		t.Helper()
		workspacePath := "/api/v1/workspaces/" + preparedID
		value := requestJSON(t, server, "GET", workspacePath, token, "", 0, nil, 200)
		requireRuntimeOperation(t, server, token, requestJSON(t, server, "POST", workspacePath+"/checkpoints", token,
			key, int(value["version"].(float64)), map[string]any{"target_durability": "host_local"}, 202))
	}
	savePrepared("ordinary")
	pinInput := map[string]any{"resume_mode": "continue_workspace", "workspace_id": preparedID}
	current := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "prepared-next-session", 0, pinInput, 200)
	if current["stage"] != "ready" || current["plan_id"] == preparedPlan || current["operation_id"] != pinned["operation_id"] {
		t.Fatalf("idempotent session replay did not expose its verified continuation plan: %v", current)
	}
	pinInput["session_id"] = pinned["session_id"]
	reuse := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "prepared-session-reuse", 0, pinInput, 200)
	if reuse["plan_id"] != current["plan_id"] || reuse["operation_id"] != pinned["operation_id"] {
		t.Fatalf("same-session continuation changed the selected runtime: %v", reuse)
	}
	historical := requestJSON(t, server, "GET", "/api/v1/sessions/"+pinned["session_id"].(string), token, "", 0, nil, 200)
	plans := historical["environment_plan_ids"].([]any)
	if !slices.Contains(plans, preparedPlan) || !slices.Contains(plans, current["plan_id"]) {
		t.Fatalf("session lost its historic decision or current continuation: %v", historical)
	}
	// Check both session paths before the expiry worker clears readiness.
	restart()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var runningSince time.Time
	pinnedID := pinned["sandbox_id"].(string)
	if err := pool.QueryRow(ctx, `SELECT running_since FROM runtime_sandboxes WHERE tenant_id=$1 AND id=$2`,
		owner.TenantID, pinnedID).Scan(&runningSince); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE runtime_sandboxes SET running_since=clock_timestamp()-interval '5 minutes',
		max_runtime_seconds=240 WHERE tenant_id=$1 AND id=$2`, owner.TenantID, pinnedID); err != nil {
		t.Fatal(err)
	}
	if view := requestJSON(t, server, "GET", pinnedBoxPath, token, "", 0, nil, 200); view["state"] != "RUNNING" {
		t.Fatalf("test requires a not-yet-reconciled Guest: %v", view)
	}
	expired := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "prepared-next-session", 0,
		map[string]any{"resume_mode": "continue_workspace", "workspace_id": preparedID}, 200)
	if expired["stage"] != "failed" || expired["workspace_ready"] != false || expired["guest_agent_ready"] != false {
		t.Fatalf("idempotent Session replay advertised an exhausted Guest as ready: %v", expired)
	}
	requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "runtime-budget-expired", 0, pinInput, 409)
	if _, err := pool.Exec(ctx, `UPDATE runtime_sandboxes SET running_since=$3,max_runtime_seconds=NULL
		WHERE tenant_id=$1 AND id=$2`, owner.TenantID, pinnedID, runningSince); err != nil {
		t.Fatal(err)
	}
	defer runFixtureWorker(ctx, server.Service)()

	if err := root.WriteFile("go.mod", []byte("module example.test/dependency\n\ngo 1.26.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	savePrepared("changed-dependency")
	delete(pinInput, "session_id")
	stale := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "prepared-next-session", 0, pinInput, 200)
	if stale["stage"] != "needs_revalidation" {
		t.Fatalf("idempotent replay treated dependency changes as ready: %v", stale)
	}
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", "/api/v1/sandboxes/"+pinned["sandbox_id"].(string),
		token, "prepared-cleanup", 0, map[string]any{}, 202))
	delete(locked, "session_id")
	replay = requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "locked-session", 0, locked, 200)
	if replay["stage"] != "failed" || replay["operation_id"] != planned["operation_id"] || replay["workspace_ready"] != false {
		t.Fatalf("a cancelled launch was replayed as available or created again: %v", replay)
	}

}
