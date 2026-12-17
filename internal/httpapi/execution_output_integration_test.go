package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/mcpapi"
	"runisle/internal/nativeguest"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type streamGuest struct {
	*taskGuestFixture
	calls, reads atomic.Int32
}

func (g *streamGuest) Exec(ctx context.Context, ref runtime.Ref, c runtime.Command) (runtime.Exit, error) {
	if !c.Capture {
		return runtime.Exit{}, errors.New("no capture")
	}
	g.calls.Add(1)
	return runtime.Exit{Stdout: "preview", Truncated: true}, nil
}
func (g *streamGuest) ExecutionOutput(_ context.Context, _ runtime.Ref, tag, stream string, offset int) (nativeguest.Output, error) {
	if stream == "stdout" && g.reads.Add(1) == 1 || g.calls.Load() > 1 {
		return nativeguest.Output{}, errors.New("interrupted")
	}
	var data []byte
	if stream == "stdout" {
		data = bytes.Repeat([]byte{255, 0, 8, 9}, 65537)
	}
	end := min(len(data), offset+nativeguest.OutputChunk)
	return nativeguest.Output{Tag: tag, Stream: stream, Offset: offset, Data: data[offset:end], End: end == len(data)}, nil
}

func TestPostgresExecutionOutput(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("capture"), "capture", "test")
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := server.Bootstrap(ctx, platform.NewID("foreign"), "foreign", "other")
	if err != nil {
		t.Fatal(err)
	}
	g := &streamGuest{taskGuestFixture: &taskGuestFixture{instances: map[string]runtime.Instance{}}}
	d := "sha256:" + strings.Repeat("a", 64)
	if err = server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "stream-host", TemplateRevisionID: "stream-template", BuildRef: d, BuildMarkerSHA256: strings.Repeat("c", 64), Provider: g, OutputAgentSHA256: taskGuestDigest, CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: d, RootFSDigest: d, GuestAgentDigest: "sha256:" + taskGuestDigest, FirecrackerVersion: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer func() { stop() }()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	p := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "Output"}, 201)["project_id"]
	admin := token
	member := requestJSON(t, server, "POST", "/api/v1/users", admin, "member", 0, map[string]any{"name": "Runner", "role": "member"}, 201)["user_id"]
	update := func(stmt string, args ...any) {
		t.Helper()
		tag, err := db.Exec(ctx, stmt, args...)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatal("fixture update", err)
		}
	}
	grant := func() {
		update("INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,'editor')", owner.TenantID, p, member)
	}
	grant()
	token = requestJSON(t, server, "POST", "/api/v1/api-keys", admin, "member-key", 0, map[string]any{"user_id": member, "name": "Compute", "expires_at": time.Now().Add(time.Hour)}, 201)["token"].(string)
	create := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "box", 0, map[string]any{"project_id": p, "template_id": "stream-template"}, 202)
	requireRuntimeOperation(t, server, token, create)
	box := create["resource_id"]
	c := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	args := map[string]any{"sandbox_id": box, "executable": "/bin/true", "args": []string{}, "working_dir": ".", "timeout_seconds": 10, "idempotency_key": "exec"}
	update("UPDATE tenants SET object_quota_bytes=16777215 WHERE id=$1", owner.TenantID)
	callMCP(t, ctx, c, "sandbox_exec_start", args, "error", "QUOTA_EXCEEDED")
	if g.calls.Load() != 0 {
		t.Fatal("execution dispatched without output reservation")
	}
	update("UPDATE tenants SET object_quota_bytes=8589934592 WHERE id=$1", owner.TenantID)
	op := callMCP(t, ctx, c, "sandbox_exec_start", args, "accepted", "")
	requireRuntimeOperation(t, server, token, op)
	id := op["execution_id"].(string)
	path := "/api/v1/executions/" + id + "?output_stream=stdout"
	requestJSON(t, server, "GET", path, other, "", 0, nil, 404)
	requestJSON(t, server, "GET", path, admin, "", 0, nil, 404)
	update("DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3", owner.TenantID, p, member)
	requestJSON(t, server, "GET", path, token, "", 0, nil, 404)
	grant()
	page := requestJSON(t, server, "GET", path+"&max_output_bytes=262143", token, "", 0, nil, 200)["page"].(map[string]any)
	if page["size_bytes"] != float64(262143) || page["eof"] != false || page["incomplete"] != false {
		t.Fatal("first page")
	}
	read := map[string]any{"sandbox_id": box, "execution_id": id, "output_cursor": page["next_cursor"], "output_stream": "stderr"}
	callMCP(t, ctx, c, "sandbox_exec_get", read, "error", "INVALID_ARGUMENT")
	read["output_stream"] = "stdout"
	last := callMCP(t, ctx, c, "sandbox_exec_get", read, "ok", "")["page"].(map[string]any)
	if last["data_base64"] != base64.StdEncoding.EncodeToString([]byte{9, 255, 0, 8, 9}) || last["eof"] != true || g.calls.Load() != 1 {
		t.Fatal("last page or duplicated command")
	}
	args["idempotency_key"] = "interrupted"
	next := callMCP(t, ctx, c, "sandbox_exec_start", args, "accepted", "")
	requireRuntimeOperation(t, server, token, next)
	lost := requestJSON(t, server, "GET", "/api/v1/executions/"+next["execution_id"].(string)+"?output_stream=stdout", token, "", 0, nil, 200)["page"].(map[string]any)
	if lost["eof"] != false || lost["incomplete"] != true || g.calls.Load() != 2 {
		t.Fatal("gap was hidden")
	}
	stop()
	stop = func() {}
	if _, err = db.Exec(ctx, "UPDATE operations SET completed_at=now()-interval '25 hours' WHERE tenant_id=$1 AND id=$2", owner.TenantID, op["operation_id"]); err != nil {
		t.Fatal(err)
	}
	requestJSON(t, server, "GET", path, token, "", 0, nil, 410)
	callMCP(t, ctx, c, "sandbox_exec_get", read, "error", "EXECUTION_OUTPUT_EXPIRED")
	old := requestJSON(t, server, "GET", "/api/v1/executions/"+id, token, "", 0, nil, 200)
	if old["stdout"] != "" || old["stderr"] != "" || old["output_mode"] != "expired" {
		t.Fatal("expired output preview exposed")
	}
	stop = runFixtureWorker(ctx, server.Service)
	for {
		var purged bool
		if err = db.QueryRow(ctx, "SELECT purged AND NOT EXISTS(SELECT 1 FROM runtime_execution_chunks WHERE execution_id=$1) FROM runtime_execution_outputs WHERE execution_id=$1", id).Scan(&purged); err != nil {
			t.Fatal(err)
		}
		if purged {
			break
		}
		select {
		case <-time.After(80 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal("retention")
		}
	}
}
