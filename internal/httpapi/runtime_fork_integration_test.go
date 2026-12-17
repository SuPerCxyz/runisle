package httpapi

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"runisle/internal/platform"
	"runisle/internal/runtime"
)

// The first create receipt is lost after the VM has booted. A second request
// can be held while the issuing key is revoked.
type forkFixture struct {
	httpSnapshotFixture
	mu       sync.Mutex
	children map[string]runtime.Instance
	held     chan struct{}
	release  chan struct{}
}

func (*forkFixture) AllowsDiskFork() bool { return true }
func (f *forkFixture) Hibernate(ctx context.Context, ref runtime.Ref, id string) (runtime.NativeSnapshot, error) {
	_, err := f.httpSnapshotFixture.Hibernate(ctx, ref, id)
	f.snapshot.CPUCount, f.snapshot.MemoryMB, f.snapshot.Deadline = f.instance.CPUCount, f.instance.MemoryMB, f.instance.EndAt
	return f.snapshot, err
}

func (f *forkFixture) ForkDisk(ctx context.Context, src runtime.DiskForkSource, req runtime.CreateRequest) (runtime.Instance, error) {
	f.mu.Lock()
	if src.Ref != f.ref || src.SnapshotID != f.snapshot.ID || src.WorkDisk != f.snapshot.WorkDisk || req.CreationKey == f.ref.ID ||
		req.HardDeadline.After(f.snapshot.Deadline) || req.NativeWorkspace != nil || req.MemoryMB != f.instance.MemoryMB || req.CPUCount != f.instance.CPUCount {
		f.mu.Unlock()
		return runtime.Instance{}, &runtime.Error{Code: "SNAPSHOT_INCOMPATIBLE", Status: 409}
	}
	child := runtime.Instance{ID: req.CreationKey, State: "running", MemoryMB: req.MemoryMB, CPUCount: req.CPUCount, EndAt: req.HardDeadline}
	f.children[child.ID] = child
	count := len(f.children)
	f.mu.Unlock()
	if count == 1 {
		return runtime.Instance{}, &runtime.Error{Code: "PROVIDER_OUTCOME_UNKNOWN", Status: 503, Uncertain: true}
	}
	if count == 2 {
		close(f.held)
		select {
		case <-ctx.Done():
			return runtime.Instance{}, ctx.Err()
		case <-f.release:
		}
	}
	return child, nil
}
func (f *forkFixture) FindCreation(ctx context.Context, key string) (runtime.Instance, error) {
	return f.Get(ctx, runtime.Ref{ID: key, CreationKey: key})
}
func (f *forkFixture) Get(ctx context.Context, ref runtime.Ref) (runtime.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if child, ok := f.children[ref.ID]; ok && ref.ID == ref.CreationKey {
		return child, nil
	}
	return f.httpSnapshotFixture.Get(ctx, ref)
}
func (f *forkFixture) Kill(_ context.Context, ref runtime.Ref) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	child, ok := f.children[ref.ID]
	if !ok || child.ID != ref.CreationKey {
		return &runtime.Error{Code: "PROVIDER_NOT_FOUND", Status: 404}
	}
	child.State = "stopped"
	f.children[child.ID] = child
	return nil
}

func TestPostgresSandboxFork(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 32*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	actor, admin, err := server.Service.Bootstrap(ctx, platform.NewID("clones"), "Cold disk clones", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	_, foreign, err := server.Service.Bootstrap(ctx, platform.NewID("foreign"), "Foreign", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	provider := &forkFixture{children: map[string]runtime.Instance{}, held: make(chan struct{}), release: make(chan struct{})}
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: actor.TenantID, InstanceID: "fork-host", TemplateRevisionID: "fork-build",
		BuildRef: "sha256:" + strings.Repeat("b", 64), BuildMarkerSHA256: strings.Repeat("a", 64), Provider: provider}); err != nil {
		t.Fatal(err)
	}
	key := func(user, name string) map[string]any {
		return requestJSON(t, server, "POST", "/api/v1/api-keys", admin, "key-"+name, 0, map[string]any{"user_id": user, "name": name,
			"expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}, 201)
	}
	member, err := server.CreateUser(ctx, platform.Command{Actor: actor, Key: "member", RequestID: platform.NewID("req")}, "Project owner", "member")
	if err != nil {
		t.Fatal(err)
	}
	memberKey := key(member.ID, "member")["token"].(string)
	project := requestJSON(t, server, "POST", "/api/v1/projects", memberKey, "project", 0, map[string]string{"name": "Cloning"}, 201)
	stop := runFixtureWorker(ctx, server.Service)
	defer func() { stop() }()
	op := requestJSON(t, server, "POST", "/api/v1/sandboxes", memberKey, "source", 0, map[string]any{"project_id": project["project_id"], "template_id": "fork-build"}, 202)
	requireRuntimeOperation(t, server, memberKey, op)
	id := op["resource_id"].(string)
	path := "/api/v1/sandboxes/" + id
	get := func(path string) map[string]any {
		return requestJSON(t, server, "GET", path, memberKey, "", 0, nil, 200)
	}
	post := func(token, key string, version int, fields map[string]any, want int) map[string]any {
		t.Helper()
		return requestJSON(t, server, "POST", path+"/fork", token, key, version, fields, want)
	}
	post(memberKey, "busy", 0, map[string]any{}, 409)
	requireRuntimeOperation(t, server, memberKey, requestJSON(t, server, "POST", path+"/hibernate", memberKey, "freeze", 0, map[string]any{}, 202))
	parent := get(path)
	status := get(path + "/readiness")
	version := int(parent["version"].(float64))
	source := status["fork_snapshot_id"].(string)
	if requestJSON(t, server, "GET", path+"/readiness", admin, "", 0, nil, 200)["fork_snapshot_id"] != nil {
		t.Fatal("administrator obtained private fork source")
	}
	post(foreign, "foreign", 0, map[string]any{}, 404)
	post(memberKey, "wrong", version, map[string]any{"snapshot_id": "other"}, 404)
	post(memberKey, "stale", version+1, map[string]any{}, 409)
	post(memberKey, "injected", version, map[string]any{"project_id": project["project_id"]}, 400)
	post(memberKey, "empty-name", version, map[string]any{"name": "   "}, 400)
	client := connectMCP(t, ctx, mcpHTTP(server, memberKey), "2025-11-25")
	clone := callMCP(t, ctx, client, "sandbox_fork", map[string]any{"sandbox_id": id, "snapshot_id": source, "name": "Independent", "idempotency_key": "one", "expected_version": version}, "accepted", "")
	requireRuntimeOperation(t, server, memberKey, clone)
	fields := map[string]any{"snapshot_id": source, "name": "Independent"}
	replay := post(memberKey, "one", version, fields, 202)
	if replay["operation_id"] != clone["operation_id"] || replay["resource_id"] == id {
		t.Fatal("the clone operation was not idempotent")
	}
	post(memberKey, "one", version, map[string]any{"name": "different"}, 409)
	other := key(member.ID, "other")
	post(other["token"].(string), "one", version, fields, 409)
	childPath := "/api/v1/sandboxes/" + clone["resource_id"].(string)
	child, ready := get(childPath), get(childPath+"/readiness")
	if child["state"] != "RUNNING" || ready["guest_agent_ready"] != true || ready["display_name"] != "Independent" ||
		child["project_id"] != project["project_id"] || child["provider_sandbox_id"] == parent["provider_sandbox_id"] || ready["incarnation_id"] == status["incarnation_id"] {
		t.Fatal("the clone lost its name, ownership or execution identity")
	}
	requestJSON(t, server, "GET", childPath, foreign, "", 0, nil, 404)
	requestJSON(t, server, "PATCH", childPath+"/lifecycle-policy", admin, "expire-child", int(child["version"].(float64)), map[string]any{
		"policy": map[string]any{"delete_at": time.Now().UTC().Add(1250 * time.Millisecond).Format(time.RFC3339Nano)}}, 200)
	until := time.Now().Add(8 * time.Second)
	for get(childPath)["state"] != "DELETED" {
		if time.Now().After(until) {
			t.Fatal("the child was not reclaimed")
		}
		time.Sleep(150 * time.Millisecond)
	}
	receipt := get(childPath + "/readiness")
	proof, ok := receipt["hard_expiry"].(map[string]any)
	if !ok || proof["reason"] != "delete_at" || proof["state"] != "DELETED" || receipt["guest_agent_ready"] != false {
		t.Fatal("the child has no verified scheduled deletion receipt")
	}
	requireRuntimeOperation(t, server, admin, proof)
	if get(path)["version"] != parent["version"] || get(path + "/readiness")["fork_snapshot_id"] != source {
		t.Fatal("creating or deleting a clone changed the parent")
	}
	held := post(other["token"].(string), "revoked", version, map[string]any{}, 202)
	select {
	case <-provider.held:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	requestJSON(t, server, "DELETE", "/api/v1/api-keys/"+other["api_key_id"].(string), admin, "revoke", 0, nil, 200)
	close(provider.release)
	waitRuntimeOperation(t, server, admin, held, "failed")
	heldPath := "/api/v1/sandboxes/" + held["resource_id"].(string)
	if box, r := get(heldPath), get(heldPath+"/readiness"); box["state"] != "UNKNOWN" || box["provider_sandbox_id"] == nil || r["desired_state"] != "KILLED" || r["guest_agent_ready"] != false {
		t.Fatal("a revoked actor's clone was published or lost")
	}
	requireRuntimeOperation(t, server, admin, requestJSON(t, server, "DELETE", heldPath, admin, "cleanup", 0, map[string]any{}, 202))

	stop()
	stale := post(memberKey, "moved", version, fields, 202)
	requestJSON(t, server, "POST", path+"/restore", admin, "not-owner", version, map[string]any{"snapshot_id": source}, 403)
	resume := requestJSON(t, server, "POST", path+"/unhibernate", memberKey, "resume", version, map[string]any{}, 202)
	stop = runFixtureWorker(ctx, server.Service)
	waitRuntimeOperation(t, server, admin, stale, "failed")
	requireRuntimeOperation(t, server, admin, resume)
	if get(path)["state"] != "RUNNING" || get(path + "/readiness")["fork_snapshot_id"] != nil {
		t.Fatal("the source snapshot was consumed by a clone")
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.children) != 2 {
		t.Fatal("a stale or replayed request dispatched a clone")
	}
	for _, instance := range provider.children {
		if instance.State != "stopped" {
			t.Fatal("child leaked")
		}
	}
}
