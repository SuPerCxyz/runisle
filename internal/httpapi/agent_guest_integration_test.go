package httpapi

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"runisle/internal/guestarchive"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

const taskGuestDigest = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type taskGuestFixture struct {
	runtime.Provider
	mu        sync.Mutex
	instances map[string]runtime.Instance
	roots     map[string]*os.Root
	ended     map[string]bool
	started   chan string
	staging   string
}

func (f *taskGuestFixture) Kind() string                      { return runtime.NativeKind }
func (f *taskGuestFixture) Fingerprint() string               { return "agent-task-local-provider" }
func (f *taskGuestFixture) VerifyScope(context.Context) error { return nil }

func (f *taskGuestFixture) Create(_ context.Context, req runtime.CreateRequest) (runtime.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	instance := runtime.Instance{ID: req.CreationKey, State: "running", EndAt: time.Now().Add(req.Timeout),
		CPUCount: req.CPUCount, MemoryMB: req.MemoryMB}
	f.instances[instance.ID] = instance
	return instance, nil
}

func (f *taskGuestFixture) Get(_ context.Context, r runtime.Ref) (runtime.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if b, ok := f.instances[r.ID]; ok && r.ID == r.CreationKey {
		return b, nil
	}
	return runtime.Instance{}, errors.New("fixture resource not found")
}

func (f *taskGuestFixture) Probe(_ context.Context, r runtime.Ref, marker string) (runtime.Readiness, error) {
	return runtime.Readiness{BuildVerified: true, GuestAgentReady: true, GuestAgentVersion: "fixture",
		GuestAgentSHA256: taskGuestDigest}, nil
}

func (f *taskGuestFixture) ImportWorkspace(ctx context.Context, ref runtime.Ref, receipt guestarchive.Receipt, in io.Reader) (guestarchive.Receipt, error) {
	directory, err := os.MkdirTemp(f.staging, "guest-")
	if err != nil {
		return guestarchive.Receipt{}, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return guestarchive.Receipt{}, err
	}
	if err := guestarchive.Import(ctx, root, receipt, in, -1, -1); err != nil {
		root.Close()
		return guestarchive.Receipt{}, err
	}
	f.mu.Lock()
	f.roots[ref.ID] = root
	f.mu.Unlock()
	return receipt, nil
}

func (f *taskGuestFixture) ExportWorkspaceCheckpoint(ctx context.Context, ref runtime.Ref, binding guestarchive.Binding,
	selection guestarchive.CheckpointSelection, out io.Writer) (guestarchive.Receipt, error) {
	f.mu.Lock()
	root := f.roots[ref.ID]
	f.mu.Unlock()
	if root == nil || ref.ID != ref.CreationKey {
		return guestarchive.Receipt{}, errors.New("fixture resource not found")
	}
	return guestarchive.ExportCheckpoint(ctx, root, binding, selection, out)
}

func (f *taskGuestFixture) Exec(ctx context.Context, ref runtime.Ref, in runtime.Command) (runtime.Exit, error) {
	switch in.Executable {
	case "/usr/bin/uname":
		return runtime.Exit{Stdout: "x86_64"}, nil
	case "/bin/cat":
		f.mu.Lock()
		dir := f.roots[ref.ID]
		f.mu.Unlock()
		data, err := dir.ReadFile("marker")
		return runtime.Exit{Stdout: string(data), PID: 1}, err
	case "/bin/sleep":
		f.mu.Lock()
		dir := f.roots[ref.ID]
		f.mu.Unlock()
		if err := dir.WriteFile("marker", []byte("saved after confirmed cancel"), 0600); err != nil {
			return runtime.Exit{}, err
		}
		command := exec.CommandContext(ctx, "sleep", "30")
		if err := command.Start(); err != nil {
			return runtime.Exit{}, err
		}
		f.started <- in.Tag
		err := command.Wait()
		f.mu.Lock()
		f.ended[in.Tag] = true
		f.mu.Unlock()
		return runtime.Exit{}, err
	default:
		return runtime.Exit{}, errors.New("command unsupported by fixture")
	}
}

func (f *taskGuestFixture) TerminateExec(_ context.Context, _ runtime.Ref, tag string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ended[tag] {
		return errors.New("fixture process has not been reaped")
	}
	return nil
}

func (f *taskGuestFixture) ReconnectExec(_ context.Context, _ runtime.Ref, tag string) (runtime.Exit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ended[tag] {
		return runtime.Exit{}, errors.New("fixture process has not been reaped")
	}
	return runtime.Exit{Cancelled: true}, nil
}

func TestPostgresAgentTaskPinnedGuestAndLiveCancellation(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run AgentTask against PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tasks"), "Runtime Agent Tasks", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &taskGuestFixture{instances: make(map[string]runtime.Instance), roots: make(map[string]*os.Root),
		ended: make(map[string]bool), started: make(chan string, 1), staging: t.TempDir()}
	defer func() {
		fixture.mu.Lock()
		defer fixture.mu.Unlock()
		for _, root := range fixture.roots {
			root.Close()
		}
	}()
	digest := "sha256:" + strings.Repeat("a", 64)
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "agent-fixture",
		TemplateRevisionID: "task-template", BuildRef: digest, BuildMarkerSHA256: strings.Repeat("c", 64), Provider: fixture,
		CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: digest, RootFSDigest: digest,
			GuestAgentDigest: "sha256:" + taskGuestDigest, FirecrackerVersion: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "Runtime task"}, 201)
	pid, revision := project["project_id"].(string), project["project_revision_manifest_id"].(string)
	bytes := []byte("saved task baseline")
	ref := object(bytes)
	upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "base-upload", 0,
		map[string]any{"project_id": pid, "chunks": []platform.ObjectRef{ref}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, bytes, 204).Body.Close()
	published := requestJSON(t, server, "POST", "/api/v1/projects/"+pid+"/sync", token, "fixed-source", 1, platform.SyncSource{
		SourceType: "directory", Name: "Fixture", MountPath: ".", BaseRevisionID: &revision,
		Changes: []platform.FileChange{{Path: "marker", File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0600}}},
	}, 201)
	revision = published["project_revision_manifest_id"].(string)
	normal := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "seed", 0, map[string]any{"project_id": pid, "template_id": "task-template"}, 202)
	requireRuntimeOperation(t, server, token, normal)
	probe := requestJSON(t, server, "POST", "/api/v1/sandboxes/"+normal["resource_id"].(string)+"/image-probe", token, "probe", 0, map[string]any{}, 202)
	requireRuntimeOperation(t, server, token, probe)
	open := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "open", 0, map[string]any{"explicit_project_id": pid,
		"resume_mode": "new_from_saved_revision", "baseline": map[string]any{"project_revision_manifest_id": revision}}, 200)
	resolved := requestJSON(t, server, "POST", "/api/v1/environments/resolve", token, "locked-plan", 0, map[string]any{
		"project_id": pid, "project_revision_manifest_id": revision, "environment_context": map[string]any{
			"scope": map[string]string{"kind": "project"}, "task_kind": "develop", "role": "workspace"},
	}, 200)
	parentPlan := resolved["plan"].(map[string]any)["plan_id"].(string)
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	created := callMCP(t, ctx, mcp, "agent_task_create", map[string]any{"session_id": open["session_id"], "project_id": pid, "goal": "Run isolated jobs",
		"base_revision": revision, "plan_id": parentPlan, "max_parallel_agents": 2, "idempotency_key": "task-runtime"}, "ok", "")
	plans := created["environment_plan_ids"].([]any)
	if created["state"] != "pending" || len(plans) != 2 || plans[0] == plans[1] || plans[0] == parentPlan || plans[1] == parentPlan {
		t.Fatal("a locked plan was not cloned into distinct runs")
	}
	runs := created["agent_run_ids"].([]any)
	var paths []string
	for i, plan := range plans {
		isolated := callMCP(t, ctx, mcp, "environment_plan_get", map[string]any{"plan_id": plan}, "ok", "")
		if isolated["selection_origin"] != "locked_plan" {
			t.Fatalf("the isolated run did not record the explicitly locked origin: %v", isolated)
		}
		launch := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "task-guest-"+plan.(string), 0,
			map[string]any{"project_id": pid, "plan_id": plan, "workspace_ids": []any{created["workspace_ids"].([]any)[i]}}, 202)
		requireRuntimeOperation(t, server, token, launch)
		box := "/api/v1/sandboxes/" + launch["resource_id"].(string)
		paths = append(paths, box)
		call := requestJSON(t, server, "POST", box+"/exec", token, "read-marker-"+plan.(string), 0,
			map[string]any{"executable": "/bin/cat", "args": []string{"marker"}, "working_dir": "/workspace", "timeout_seconds": 8}, 202)
		requireRuntimeOperation(t, server, token, call)
		read := requestJSON(t, server, "GET", "/api/v1/executions/"+call["resource_id"].(string), token, "", 0, nil, 200)
		if read["stdout"] != string(bytes) {
			t.Fatal("fixed guest workspace bytes or log were absent")
		}
		run := callMCP(t, ctx, mcp, "agent_run_get", map[string]any{"agent_run_id": runs[i]}, "ok", "")
		if run["state"] != "running" || len(run["operation_ids"].([]any)) != 2 || run["checkpoint_id"] == nil {
			t.Fatalf("run did not expose its runtime steps and checkpoint: %v", run)
		}
	}
	secondBox := requestJSON(t, server, "GET", paths[1], token, "", 0, nil, 200)
	fixture.mu.Lock()
	secondRoot := fixture.roots[secondBox["provider_sandbox_id"].(string)]
	fixture.mu.Unlock()
	const continued = "continued after checkpoint"
	if err := secondRoot.WriteFile("marker", []byte(continued), 0600); err != nil {
		t.Fatal(err)
	}
	secondWorkspace := "/api/v1/workspaces/" + created["workspace_ids"].([]any)[1].(string)
	save := func(key string) {
		t.Helper()
		w := requestJSON(t, server, "GET", secondWorkspace, token, "", 0, nil, 200)
		checkpoint := requestJSON(t, server, "POST", secondWorkspace+"/checkpoints", token, key, int(w["version"].(float64)),
			map[string]any{"target_durability": "host_local"}, 202)
		requireRuntimeOperation(t, server, token, checkpoint)
	}
	save("ordinary-file")
	advanced := requestJSON(t, server, "GET", paths[1], token, "", 0, nil, 200)
	if advanced["plan_id"] == secondBox["plan_id"] || advanced["provider_sandbox_id"] != secondBox["provider_sandbox_id"] {
		t.Fatal("the running Guest did not retain its original environment across a new checkpoint generation")
	}
	staleLaunch := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "reject-old-plan", 0,
		map[string]any{"project_id": pid, "plan_id": secondBox["plan_id"], "workspace_ids": []any{created["workspace_ids"].([]any)[1]}}, 409)
	if staleLaunch["code"] != "PLAN_STALE" {
		t.Fatalf("the previously pinned launch plan was allowed to follow a newer generation: %v", staleLaunch)
	}
	staleTask := requestJSON(t, server, "POST", "/api/v1/agent-tasks", token, "reject-stale-task-plan", 0,
		map[string]any{"session_id": open["session_id"], "project_id": pid, "goal": "Check a stale plan", "base_revision": revision,
			"plan_id": secondBox["plan_id"]}, 409)
	if staleTask["code"] != "PLAN_STALE" {
		t.Fatalf("the AgentTask pinned a newer workspace to a stale plan: %v", staleTask)
	}
	call := requestJSON(t, server, "POST", paths[1]+"/exec", token, "continue-after-save", 0,
		map[string]any{"executable": "/bin/cat", "args": []string{"marker"}, "working_dir": "/workspace", "timeout_seconds": 8}, 202)
	requireRuntimeOperation(t, server, token, call)
	read := requestJSON(t, server, "GET", "/api/v1/executions/"+call["resource_id"].(string), token, "", 0, nil, 200)
	if read["stdout"] != continued {
		t.Fatalf("the active Guest did not continue after ordinary file changes: %v", read)
	}
	if err := secondRoot.WriteFile("go.mod", []byte("module example.test/checkpoint\n\ngo 1.26.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	save("changed-dependency")
	call = requestJSON(t, server, "POST", paths[1]+"/exec", token, "dependency-needs-validation", 0,
		map[string]any{"executable": "/bin/cat", "args": []string{"marker"}, "working_dir": "/workspace", "timeout_seconds": 8}, 409)
	if call["code"] != "PLAN_STALE" {
		t.Fatalf("a dependency change continued on the stale plan: %v", call)
	}
	sleep := requestJSON(t, server, "POST", paths[0]+"/exec", token, "wait-fixture", 0,
		map[string]any{"executable": "/bin/sleep", "args": []string{"30"}, "working_dir": "/workspace", "timeout_seconds": 30}, 202)
	var tag string
	select {
	case tag = <-fixture.started:
	case <-ctx.Done():
		t.Fatal("fixture exec did not spawn")
	}
	task := "/api/v1/agent-tasks/" + created["task_id"].(string)
	cancelled := requestJSON(t, server, "POST", task+"/cancel", token, "stop-running", 0, map[string]any{}, 202)
	requireRuntimeOperation(t, server, token, cancelled)
	waitRuntimeOperation(t, server, token, sleep, "cancelled")
	if err := fixture.TerminateExec(ctx, runtime.Ref{}, tag); err != nil {
		t.Fatal(err)
	}
	done := requestJSON(t, server, "GET", task, token, "", 0, nil, 200)
	if done["state"] != "cancelled" || len(done["checkpoint_ids"].([]any)) != 2 {
		t.Fatal("task stopped without preserved workspace checkpoints")
	}
	firstWorkspace := created["workspace_ids"].([]any)[0].(string)
	manifest := requestJSON(t, server, "GET", "/api/v1/workspaces/"+firstWorkspace+"/files", token, "", 0, nil, 200)
	if files := manifest["files"].([]any); len(files) != 1 ||
		files[0].(map[string]any)["sha256"] != object([]byte("saved after confirmed cancel")).SHA256 {
		t.Fatal("cancellation did not publish the files from the quiescent Guest")
	}
}
