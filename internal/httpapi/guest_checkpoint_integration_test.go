package httpapi

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"runisle/internal/guestarchive"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type checkpointGuestFixture struct {
	taskGuestFixture
	afterCapture func(context.Context, runtime.Ref) error
}

func (f *checkpointGuestFixture) ExportWorkspaceCheckpoint(ctx context.Context, ref runtime.Ref, binding guestarchive.Binding,
	selection guestarchive.CheckpointSelection, out io.Writer) (guestarchive.Receipt, error) {
	receipt, err := f.taskGuestFixture.ExportWorkspaceCheckpoint(ctx, ref, binding, selection, out)
	if err == nil && f.afterCapture != nil {
		err = f.afterCapture(ctx, ref)
	}
	return receipt, err
}

func newCheckpointGuestFixture(t *testing.T) *checkpointGuestFixture {
	t.Helper()
	f := &checkpointGuestFixture{taskGuestFixture: taskGuestFixture{instances: make(map[string]runtime.Instance), roots: make(map[string]*os.Root),
		ended: make(map[string]bool), staging: t.TempDir()}}
	t.Cleanup(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, root := range f.roots {
			root.Close()
		}
	})
	return f
}

func TestPostgresGuestCheckpointPersistsAndFences(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("checkpoint"), "Guest checkpoint", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("checkpoint"), "Other tenant", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	fixture := newCheckpointGuestFixture(t)
	captured := make(chan string, 1)
	behavior := make(chan string, 1)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	fixture.afterCapture = func(captureCtx context.Context, ref runtime.Ref) error {
		select {
		case mode := <-behavior:
			switch mode {
			case "cancel":
				captured <- mode
				<-captureCtx.Done()
				return captureCtx.Err()
			case "rotate-incarnation":
				_, err := pool.Exec(captureCtx, `UPDATE runtime_sandboxes SET incarnation_id=$3,ownership_generation=ownership_generation+1
					WHERE tenant_id=$1 AND provider_sandbox_id=$2`, owner.TenantID, ref.ID, platform.NewID("replaced"))
				return err
			case "expire-lease":
				_, err := pool.Exec(captureCtx, `UPDATE workspaces SET writer_expires_at=clock_timestamp()-interval '1 second'
					WHERE tenant_id=$1 AND id=(SELECT workspace_id FROM runtime_sandboxes WHERE tenant_id=$1 AND provider_sandbox_id=$2)`, owner.TenantID, ref.ID)
				return err
			}
		default:
		}
		return nil
	}
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "checkpoint-fixture", TemplateRevisionID: "checkpoint-image",
		BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: fixture}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	created := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]string{"name": "Guest files"}, 201)
	project, base := created["project_id"].(string), created["project_revision_manifest_id"].(string)
	initial := []byte("baseline\n")
	ref := object(initial)
	up := requestJSON(t, server, "POST", "/api/v1/uploads", token, "object", 0, map[string]any{"project_id": project, "chunks": []platform.ObjectRef{ref}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+up["upload_id"].(string)+"/chunks/0", token, initial, 204).Body.Close()
	file := &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}
	published := requestJSON(t, server, "POST", "/api/v1/projects/"+project+"/sync", token, "base", 1, platform.SyncSource{
		SourceType: "directory", Name: "sources", MountPath: ".", BaseRevisionID: &base,
		Changes: []platform.FileChange{{Path: "marker", File: file}, {Path: "obsolete", File: file}},
	}, 201)
	ws := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "workspace", 0, map[string]string{
		"project_id": project, "base_revision": published["project_revision_manifest_id"].(string), "name": "Live Workspace",
	}, 201)
	workspace := "/api/v1/workspaces/" + ws["workspace_id"].(string)
	box := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "launch", 0, map[string]any{
		"project_id": project, "template_id": "checkpoint-image", "workspace_ids": []any{ws["workspace_id"]},
	}, 202)
	requireRuntimeOperation(t, server, token, box)
	boxPath := "/api/v1/sandboxes/" + box["resource_id"].(string)
	providerID := requestJSON(t, server, "GET", boxPath, token, "", 0, nil, 200)["provider_sandbox_id"].(string)
	fixture.mu.Lock()
	guest := fixture.roots[providerID]
	fixture.mu.Unlock()
	put := func(path, contents string) {
		t.Helper()
		if err := guest.WriteFile(path, []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	put("marker", "first captured version\n")
	put("new", "new only in Guest\n")
	put(".env", "temporary credential fixture\n")
	if err := guest.Remove("obsolete"); err != nil {
		t.Fatal(err)
	}
	state := func() map[string]any { return requestJSON(t, server, "GET", workspace, token, "", 0, nil, 200) }
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	first := callMCP(t, ctx, mcp, "workspace_checkpoint", map[string]any{"workspace_id": ws["workspace_id"], "target_durability": "host_local",
		"expected_version": state()["version"], "idempotency_key": "tracked-only", "include_untracked": false}, "accepted", "")
	requireRuntimeOperation(t, server, token, first)
	metadata := callMCP(t, ctx, mcp, "operation_get", map[string]any{"operation_id": first["operation_id"]}, "ok", "")
	evidence := metadata["result_checkpoint"].(map[string]any)
	if evidence["checkpoint_generation"] != float64(1) || evidence["durability"] != "saved_local" || len(evidence["per_source_revisions"].([]any)) != 1 {
		t.Fatalf("missing persisted checkpoint evidence: %v", evidence)
	}
	assertFiles := func(names ...string) {
		t.Helper()
		manifest := requestJSON(t, server, "GET", workspace+"/files", token, "", 0, nil, 200)["files"].([]any)
		if len(manifest) != len(names) {
			t.Fatalf("files = %+v, want %v", manifest, names)
		}
		for i, name := range names {
			if manifest[i].(map[string]any)["path"] != name {
				t.Fatalf("files = %+v, want %v", manifest, names)
			}
		}
	}
	assertFiles("marker")
	put("marker", "second captured version\n")
	version := int(state()["version"].(float64))
	input := map[string]string{"target_durability": "host_local"}
	requestJSON(t, server, "POST", workspace+"/checkpoints", outsider, "foreign", version, input, 404)
	second := requestJSON(t, server, "POST", workspace+"/checkpoints", token, "all-files", version, input, 202)
	requireRuntimeOperation(t, server, token, second)
	assertFiles("marker", "new")
	current := state()
	checkpointID := current["last_checkpoint_id"]
	if checkpointID == evidence["checkpoint_id"] || current["current_generation"] != float64(2) {
		t.Fatal("the current persisted checkpoint did not advance")
	}
	replay := requestJSON(t, server, "POST", workspace+"/checkpoints", token, "all-files", version, input, 202)
	if replay["operation_id"] != second["operation_id"] {
		t.Fatal("checkpoint replay created a second operation")
	}
	res := rawRequest(t, server, "POST", workspace+"/exports", token, []byte(`{"format":"tar","checkpoint_id":"`+checkpointID.(string)+`"}`), 200)
	defer res.Body.Close()
	stream := tar.NewReader(res.Body)
	archived := make(map[string]string)
	for {
		header, err := stream.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(stream)
		if err != nil {
			t.Fatal(err)
		}
		archived[header.Name] = string(data)
	}
	if len(archived) != 2 || archived["marker"] != "second captured version\n" || archived["new"] != "new only in Guest\n" {
		t.Fatalf("exported checkpoint differs from saved bytes: %v", archived)
	}
	put("marker", "unpublished after cancellation\n")
	behavior <- "cancel"
	version = int(current["version"].(float64))
	interrupted := requestJSON(t, server, "POST", workspace+"/checkpoints", token, "interrupted", version, input, 202)
	select {
	case <-captured:
	case <-ctx.Done():
		t.Fatal("the capture did not reach the cancellation barrier")
	}
	callMCP(t, ctx, mcp, "operation_cancel", map[string]any{"operation_id": interrupted["operation_id"], "idempotency_key": "cancel-capture"}, "accepted", "")
	waitRuntimeOperation(t, server, token, interrupted, "cancelled")
	if state()["last_checkpoint_id"] != checkpointID {
		t.Fatal("cancellation replaced the confirmed checkpoint")
	}
	behavior <- "rotate-incarnation"
	stale := requestJSON(t, server, "POST", workspace+"/checkpoints", token, "wrong-incarnation", version, input, 202)
	waitRuntimeOperation(t, server, token, stale, "failed")
	failed := requestJSON(t, server, "GET", "/api/v1/operations/"+stale["operation_id"].(string), token, "", 0, nil, 200)
	if failed["error_code"] != "STALE_OPERATION" || state()["last_checkpoint_id"] != checkpointID {
		t.Fatalf("the stale incarnation was allowed to publish: %v", failed)
	}
	behavior <- "expire-lease"
	expired := requestJSON(t, server, "POST", workspace+"/checkpoints", token, "expired-lease", version, input, 202)
	waitRuntimeOperation(t, server, token, expired, "failed")
	failed = requestJSON(t, server, "GET", "/api/v1/operations/"+expired["operation_id"].(string), token, "", 0, nil, 200)
	if failed["error_code"] != "WORKSPACE_BUSY" || state()["last_checkpoint_id"] != checkpointID {
		t.Fatalf("the expired lease was allowed to publish: %v", failed)
	}
	copy := requestJSON(t, server, "POST", workspace+"/restore", token, "restore", version,
		map[string]any{"checkpoint_id": checkpointID, "name": "Restored files"}, 201)
	restored := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "reopen", 0, map[string]any{
		"project_id": project, "template_id": "checkpoint-image", "workspace_ids": []any{copy["workspace_id"]},
	}, 202)
	requireRuntimeOperation(t, server, token, restored)
	result := requestJSON(t, server, "POST", "/api/v1/sandboxes/"+restored["resource_id"].(string)+"/exec", token, "read-restored", 0,
		platform.GuestAction{Executable: "/bin/cat", Args: []string{"marker"}, WorkingDir: "/workspace", TimeoutSeconds: 5}, 202)
	requireRuntimeOperation(t, server, token, result)
	if execution := requestJSON(t, server, "GET", "/api/v1/executions/"+result["resource_id"].(string), token, "", 0, nil, 200); execution["stdout"] != "second captured version\n" {
		t.Fatal("the next Guest could not read the last confirmed checkpoint")
	}
}
