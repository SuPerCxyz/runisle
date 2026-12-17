package httpapi

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type observedCatalogGuest struct {
	*catalogGuest
	online atomic.Bool
	slots  int
}

func (g *observedCatalogGuest) ObserveNativeHost(context.Context) (runtime.NativeHostStatus, error) {
	if !g.online.Load() {
		return runtime.NativeHostStatus{}, &runtime.Error{Code: "NATIVE_UNVERIFIED", Status: 503}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var active int
	for _, instance := range g.instances {
		if instance.State == "running" {
			active++
		}
	}
	return runtime.NativeHostStatus{Agent: "integration", Architecture: "amd64", Firecracker: runtime.NativeFirecrackerVersion,
		KVM: true, CPUCount: 4, MemoryMiB: 4096, AvailableMemoryMiB: 3072, Slots: g.slots, ActiveGuests: active,
		MaxGuestCPU: 2, MaxGuestMemoryMiB: 1024, MaxGuestDiskMiB: 8192, DiskAvailable: 1 << 30, GuestDiskBytes: 1 << 20}, nil
}

func nativeHostIntegrationBinding(name, instance, template string, slots int) (platform.RuntimeBinding, *observedCatalogGuest) {
	binding := catalogFixture(name, false)
	guest := &observedCatalogGuest{catalogGuest: binding.Provider.(*catalogGuest), slots: slots}
	guest.online.Store(true)
	binding.Provider, binding.InstanceID, binding.TemplateRevisionID = guest, instance, template
	return binding, guest
}

func TestPostgresNativeHostsPlacement(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL database")
	}
	ctx, stop := context.WithTimeout(t.Context(), 50*time.Second)
	defer stop()
	server := startTestServer(t, ctx, dsn, openAPIRegistry(t), false, filepath.Join(t.TempDir(), "objects"))
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Native Host placement", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Other Native Host tenant", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	viewer := requestJSON(t, server, "POST", "/api/v1/users", token, "native-host-viewer", 0, map[string]any{
		"name": "Viewer", "role": "viewer",
	}, 201)
	viewerKey := requestJSON(t, server, "POST", "/api/v1/api-keys", token, "native-host-viewer-key", 0, map[string]any{
		"user_id": viewer["user_id"], "name": "Viewer key", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
	}, 201)
	viewerToken := viewerKey["token"].(string)
	first, firstGuest := nativeHostIntegrationBinding("a", "host-a", "image-a", 1)
	second, secondGuest := nativeHostIntegrationBinding("a", "host-b", "image-b", 1)
	secondGuest.identity = "manager-b"
	for _, binding := range []platform.RuntimeBinding{first, second} {
		binding.TenantID = owner.TenantID
		if err := server.ConfigureRuntime(ctx, binding); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	base, firstPath, secondPath := "/api/v1/hosts", "/api/v1/hosts/host-a", "/api/v1/hosts/host-b"
	page := requestJSON(t, server, "GET", base+"?limit=1", token, "", 0, nil, 200)
	if page["next_cursor"] != "host-a" || len(page["items"].([]any)) != 1 {
		t.Fatalf("invalid Native Host page: %+v", page)
	}
	page = requestJSON(t, server, "GET", base+"?cursor=host-a", token, "", 0, nil, 200)
	if page["next_cursor"] != nil || page["items"].([]any)[0].(map[string]any)["host_id"] != "host-b" {
		t.Fatalf("invalid Native Host cursor: %+v", page)
	}
	requestJSON(t, server, "GET", firstPath, outsider, "", 0, nil, 404)
	requestJSON(t, server, "GET", base, viewerToken, "", 0, nil, 403)
	requestJSON(t, server, "POST", firstPath+"/probe", viewerToken, "viewer-probe", 0, map[string]any{}, 403)
	if foreign := requestJSON(t, server, "GET", base, outsider, "", 0, nil, 200); len(foreign["items"].([]any)) != 0 {
		t.Fatal("native hosts from another tenant were disclosed")
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "native-host-project", 0, map[string]any{"name": "Host placement"}, 201)
	id := project["project_id"].(string)
	exact := map[string]any{"project_id": id, "template_id": first.TemplateRevisionID, "vcpu": 1, "memory_mb": 512}
	incompatible := map[string]any{"project_id": id, "template_id": first.TemplateRevisionID, "vcpu": 3, "memory_mb": 512}
	if reason := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "incompatible", 0, incompatible, 409)["code"]; reason != "NATIVE_HOST_INCOMPATIBLE" {
		t.Fatalf("wrong incompatible host response: %v", reason)
	}
	type allocation struct {
		status int
		op     platform.Operation
		err    error
	}
	queued := make(chan allocation, 2)
	var group sync.WaitGroup
	for _, key := range []string{"parallel-one", "parallel-two"} {
		group.Go(func() {
			op, err := server.CreateSandbox(ctx, platform.Command{Actor: owner, RequestID: key, Key: key}, platform.CreateSandbox{
				ProjectID: id, TemplateID: first.TemplateRevisionID, CPUCount: 1, MemoryMB: 512,
			})
			var problem *platform.Error
			status := http.StatusAccepted
			if err != nil {
				status = http.StatusInternalServerError
				if errors.As(err, &problem) && problem.Code == "NATIVE_CAPACITY_UNAVAILABLE" {
					status = problem.Status
				}
			}
			queued <- allocation{status: status, op: op, err: err}
		})
	}
	group.Wait()
	close(queued)
	var accepted *string
	for result := range queued {
		switch result.status {
		case http.StatusAccepted:
			if accepted != nil || result.op.ResourceID == nil {
				t.Fatal("parallel placement exceeded the verified Host capacity")
			}
			waitMatrixOperation(t, ctx, server, token, map[string]any{"operation_id": result.op.ID})
			accepted = result.op.ResourceID
		case http.StatusServiceUnavailable:
		default:
			t.Fatalf("placement failed unexpectedly: %v", result.err)
		}
	}
	if accepted == nil {
		t.Fatal("no sandbox received the available reservation")
	}
	boxPath := "/api/v1/sandboxes/" + *accepted
	host := requestJSON(t, server, "GET", firstPath, token, "", 0, nil, 200)
	if host["reserved_guests"] != float64(1) || host["reserved_memory_mib"] != float64(512+runtime.NativeVMMOverheadMiB) {
		t.Fatalf("capacity reservation is missing: %+v", host)
	}
	draining := map[string]any{"scheduling": "draining"}
	host = requestJSON(t, server, "PATCH", firstPath+"/scheduling", token, "drain", 1, draining, 200)
	if host["scheduling"] != "draining" || host["version"] != float64(2) {
		t.Fatalf("drain failed: %+v", host)
	}
	requestJSON(t, server, "PATCH", firstPath+"/scheduling", token, "drain", 1, draining, 200)
	requestJSON(t, server, "PATCH", firstPath+"/scheduling", token, "stale-scheduling", 1, map[string]any{"scheduling": "active"}, 409)
	requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "reject-drained", 0, exact, 409)
	fallback, err := server.CreateSandbox(ctx, platform.Command{Actor: owner, RequestID: "fallback", Key: "fallback"}, platform.CreateSandbox{
		ProjectID: id, CPUCount: 1, MemoryMB: 512,
	})
	if err != nil {
		t.Fatal(err)
	}
	waitMatrixOperation(t, ctx, server, token, map[string]any{"operation_id": fallback.ID})
	secondBox := "/api/v1/sandboxes/" + *fallback.ResourceID
	if box := requestJSON(t, server, "GET", secondBox, token, "", 0, nil, 200); box["runtime_instance_id"] != "host-b" {
		t.Fatal("unbound request did not select the available identical build")
	}
	requestJSON(t, server, "PATCH", secondPath+"/scheduling", token, "maintenance", 1, map[string]any{"scheduling": "maintenance"}, 200)
	requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "reject-maintenance", 0, map[string]any{
		"project_id": id, "template_id": second.TemplateRevisionID, "vcpu": 1, "memory_mb": 512,
	}, 409)
	requestJSON(t, server, "PATCH", firstPath+"/scheduling", viewerToken, "reject-viewer-change", 2, map[string]any{"scheduling": "active"}, 403)
	firstGuest.online.Store(false)
	host = requestJSON(t, server, "POST", firstPath+"/probe", token, "lose-host", 0, map[string]any{}, 200)
	if host["health"] != "unknown" || host["reserved_guests"] != float64(1) {
		t.Fatal("Host loss falsely released the reservation")
	}
	box := requestJSON(t, server, "GET", boxPath, token, "", 0, nil, 200)
	if box["state"] != "UNKNOWN" || box["guest_agent_ready"] != false || box["runtime_instance_id"] != "host-a" {
		t.Fatalf("disconnected sandbox state changed owner or looked ready: %+v", box)
	}
	readiness := requestJSON(t, server, "GET", boxPath+"/readiness", token, "", 0, nil, 200)
	if readiness["guest_agent_ready"] != false || readiness["pty_supported"] != false || readiness["tools_ready"] != false ||
		len(readiness["supported_debug_adapters"].([]any)) != 0 {
		t.Fatalf("disconnected Guest reported readiness: %+v", readiness)
	}
	if list := requestJSON(t, server, "GET", "/api/v1/sandboxes?state=UNKNOWN", token, "", 0, nil, 200); len(list["items"].([]any)) != 1 {
		t.Fatalf("the sandbox state filter did not reflect disconnection: %+v", list)
	}
	requestJSON(t, server, "POST", boxPath+"/exec", token, "offline-exec", 0, map[string]any{
		"executable": "/usr/bin/uname", "args": []string{}, "working_dir": "/workspace", "timeout_seconds": 4,
	}, 503)
	firstGuest.online.Store(true)
	requestJSON(t, server, "POST", firstPath+"/probe", token, "host-returns", 0, map[string]any{}, 200)
	waitMatrixCondition(t, ctx, func() bool {
		box = requestJSON(t, server, "GET", boxPath, token, "", 0, nil, 200)
		return box["state"] == "RUNNING" && box["guest_agent_ready"] == true
	})
	if box["runtime_instance_id"] != "host-a" {
		t.Fatal("the worker reconciled through a different host")
	}
	for _, path := range []string{boxPath, secondBox} {
		waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "DELETE", path, token, "destroy-"+filepath.Base(path), 0, map[string]any{}, 202))
	}
	host = requestJSON(t, server, "GET", firstPath, token, "", 0, nil, 200)
	if host["reserved_guests"] != float64(0) {
		t.Fatal("verified cleanup did not release capacity")
	}
	requestJSON(t, server, "PATCH", firstPath+"/scheduling", token, "enable-a", 2, map[string]any{"scheduling": "active"}, 200)
	t.Log("tenant isolation, placement contention, drain CAS, same-build fallback, stale ownership, reconnect and cleanup verified")
}
