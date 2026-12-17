package httpapi

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type leasedVolumeHost struct {
	*volumeFixture
	owner        string
	disconnected atomic.Bool
}

func (f *leasedVolumeHost) Fingerprint() string { return f.owner }
func (f *leasedVolumeHost) ObserveNativeHost(context.Context) (runtime.NativeHostStatus, error) {
	if f.disconnected.Load() {
		return runtime.NativeHostStatus{}, &runtime.Error{Code: "NATIVE_UNVERIFIED", Status: 503}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var active int
	for _, b := range f.instances {
		if b.State == "running" {
			active++
		}
	}
	return runtime.NativeHostStatus{Agent: "integration", Architecture: "amd64", Firecracker: runtime.NativeFirecrackerVersion, KVM: true,
		CPUCount: 4, MemoryMiB: 4096, AvailableMemoryMiB: 3072, Slots: 3, ActiveGuests: active, MaxGuestCPU: 2, MaxGuestMemoryMiB: 1024,
		MaxGuestDiskMiB: 8192, DiskAvailable: 1 << 30, GuestDiskBytes: 1 << 20}, nil
}

func TestPostgresVolumeExpiredUnreachableWriter(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	a, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "GIT-024", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var original *leasedVolumeHost
	for _, name := range []string{"a", "b"} {
		guest := &leasedVolumeHost{owner: platform.NewID("volume-owner"), volumeFixture: &volumeFixture{
			powerFixture: &powerFixture{sessionRuntimeFixture: &sessionRuntimeFixture{&taskGuestFixture{instances: map[string]runtime.Instance{}, roots: map[string]*os.Root{}, staging: t.TempDir()}}},
			records:      map[string]runtime.VolumeReceipt{}}}
		if name == "a" {
			original = guest
		}
		if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: a.TenantID, InstanceID: "volume-" + name, TemplateRevisionID: "template-" + name, BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: guest}); err != nil {
			t.Fatal(err)
		}
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	get := func(path string) map[string]any { return requestJSON(t, server, "GET", path, token, "", 0, nil, 200) }
	version := func(path string) int { return int(get(path)["version"].(float64)) }
	op := func(path, key string, v int, data any) string {
		r := requestJSON(t, server, "POST", path, token, key, v, data, 202)
		requireRuntimeOperation(t, server, token, r)
		return r["resource_id"].(string)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]string{"name": "Volume outage"}, 201)
	const volumes = "/api/v1/volumes"
	const boxes = "/api/v1/sandboxes/"
	id := op(volumes, "disk", 0, map[string]any{"storage_profile_id": "volume-a", "name": "test", "size_mb": 64})
	disk := volumes + "/" + id
	createStopped := func(host string) string {
		id := op("/api/v1/sandboxes", "box-"+host, 0, map[string]any{"template_id": "template-" + host, "project_id": project["project_id"], "memory_mb": 512, "vcpu": 1})
		op(boxes+id+"/stop", "stop-"+host, version(boxes+id), map[string]any{})
		return id
	}
	writer := createStopped("a")
	target := createStopped("b")
	op(disk+"/attachments", "attach", version(disk), map[string]string{"sandbox_id": writer})
	prior := get(disk)
	if prior["observed_mount_state"] != "mounted" || prior["fencing_epoch"] != float64(1) {
		t.Fatal("first mount was not confirmed")
	}
	// Inject expiration on the attachment only. The Guest and its original
	// claim remain live. Losing the control channel does not stop the writer.
	command, err := db.Exec(ctx, `UPDATE volume_attachments SET expires_at=clock_timestamp()-interval '1s' WHERE tenant_id=$1 AND volume_id=$2 AND sandbox_id=$3 AND state='mounted'`, a.TenantID, id, writer)
	if err != nil || command.RowsAffected() != 1 {
		t.Fatalf("expire attachment: %v", err)
	}
	if get(disk)["state"] != "uncertain" {
		t.Fatal("expired mount reported as available")
	}
	original.disconnected.Store(true)
	host := requestJSON(t, server, "POST", "/api/v1/hosts/volume-a/probe", token, "disconnect", 0, map[string]any{}, 200)
	if host["health"] != "unknown" || host["reserved_guests"] != float64(1) {
		t.Fatal("uncertain owner or reservation was forgotten")
	}
	if r := get(boxes + writer + "/readiness"); r["workspace_ready"] != false || r["volume_state"] != "uncertain" || r["guest_agent_ready"] != false {
		t.Fatal("unverified writer remained ready")
	}
	before := version(disk)
	deny := requestJSON(t, server, "POST", disk+"/attachments", token, "no-reuse", before, map[string]string{"sandbox_id": target}, 409)
	if deny["code"] != "ATTACHMENT_UNCERTAIN" {
		t.Fatalf("unexpected rejection: %v", deny["code"])
	}
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	callMCP(t, ctx, mcp, "volume_attach", map[string]any{"volume_id": id, "sandbox_id": target, "mount_path": ".", "expected_version": before, "idempotency_key": "no-reuse-mcp"}, "error", "ATTACHMENT_UNCERTAIN")
	now := get(disk)
	if now["attached_sandbox_id"] != writer || now["observed_mount_state"] != "uncertain" || now["fencing_epoch"] != prior["fencing_epoch"] || version(disk) != before || get(boxes + target)["state"] != "STOPPED" {
		t.Fatal("attempted reattachment changed ownership, epoch or target")
	}
	original.mu.Lock()
	old := original.records[id]
	oldLive := original.instances[old.OwnerID].State == "running"
	original.mu.Unlock()
	if !oldLive || old.Epoch != 1 {
		t.Fatal("fixture lost the source writer")
	}
	t.Log("GIT-024: lease expired and Host offline; REST and MCP rejected, attachment retained, readiness false")
}
