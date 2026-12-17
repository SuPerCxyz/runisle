package httpapi

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type volumeFixture struct {
	*powerFixture
	records map[string]runtime.VolumeReceipt
}

func (*volumeFixture) AllowsVolumes() bool { return true }
func (f *volumeFixture) Volume(_ context.Context, r runtime.VolumeRequest) (runtime.VolumeReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.records[r.VolumeID]
	switch r.Action {
	case "create", "backup", "restore":
		v = runtime.VolumeReceipt{VolumeID: r.VolumeID, SizeMiB: r.SizeMiB, FilesystemID: r.FilesystemID}
		if r.Action != "create" {
			v.SHA256 = strings.Repeat("a", 64)
		}
	case "extend":
		v.SizeMiB = r.SizeMiB
	case "verify":
		v.SHA256 = strings.Repeat("a", 64)
	case "delete":
		delete(f.records, r.VolumeID)
		return v, nil
	}
	f.records[v.VolumeID] = v
	return v, nil
}

func (f *volumeFixture) Create(ctx context.Context, r runtime.CreateRequest) (runtime.Instance, error) {
	b, err := f.powerFixture.Create(ctx, r)
	if err != nil {
		return b, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b.Volume = r.Volume
	if r.Volume != nil {
		v := f.records[r.Volume.VolumeID]
		v.OwnerID = b.ID
		v.Epoch = r.Volume.Epoch
		f.records[v.VolumeID] = v
	}
	f.instances[b.ID] = b
	return b, nil
}

func (f *volumeFixture) Probe(ctx context.Context, r runtime.Ref, marker string) (runtime.Readiness, error) {
	ready, err := f.powerFixture.Probe(ctx, r, marker)
	f.mu.Lock()
	defer f.mu.Unlock()
	ready.Volume = f.instances[r.ID].Volume
	return ready, err
}
func (f *volumeFixture) GracefulStop(ctx context.Context, r runtime.Ref) error {
	if err := f.powerFixture.GracefulStop(ctx, r); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.instances[r.ID]
	b.ScratchPreserved = b.Volume == nil
	if b.Volume != nil {
		v := f.records[b.Volume.VolumeID]
		v.OwnerID = ""
		f.records[v.VolumeID] = v
	}
	f.instances[r.ID] = b
	return nil
}
func TestPostgresNativeVolumes(t *testing.T) {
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
	_, other, err := server.Bootstrap(ctx, platform.NewID("power-foreign"), "Outside", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	guest := &volumeFixture{powerFixture: &powerFixture{sessionRuntimeFixture: &sessionRuntimeFixture{&taskGuestFixture{instances: map[string]runtime.Instance{}, roots: map[string]*os.Root{}, staging: t.TempDir()}}}, records: map[string]runtime.VolumeReceipt{}}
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
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	const base = "/api/v1/volumes"
	get := func(path string) map[string]any {
		t.Helper()
		return requestJSON(t, server, "GET", path, token, "", 0, nil, 200)
	}
	version := func(path string) int { t.Helper(); return int(get(path)["version"].(float64)) }
	op := func(method, path, key string, version int, input any) map[string]any {
		t.Helper()
		r := requestJSON(t, server, method, path, token, key, version, input, 202)
		requireRuntimeOperation(t, server, token, r)
		return r
	}
	input := map[string]any{"name": "Volume", "size_mb": 64}
	pending := requestJSON(t, server, "POST", base, token, "cancel-disk", 0, input, 202)
	cancelled := requestJSON(t, server, "POST", "/api/v1/operations/"+pending["operation_id"].(string)+"/cancel", token, "cancel-volume", 0, nil, 200)
	if cancelled["state"] != "cancelled" || len(get(base)["items"].([]any)) != 0 {
		t.Fatal("cancelled volume leaked a disk or reservation")
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer func() { stop() }()
	requestJSON(t, server, "POST", base, token, "bad-size", 0, map[string]any{"name": "Bad", "size_mb": 63}, 400)
	created := op("POST", base, "new-disk", 0, input)
	input["idempotency_key"] = "new-disk"
	replay := callMCP(t, ctx, client, "volume_create", input, "accepted", "")
	if created["operation_id"] != replay["operation_id"] {
		t.Fatal("volume replay changed the operation")
	}
	id := created["resource_id"].(string)
	disk := base + "/" + id
	requestJSON(t, server, "GET", disk, other, "", 0, nil, 404)
	if get(disk)["state"] != "available" {
		t.Fatal("missing disk")
	}
	listed := callMCP(t, ctx, client, "volume_list", map[string]any{}, "ok", "")
	if len(listed["items"].([]any)) != 1 {
		t.Fatal("list mismatch")
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]string{"name": "Volume project"}, 201)
	box := op("POST", "/api/v1/sandboxes", "box", 0, map[string]any{"project_id": project["project_id"], "template_id": "power-template", "lifecycle_policy": map[string]any{"max_runtime_seconds": 90}})
	sandbox := box["resource_id"].(string)
	path := "/api/v1/sandboxes/" + sandbox
	target := map[string]any{"sandbox_id": sandbox}
	requestJSON(t, server, "POST", disk+"/attachments", token, "running", version(disk), target, 409)
	op("POST", path+"/stop", "stop-box", version(path), map[string]any{})
	requestJSON(t, server, "POST", disk+"/attachments", token, "bad-path", version(disk), map[string]any{"sandbox_id": sandbox, "mount_path": "extra"}, 422)
	before := version(disk)
	mounted := callMCP(t, ctx, client, "volume_attach", map[string]any{"sandbox_id": sandbox, "volume_id": id, "mount_path": ".", "expected_version": before, "idempotency_key": "attach"}, "accepted", "")
	requireRuntimeOperation(t, server, token, mounted)
	if replayed := op("POST", disk+"/attachments", "attach", before, target); replayed["operation_id"] != mounted["operation_id"] {
		t.Fatal("attachment replay changed")
	}
	if get(disk)["observed_mount_state"] != "mounted" || get(path + "/readiness")["volume_id"] != id {
		t.Fatal("missing mount receipt")
	}
	requestJSON(t, server, "DELETE", disk+"/attachments/"+sandbox, token, "detach-busy", version(disk), map[string]any{}, 409)
	requestJSON(t, server, "PATCH", disk, token, "resize-busy", version(disk), map[string]any{"size_mb": 96}, 409)
	requestJSON(t, server, "POST", disk+"/deletion-grant", token, "attached-grant", version(disk), map[string]any{}, 409)
	op("POST", path+"/stop", "stop-volume", version(path), map[string]any{})
	if get(disk)["observed_mount_state"] != "offline" {
		t.Fatal("missing offline receipt")
	}
	op("POST", path+"/start", "restart-volume", version(path), map[string]any{})
	if get(disk)["fencing_epoch"] != float64(2) {
		t.Fatal("missing renewed epoch")
	}
	op("POST", path+"/stop", "stop-volume-again", version(path), map[string]any{})
	callMCP(t, ctx, client, "volume_detach", map[string]any{"sandbox_id": sandbox, "volume_id": id, "expected_version": version(disk), "idempotency_key": "detach"}, "ok", "")
	if get(disk)["state"] != "available" || get(path + "/readiness")["volume_id"] != nil {
		t.Fatal("missing detach receipt")
	}
	op("PATCH", disk, "grow", version(disk), map[string]any{"size_mb": 96})
	if get(disk)["size_mb"] != float64(96) || get(disk)["verified_size_mb"] != float64(64) {
		t.Fatal("filesystem growth was published before Guest proof")
	}
	saved := op("POST", disk+"/backup", "backup", version(disk), map[string]string{"name": "Save"})
	backup := base + "/" + saved["resource_id"].(string)
	op("POST", backup+"/verify", "verify", version(backup), map[string]any{})
	restored := op("POST", backup+"/restore", "restore", version(backup), map[string]string{"name": "Restore"})
	clone := base + "/" + restored["resource_id"].(string)
	if get(clone)["sha256"] != get(backup)["sha256"] || get(clone)["backup"] != false {
		t.Fatal("missing restored receipt")
	}
	requestJSON(t, server, "DELETE", clone, token, "unapproved", version(clone), map[string]any{}, 409)
	preview := get("/api/v1/projects/" + project["project_id"].(string) + "/deletion")
	var records float64
	for _, entry := range preview["blockers"].([]any) {
		blocker := entry.(map[string]any)
		if blocker["kind"] == "volumes" {
			records = blocker["count"].(float64)
		}
	}
	if records != 3 {
		t.Fatalf("retention preview must protect all physical volumes, got %v", records)
	}
	requestJSON(t, server, "POST", backup+"/deletion-grant", token, "grant-backup", version(backup), map[string]any{}, 200)
	if r := requestJSON(t, server, "DELETE", backup, token, "delete-referenced-backup", version(backup), map[string]any{}, 409); r["code"] != "VOLUME_REFERENCED" {
		t.Fatal("restored volume must protect its backup")
	}
	approval := requestJSON(t, server, "POST", clone+"/deletion-grant", token, "approval", version(clone), map[string]any{}, 200)
	deleted := callMCP(t, ctx, client, "volume_delete", map[string]any{"volume_id": restored["resource_id"], "expected_version": approval["version"], "idempotency_key": "delete-volume"}, "accepted", "")
	requireRuntimeOperation(t, server, token, deleted)
	replayed := requestJSON(t, server, "DELETE", clone, token, "delete-volume", int(approval["version"].(float64)), map[string]any{}, 202)
	if replayed["operation_id"] != deleted["operation_id"] {
		t.Fatal("deletion replay issued another operation")
	}
	requestJSON(t, server, "GET", clone, token, "", 0, nil, 404)
	requestJSON(t, server, "PATCH", disk+"/retention", token, "retain", version(disk), map[string]any{"retain_until": time.Now().Add(time.Hour)}, 200)
	requestJSON(t, server, "POST", disk+"/deletion-grant", token, "retained", version(disk), map[string]any{}, 409)
}
