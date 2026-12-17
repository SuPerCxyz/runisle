package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"net/http"
	"os"
	"path/filepath"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Only the factory is a double. State, auth, staging, HTTP, MCP and workers run
// against the same migrated PostgreSQL database as other control-plane tests.
type vmFactoryFixture struct {
	*observedCatalogGuest
	lock        sync.Mutex
	receipts    map[string]runtime.ImageReceipt
	reject      map[string]string
	failRelease string
}

func (f *vmFactoryFixture) Build(_ context.Context, in runtime.ImageRequest) (runtime.ImageReceipt, error) {
	f.lock.Lock()
	defer f.lock.Unlock()
	if reason := f.reject[in.JobID]; reason != "" {
		return runtime.ImageReceipt{}, &runtime.Error{Code: reason, Message: "private-helper-output", Status: 422}
	}
	if in.Script == "fixture-failure" {
		return runtime.ImageReceipt{}, &runtime.Error{Code: "IMAGE_SCRIPT_FAILED", Message: in.Script, Status: 422}
	}
	if in.TemplateRevisionID != in.JobID || in.RuntimeInstanceID != "vm-host" || in.SourceSHA256 == "" && (in.BaseBuildRef == "" || in.Script != "true") {
		return runtime.ImageReceipt{}, fmt.Errorf("unexpected request")
	}
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(in.JobID)))
	r := runtime.ImageReceipt{VerifiedAt: time.Now().UTC(), BuildRef: "sha256:" + sum, MarkerSHA256: sum, RootFSSHA256: sum, GuestAgentSHA256: f.digest, KernelSHA256: f.digest, SizeBytes: 16 << 20, GuestKernel: "6.1", ProbeSHA256: sum, ColdBoots: 2}
	r.Distribution, r.DistributionVersion = "fixture", "1.0"
	r.Desktop = &runtime.ImageDesktop{Available: true, Environments: []string{"gnome"}, DisplayServers: []string{"wayland"}}
	r.Browsers = &runtime.ImageBrowsers{Supported: true, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "system", Version: "141.0.7390.122", Executable: "/usr/bin/chromium"}}}
	if in.KernelRevisionID != "" {
		src := f.receipts[in.KernelRevisionID]
		if src.BuildRef == "" || src.BuildRef != in.KernelBuildRef || src.KernelSHA256 != in.KernelSHA256 || src.KernelSizeBytes != in.KernelSize || in.BaseBuildRef != "" || in.SourceSize == 0 {
			return runtime.ImageReceipt{}, fmt.Errorf("invalid kernel reference")
		}
	}
	if in.KernelSize > 0 {
		r.KernelSHA256, r.KernelSizeBytes = in.KernelSHA256, in.KernelSize
	} else if in.BaseBuildRef != "" {
		for _, parent := range f.receipts {
			if parent.BuildRef == in.BaseBuildRef {
				r.KernelSHA256, r.KernelSizeBytes = parent.KernelSHA256, parent.KernelSizeBytes
			}
		}
	}
	f.receipts[in.JobID] = r
	return r, nil
}
func (f *vmFactoryFixture) LookupImage(_ context.Context, _, id string) (runtime.ImageReceipt, error) {
	f.lock.Lock()
	defer f.lock.Unlock()
	return f.receipts[id], nil
}
func (f *vmFactoryFixture) RevalidateImage(_ context.Context, _, id string) (runtime.ImageReceipt, error) {
	f.lock.Lock()
	defer f.lock.Unlock()
	r := f.receipts[id]
	r.VerifiedAt = time.Now().UTC()
	f.receipts[id] = r
	return r, nil
}
func (f *vmFactoryFixture) ReleaseImage(_ context.Context, _, id, expectedBuild string) error {
	f.lock.Lock()
	defer f.lock.Unlock()
	if old, ok := f.receipts[id]; ok && expectedBuild != "" && old.BuildRef != expectedBuild {
		return fmt.Errorf("wrong release identity")
	}
	if id == f.failRelease {
		f.failRelease = ""
		return &runtime.Error{Code: "IMAGE_BUSY", Status: 409}
	}
	delete(f.receipts, id)
	return nil
}
func (f *vmFactoryFixture) Create(ctx context.Context, in runtime.CreateRequest) (runtime.Instance, error) {
	f.lock.Lock()
	defer f.lock.Unlock()
	for _, r := range f.receipts {
		if r.BuildRef == in.BuildRef {
			f.build = in.BuildRef
			f.marker = r.MarkerSHA256
			return f.catalogGuest.Create(ctx, in)
		}
	}
	return runtime.Instance{}, fmt.Errorf("not a registered revision")
}

func (*vmFactoryFixture) AllowsGracefulStop() bool { return true }
func (f *vmFactoryFixture) GracefulStop(ctx context.Context, ref runtime.Ref) error {
	if err := f.Kill(ctx, ref); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	vm := f.instances[ref.ID]
	vm.GracefulShutdown = true
	f.instances[ref.ID] = vm
	return nil
}

func TestPostgresVMImageLifecycle(t *testing.T) { testVMImageLifecycle(t, false) }
func TestPostgresVMImageKernel(t *testing.T)    { testVMImageLifecycle(t, true) }

// Synthetic ELF envelope only; executable compatibility requires real KVM.
func vmKernelFixture() []byte {
	b := make([]byte, platform.VMKernelMin)
	copy(b, "\x7fELF\x02\x01\x01")
	le := binary.LittleEndian
	le.PutUint16(b[16:], 2)
	le.PutUint16(b[18:], 62)
	le.PutUint32(b[20:], 1)
	le.PutUint64(b[24:], 0x1000000)
	le.PutUint64(b[32:], 64)
	le.PutUint16(b[52:], 64)
	le.PutUint16(b[54:], 56)
	le.PutUint16(b[56:], 1)
	le.PutUint32(b[64:], 1)
	le.PutUint32(b[68:], 5)
	le.PutUint64(b[88:], 0x1000000)
	le.PutUint64(b[96:], uint64(len(b)))
	le.PutUint64(b[104:], uint64(len(b)))
	return b
}
func testVMImageLifecycle(t *testing.T, paired bool) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 110*time.Second)
	defer cancel()
	dir := t.TempDir()
	s, registry := startMCPTest(t, ctx, dsn)
	a, key, err := s.Bootstrap(ctx, platform.NewID("tenant"), "Factory", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := s.Bootstrap(ctx, platform.NewID("tenant"), "Outside", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	binding, guest := nativeHostIntegrationBinding("a", "vm-host", "vm-original", 2)
	guest.identity = platform.NewID("vm-test-host")
	factory := &vmFactoryFixture{observedCatalogGuest: guest, receipts: map[string]runtime.ImageReceipt{}}
	binding.Provider = factory
	binding.TenantID = a.TenantID
	if err = s.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dir, "images")
	if err = s.ConfigureVMStore(ctx, store); err != nil {
		t.Fatal(err)
	}
	// Run the worker against a separate Service. Deliberately never start
	// WatchVMImages on the API, so this test cannot pass by winning a race
	// with its two-second heartbeat. The worker alone sees its local receipt.
	worker, _ := startMCPTest(t, ctx, dsn)
	if err = worker.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	if err = worker.ConfigureVMStore(ctx, store); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runFixtureWorker(ctx, worker.Service))
	type row = map[string]any
	const api = "/api/v1/vm-images"
	project := requestJSON(t, s, "POST", "/api/v1/projects", key, "vm-project", 0, row{"name": "VM test", "project_kind": "empty"}, 201)["project_id"]
	viewer := requestJSON(t, s, "POST", "/api/v1/users", key, "vm-user", 0, row{"name": "Read", "role": "viewer"}, 201)
	readKey := requestJSON(t, s, "POST", "/api/v1/api-keys", key, "vm-key", 0, row{"name": "TTL", "user_id": viewer["user_id"], "expires_at": time.Now().Add(time.Hour).UTC()}, 201)["token"].(string)
	create := row{"name": "minimal", "source": row{"name": "root.ext4", "size_bytes": 16 << 20}}
	var kernel []byte
	if paired {
		kernel = vmKernelFixture()
		create["kernel"] = row{"name": "vmlinux", "size_bytes": len(kernel)}
	}
	member := requestJSON(t, s, "POST", "/api/v1/users", key, "newmember", 0, row{"name": "Developer", "role": "member"}, 201)
	memberKey := requestJSON(t, s, "POST", "/api/v1/api-keys", key, "memberkey", 0, row{"name": "TTL", "user_id": member["user_id"], "expires_at": time.Now().Add(time.Hour).UTC()}, 201)["token"].(string)
	for _, token := range []string{readKey, memberKey} {
		requestJSON(t, s, "GET", api+"/import-options", token, "", 0, nil, 403)
		requestJSON(t, s, "POST", api+"/imports", token, "denied", 0, create, 403)
	}
	requestJSON(t, s, "POST", api+"/imports", key, "oversized", 0, row{"name": "invalid", "source": create["source"], "min_rootfs_bytes": (16 << 20) + 1}, 400)
	if paired {
		create["declared_distribution"] = "different"
		create["declared_distribution_version"] = "9"
		create["declared_languages"] = []row{{"name": "go", "version": "1.20"}, {"name": "go", "version": "1.22"}}
		create["release_notes"] = "release"
		create["min_rootfs_bytes"] = 16 << 20
	}
	base := requestJSON(t, s, "POST", api+"/imports", key, "base", 0, create, 201)
	id := base["template_revision_id"].(string)
	unverified := requestJSON(t, s, "GET", api+"/"+id, key, "", 0, nil, 200)["vm_metadata"].(row)
	if unverified["candidate_eligible"] != false || unverified["verification_state"] != "unverified" || unverified["kernel_sha256"] != nil || unverified["platform"] != nil {
		t.Fatal("upload claimed proof")
	}
	if requestJSON(t, s, "POST", api+"/imports", key, "base", 0, create, 201)["template_revision_id"] != id {
		t.Fatal("create was not idempotent")
	}
	requestJSON(t, s, "GET", api+"/"+id, other, "", 0, nil, 404)
	requestJSON(t, s, "GET", api+"/"+id, readKey, "", 0, nil, 404)
	upload := func(target, part string, index, want int, corrupt bool, buf []byte) row {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "PUT", fmt.Sprintf("%s%s/%s/chunks/%d?part=%s", s.URL, api, target, index, part), bytes.NewReader(buf))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/octet-stream")
		hash := fmt.Sprintf("%x", sha256.Sum256(buf))
		if corrupt {
			hash = strings.Repeat("0", 64)
		}
		req.Header.Set("X-Chunk-SHA256", hash)
		res, err := s.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("chunk %d: %d", index, res.StatusCode)
		}
		var item row
		if err = json.NewDecoder(res.Body).Decode(&item); err != nil {
			t.Fatal(err)
		}
		return item
	}
	put := func(index, want int, corrupt bool) row {
		buf := make([]byte, platform.VMChunkSize)
		buf[0] = byte(index)
		return upload(id, "root", index, want, corrupt, buf)
	}
	put(0, 409, true)
	if put(1, 200, false)["version"] != put(1, 200, false)["version"] {
		t.Fatal("duplicate upload changed version")
	}
	for _, i := range []int{3, 0, 2} {
		base = put(i, 200, false)
	}
	action := func(v row, name string, code int) row {
		t.Helper()
		return requestJSON(t, s, "POST", api+"/"+v["template_revision_id"].(string)+"/"+name, key, platform.NewID("idem"), int(v["version"].(float64)), row{}, code)
	}
	publish := func(v row) row {
		t.Helper()
		action(v, "complete", 202)
		waitMatrixCondition(t, ctx, func() bool {
			v = requestJSON(t, s, "GET", api+"/"+v["template_revision_id"].(string), key, "", 0, nil, 200)
			if v["state"] == "failed" {
				t.Fatalf("factory failed %v", v["error_code"])
			}
			return slices.Contains(v["actions"].([]any), "publish")
		})
		return action(v, "publish", 200)
	}
	if paired {
		action(base, "complete", 409)
		upload(id, "kernel", 0, 409, true, kernel)
		base = upload(id, "kernel&progress=compact", 0, 200, false, kernel)
		if base["kernel"].(row)["chunk_sha256"] != nil || base["source"].(row)["chunk_sha256"] != nil {
			t.Fatal("compact response included digests")
		}
		resumed := requestJSON(t, s, "GET", api+"/"+id, key, "", 0, nil, 200)
		if len(resumed["source"].(row)["chunk_sha256"].(row)) != 4 || len(resumed["kernel"].(row)["chunk_sha256"].(row)) != 1 {
			t.Fatal("GET cannot resume both files")
		}
	}
	base = publish(base)
	if paired {
		sha := fmt.Sprintf("%x", sha256.Sum256(kernel))
		if base["kernel_source"] != "uploaded" || base["kernel_sha256"] != sha || base["kernel"].(row)["sha256"] != sha || base["guest_kernel"] != "6.1" || base["kernel_size_bytes"] != float64(len(kernel)) {
			t.Fatal("unverified kernel")
		}
	} else if base["kernel_source"] != "platform" {
		t.Fatal("platform changed")
	}
	if _, err := os.Stat(filepath.Join(store, a.TenantID, id)); !os.IsNotExist(err) {
		t.Fatal("staged content retained")
	}
	if requestJSON(t, s, "GET", api+"/"+id, readKey, "", 0, nil, 200)["source"] != nil {
		t.Fatal("private upload details exposed")
	}
	options := func() row { return requestJSON(t, s, "GET", api+"/import-options", key, "", 0, nil, 200) }
	opts := options()
	if opts["reservation_available_bytes"].(float64) > opts["tenant_remaining_bytes"].(float64) || len(opts["kernels"].([]any)) != map[bool]int{true: 1, false: 0}[paired] {
		t.Fatal("invalid admission options")
	}
	if base["min_rootfs_bytes"] != float64(16<<20) {
		t.Fatal("minimum mismatch")
	}
	if paired {
		base = requestJSON(t, s, "PATCH", api+"/"+id, key, "legacy-edit", int(base["version"].(float64)), row{"description": "edited", "purpose": "demo", "tags": []string{}, "preferences": []string{}}, 200)
		if base["declared_distribution"] != "different" || base["release_notes"] != "release" || len(base["declared_languages"].([]any)) != 2 || base["platform"].(row)["distribution"] != "fixture" {
			t.Fatal("legacy edit lost declarations or evidence")
		}
	}
	console := vmConsoleChecker(t, ctx, s, registry, a, key)
	console(base, "read")
	child := requestJSON(t, s, "POST", api+"/builds", key, "child", 0, row{"name": "custom", "parent_revision_id": id, "script": "true", "tags": []string{"offline"}, "packages": []row{{"name": "pkg", "size_bytes": 1}}}, 201)
	console(child, "read")
	console(child, "upload")
	child = upload(child["template_revision_id"].(string), "0", 0, 200, false, []byte("x"))
	console(child, "complete")
	child = publish(child)
	if child["kernel_source"] != base["kernel_source"] || child["kernel_sha256"] != base["kernel_sha256"] || child["kernel"] != nil {
		t.Fatal("child lost kernel identity")
	}
	cid := child["template_revision_id"].(string)
	immediate := requestJSON(t, s, "POST", api+"/recommend", key, "immediate-match", 0, row{"project_id": project, "task": "offline"}, 200)
	if immediate["template_revision_id"] != cid || len(immediate["candidates"].([]any)) != 2 {
		t.Fatalf("API missed a committed publication: status=%v", immediate["status"])
	}
	requestJSON(t, s, "POST", api+"/builds", key, "grandchild", 0, row{"name": "invalid", "parent_revision_id": cid, "script": "true"}, 409)
	requestJSON(t, s, "GET", api+"/"+cid, readKey, "", 0, nil, 404)
	requestJSON(t, s, "POST", api+"/recommend", readKey, "deny-plan", 0, row{"project_id": project, "task": "work"}, 403)
	client := connectMCP(t, ctx, mcpHTTP(s, key), mcpapi.ModernProtocol)
	checkVMCatalog(t, ctx, s, client, key, readKey, memberKey, other, id, cid, paired)
	if got := requestJSON(t, s, "POST", api+"/recommend", key, "tie", 0, row{"project_id": project, "task": "work"}, 200); got["status"] != "needs_selection" || len(got["candidates"].([]any)) != 2 {
		t.Fatalf("tie: %v", got)
	}
	if got := requestJSON(t, s, "POST", api+"/recommend", key, "deny-capacity", 0, row{"project_id": project, "task": "work", "vcpu": 8}, 200); got["status"] != "blocked" {
		t.Fatalf("capacity: %v", got)
	}
	if got := requestJSON(t, s, "POST", api+"/recommend", key, "missing-tool", 0, row{"project_id": project, "task": "offline", "tool_requirements": []row{{"name": "go", "version_constraint": ">=1.20.0", "purpose": "compiler", "required": true}}}, 200); got["plan_id"] != nil {
		t.Fatal("labels bypassed tool checks")
	}
	for _, constraint := range []row{{"distribution": "different"}, {"distribution": "fixture", "distribution_version": "9"}, {"min_rootfs_bytes": (16 << 20) + 1}} {
		constraint["project_id"] = project
		constraint["task"] = "offline"
		constraint["template_revision_id"] = id
		got := requestJSON(t, s, "POST", api+"/recommend", key, platform.NewID("reject"), 0, constraint, 200)
		if got["status"] != "incompatible" || got["plan_id"] != nil {
			t.Fatal("unverified requirements accepted")
		}
	}
	choice := callMCP(t, ctx, client, "vm_image_recommend", row{"project_id": project, "task": "offline", "idempotency_key": "choose", "distribution": "fixture", "distribution_version": "1.0", "min_rootfs_bytes": 16 << 20}, "ok", "")
	if choice["template_revision_id"] != cid || choice["plan_id"] == nil {
		t.Fatal("selected wrong image")
	}
	launch := callMCP(t, ctx, client, "sandbox_create", row{"project_id": project, "plan_id": choice["plan_id"], "idempotency_key": "launch"}, "accepted", "")
	waitMatrixOperation(t, ctx, s, key, launch)
	box := "/api/v1/sandboxes/" + launch["resource_id"].(string)
	if requestJSON(t, s, "GET", box, key, "", 0, nil, 200)["template_revision_id"] != cid {
		t.Fatal("wrong dispatched image")
	}
	power := func(path, name string, status int) {
		t.Helper()
		latest := requestJSON(t, s, "GET", path, key, "", 0, nil, 200)
		op := requestJSON(t, s, "POST", path+"/"+name, key, platform.NewID("power"), int(latest["version"].(float64)), row{}, status)
		if status == 202 {
			waitMatrixOperation(t, ctx, s, key, op)
		}
	}
	power(box, "stop", 202)
	direct := requestJSON(t, s, "POST", "/api/v1/sandboxes", key, "direct", 0, row{"project_id": project, "template_id": cid}, 202)
	waitMatrixOperation(t, ctx, s, key, direct)
	directPath := "/api/v1/sandboxes/" + direct["resource_id"].(string)
	power(directPath, "stop", 202)
	// Only age the probe created in this disposable test tenant. The old
	// plan and pinned guest must both reject a lapsed verification.
	pg, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close(ctx)
	changed, err := pg.Exec(ctx, `UPDATE environment_image_probes SET observed_at=now()-interval '2 hours', expires_at=now()-interval '1 hour'
     WHERE tenant_id=$1 AND factory_revision_id=$2`, a.TenantID, cid)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("age probe: %v", err)
	}
	expired := catalogVM(t, callMCP(t, ctx, client, "image_catalog_get", row{"template_revision_id": cid}, "ok", ""))
	if expired["candidate_eligible"] != false || expired["verification_state"] != "expired" {
		t.Fatal("lapsed probe represented as usable")
	}
	requestJSON(t, s, "POST", "/api/v1/sandboxes", key, "expired-proof", 0, row{"project_id": project, "plan_id": choice["plan_id"]}, 409)
	power(box, "start", 409)
	power(directPath, "start", 409)
	if got := requestJSON(t, s, "POST", api+"/recommend", key, "expired-choice", 0, row{"project_id": project, "template_revision_id": cid, "task": "offline"}, 200); got["plan_id"] != nil {
		t.Fatal("expired candidate accepted")
	}
	child = action(child, "disable", 200)
	preview := func(id string) row { return requestJSON(t, s, "GET", api+"/"+id+"/deletion", key, "", 0, nil, 200) }
	if d := preview(cid); d["allowed"] != false || !slices.Contains(d["blockers"].([]any), "sandbox") {
		t.Fatal("stopped sandbox not protected")
	}
	requestJSON(t, s, "DELETE", api+"/"+cid, key, "busy", int(child["version"].(float64)), nil, 409)
	if d := preview(id); d["allowed"] != false || !slices.Contains(d["blockers"].([]any), "dependent") || !slices.Contains(d["blockers"].([]any), "published") {
		t.Fatal("published parent not protected")
	}
	if replay := requestJSON(t, s, "POST", api+"/recommend", key, "immediate-match", 0, row{"project_id": project, "task": "offline"}, 200); replay["plan_id"] != immediate["plan_id"] {
		t.Fatal("replayed recommendation changed")
	}
	if now := requestJSON(t, s, "POST", api+"/recommend", key, "disabled-now", 0, row{"project_id": project, "task": "offline"}, 200); now["template_revision_id"] != id {
		t.Fatal("disabled revision remained eligible")
	}
	power(box, "start", 409)
	power(directPath, "start", 409)
	requestJSON(t, s, "POST", "/api/v1/sandboxes", key, "stale", 0, row{"project_id": project, "plan_id": choice["plan_id"]}, 409)
	action(child, "revalidate", 200)
	waitMatrixCondition(t, ctx, func() bool {
		child = requestJSON(t, s, "GET", api+"/"+cid, key, "", 0, nil, 200)
		return slices.Contains(child["actions"].([]any), "publish")
	})
	child = action(child, "publish", 200)
	requestJSON(t, s, "POST", "/api/v1/sandboxes", key, "old-proof", 0, row{"project_id": project, "plan_id": choice["plan_id"]}, 409)
	power(box, "start", 202)
	power(directPath, "start", 202)
	for _, path := range []string{box, directPath} {
		if observed := requestJSON(t, s, "GET", path, key, "", 0, nil, 200); observed["template_revision_id"] != cid || observed["state"] != "RUNNING" {
			t.Fatal("original image identity not recovered")
		}
		waitMatrixOperation(t, ctx, s, key, requestJSON(t, s, "DELETE", path, key, platform.NewID("kill"), 0, row{}, 202))
	}
	second := publish(requestJSON(t, s, "POST", api+"/builds", key, "second", 0, row{"name": "v2", "image_id": child["image_id"], "parent_revision_id": id, "script": "true"}, 201))
	if second["revision_number"] != float64(2) || second["is_current"] != true {
		t.Fatal("series did not advance")
	}
	matchVersion := func(task string) row {
		return callMCP(t, ctx, client, "vm_image_recommend", row{"project_id": project, "task": task, "idempotency_key": platform.NewID("choice")}, "ok", "")
	}
	v2 := matchVersion("v2")
	if v2["template_revision_id"] != second["template_revision_id"] || len(v2["candidates"].([]any)) != 2 {
		t.Fatal("MCP missed immediate version change")
	}
	old := requestJSON(t, s, "GET", api+"/"+cid, key, "", 0, nil, 200)
	if old["is_current"] != false || !slices.Contains(old["actions"].([]any), "rollback") {
		t.Fatal("retained revision unavailable")
	}
	historical := catalogVM(t, callMCP(t, ctx, client, "image_catalog_get", row{"template_revision_id": cid}, "ok", ""))
	if historical["candidate_eligible"] != false || historical["is_current"] != false || historical["series_id"] != old["image_id"] {
		t.Fatal("stale revision in candidate set")
	}
	for _, item := range callMCP(t, ctx, client, "image_catalog_list", row{}, "ok", "")["items"].([]any) {
		if item.(row)["current_template_revision_id"] == cid {
			t.Fatal("history leaked into current list")
		}
	}
	old = action(old, "rollback", 200)
	if matchVersion("offline")["template_revision_id"] != cid {
		t.Fatal("rollback did not restore first revision")
	}
	requestJSON(t, s, "POST", "/api/v1/sandboxes", key, "v2-old-plan", 0, row{"project_id": project, "plan_id": v2["plan_id"]}, 409)
	if requestJSON(t, s, "GET", api+"/"+cid, key, "", 0, nil, 200)["is_current"] != true {
		t.Fatal("failed to roll back")
	}
	action(old, "revoke", 200)
	if remaining := matchVersion("offline"); remaining["template_revision_id"] != id || len(remaining["candidates"].([]any)) != 1 {
		t.Fatal("revoked or superseded revision still visible to MCP")
	}
	failed := requestJSON(t, s, "POST", api+"/builds", key, "script-error", 0, row{"name": "offline", "parent_revision_id": id, "script": "fixture-failure"}, 201)
	action(failed, "complete", 202)
	fid := failed["template_revision_id"].(string)
	waitMatrixCondition(t, ctx, func() bool {
		failed = requestJSON(t, s, "GET", api+"/"+fid, key, "", 0, nil, 200)
		return failed["state"] == "failed" && slices.Contains(failed["actions"].([]any), "retry")
	})
	public, _ := json.Marshal(failed)
	if failed["error_code"] != "IMAGE_SCRIPT_FAILED" || bytes.Contains(public, []byte("fixture-failure")) {
		t.Fatal("sanitized script failure expected")
	}
	console(failed, "read")
	console(failed, "retry")
	action(failed, "cancel", 200)
	waitMatrixCondition(t, ctx, func() bool {
		var clean bool
		err := pg.QueryRow(ctx, `SELECT NOT cleanup_pending AND reservation=0 FROM vm_image_revisions WHERE tenant_id=$1 AND id=$2`, a.TenantID, fid).Scan(&clean)
		_, stat := os.Stat(filepath.Join(store, a.TenantID, fid))
		return err == nil && clean && os.IsNotExist(stat)
	})
	aborted := requestJSON(t, s, "POST", api+"/imports", key, "cancelled", 0, create, 201)
	if paired {
		aborted = upload(aborted["template_revision_id"].(string), "kernel", 0, 200, false, kernel)
	}
	aborted = action(aborted, "cancel", 200)
	waitMatrixCondition(t, ctx, func() bool {
		_, err := os.Stat(filepath.Join(store, a.TenantID, aborted["template_revision_id"].(string)))
		return os.IsNotExist(err)
	})
	if paired {
		badInput := requestJSON(t, s, "POST", api+"/imports", key, "unclean", 0, create, 201)
		dirtyID := badInput["template_revision_id"].(string)
		block := make([]byte, platform.VMChunkSize)
		h := sha256.New()
		for i := range 4 {
			h.Write(block)
			upload(dirtyID, "root", i, 200, false, block)
		}
		badInput = upload(dirtyID, "kernel", 0, 200, false, kernel)
		var reserved int64
		for i, reason := range []string{"IMAGE_RUNTIME_DIR_NOT_EMPTY", "IMAGE_IDENTITY_REJECTED", "IMAGE_SEAL_FAILED"} {
			factory.lock.Lock()
			factory.reject = map[string]string{dirtyID: reason}
			factory.lock.Unlock()
			if i == 0 {
				action(badInput, "complete", 202)
			} else {
				retryKey := platform.NewID("retry")
				version := int(badInput["version"].(float64))
				requestJSON(t, s, "POST", api+"/"+dirtyID+"/retry", readKey, platform.NewID("deny"), version, row{}, 404)
				first := requestJSON(t, s, "POST", api+"/"+dirtyID+"/retry", key, retryKey, version, row{}, 200)
				replay := requestJSON(t, s, "POST", api+"/"+dirtyID+"/retry", key, retryKey, version, row{}, 200)
				if replay["version"] != first["version"] || replay["state"] != "queued" {
					t.Fatal("retry was not idempotent")
				}
			}
			waitMatrixCondition(t, ctx, func() bool {
				badInput = requestJSON(t, s, "GET", api+"/"+dirtyID, key, "", 0, nil, 200)
				return badInput["state"] == "failed" && slices.Contains(badInput["actions"].([]any), "retry")
			})
			wire, _ := json.Marshal(badInput)
			if badInput["error_code"] != reason || badInput["source"].(row)["sha256"] != fmt.Sprintf("%x", h.Sum(nil)) ||
				badInput["kernel"].(row)["sha256"] != fmt.Sprintf("%x", sha256.Sum256(kernel)) ||
				badInput["kernel_sha256"] != nil || badInput["rootfs_sha256"] != nil || badInput["guest_kernel"] != nil ||
				bytes.Contains(wire, []byte("private-helper-output")) || bytes.Contains(wire, []byte("inputs_checked")) {
				t.Fatal("failure lost check evidence or exposed internal details")
			}
			if err := pg.QueryRow(ctx, "SELECT reservation FROM vm_image_revisions WHERE tenant_id=$1 AND id=$2 AND receipt IS NULL", a.TenantID, dirtyID).Scan(&reserved); err != nil || reserved != 3*(16<<20+int64(len(kernel))) {
				t.Fatal("incorrect failed job reservation")
			}
		}
		// Simulate a legacy failure with caller-supplied input hashes, in
		// this test's private database only. No read should confer proof.
		tag, e := pg.Exec(ctx, `UPDATE vm_image_revisions SET document=document-'inputs_checked'
             WHERE tenant_id=$1 AND id=$2 AND state='failed' AND receipt IS NULL AND NOT cleanup_pending`, a.TenantID, dirtyID)
		if e != nil || tag.RowsAffected() != 1 {
			t.Fatal("legacy fixture setup")
		}
		legacy := requestJSON(t, s, "GET", api+"/"+dirtyID, key, "", 0, nil, 200)
		if legacy["source"].(row)["sha256"] != nil || legacy["kernel"].(row)["sha256"] != nil || legacy["kernel_sha256"] != nil {
			t.Fatal("legacy failure promoted declared hashes")
		}
		action(badInput, "cancel", 200)
		waitMatrixCondition(t, ctx, func() bool { _, err := os.Stat(filepath.Join(store, a.TenantID, dirtyID)); return os.IsNotExist(err) })
		invalid := requestJSON(t, s, "POST", api+"/imports", key, "bad-elf", 0, create, 201)
		bad := invalid["template_revision_id"].(string)
		for i := range 4 {
			upload(bad, "root", i, 200, false, make([]byte, platform.VMChunkSize))
		}
		kernel[0] = 0
		invalid = upload(bad, "kernel", 0, 200, false, kernel)
		for _, step := range []string{"complete", "retry"} {
			code := 200
			if step == "complete" {
				code = 202
			}
			action(invalid, step, code)
			waitMatrixCondition(t, ctx, func() bool {
				invalid = requestJSON(t, s, "GET", api+"/"+bad, key, "", 0, nil, 200)
				return invalid["state"] == "failed" && slices.Contains(invalid["actions"].([]any), "retry")
			})
			if invalid["error_code"] != "IMAGE_KERNEL_INVALID" || invalid["rootfs_sha256"] != nil || invalid["kernel"].(row)["sha256"] != nil || invalid["source"].(row)["sha256"] != nil {
				t.Fatal("invalid kernel published")
			}
		}
		action(invalid, "cancel", 200)
		waitMatrixCondition(t, ctx, func() bool { _, err := os.Stat(filepath.Join(store, a.TenantID, bad)); return os.IsNotExist(err) })
	}
	reuse := row{"name": "kernel-copy", "source": create["source"], "kernel_revision_id": id}
	requestJSON(t, s, "POST", api+"/imports", other, "other-reuse", 0, reuse, 409)
	if !paired {
		requestJSON(t, s, "POST", api+"/imports", key, "platform-reuse", 0, reuse, 409)
	} else {
		reuse["runtime_instance_id"] = "wrong-host"
		requestJSON(t, s, "POST", api+"/imports", key, "wrong-host", 0, reuse, 409)
		delete(reuse, "runtime_instance_id")
		reuse["kernel"] = create["kernel"]
		requestJSON(t, s, "POST", api+"/imports", key, "mixed", 0, reuse, 400)
		delete(reuse, "kernel")
		stage := func() row {
			r := requestJSON(t, s, "POST", api+"/imports", key, platform.NewID("reuse"), 0, reuse, 201)
			if r["kernel_source"] != "reused" || r["kernel"] != nil || r["kernel_revision_id"] != id || r["kernel_sha256"] != base["kernel_sha256"] {
				t.Fatal("reuse not pinned")
			}
			rid := r["template_revision_id"].(string)
			var reservation int64
			if e := pg.QueryRow(ctx, "SELECT reservation FROM vm_image_revisions WHERE tenant_id=$1 AND id=$2", a.TenantID, rid).Scan(&reservation); e != nil || reservation != 3*(16<<20+int64(len(kernel))) {
				t.Fatal("reuse not charged")
			}
			for i := range 4 {
				r = upload(rid, "root", i, 200, false, make([]byte, platform.VMChunkSize))
			}
			return r
		}
		copy := publish(stage())
		pending := stage()
		if copy["kernel_sha256"] != base["kernel_sha256"] || copy["rootfs_sha256"] == base["rootfs_sha256"] || copy["cold_boots"] != float64(2) {
			t.Fatal("independent kernel copy not verified")
		}
		action(base, "disable", 200)
		action(pending, "complete", 409)
		action(pending, "cancel", 200)
		requestJSON(t, s, "POST", api+"/imports", key, "disabled-source", 0, reuse, 409)
		if m := matchVersion("kernel-copy"); m["template_revision_id"] != copy["template_revision_id"] {
			t.Fatal("sealed copy affected by source")
		}
		if _, err = pg.Exec(ctx, "UPDATE environment_image_probes SET observed_at=now()-interval '2 hours',expires_at=now()-interval '1 hour' WHERE tenant_id=$1 AND factory_revision_id=$2", a.TenantID, copy["template_revision_id"]); err != nil {
			t.Fatal(err)
		}
		if len(options()["kernels"].([]any)) != 0 {
			t.Fatal("expired proof offered for reuse")
		}
		reuse["kernel_revision_id"] = copy["template_revision_id"]
		requestJSON(t, s, "POST", api+"/imports", key, "expired-source", 0, reuse, 409)
	}
	// Only a disabled, unused revision can be reclaimed. Keep the frozen
	// plan for audit and prove it cannot start another sandbox.
	sid := second["template_revision_id"].(string)
	path := api + "/" + sid
	for _, token := range []string{memberKey, readKey} {
		requestJSON(t, s, "GET", path+"/deletion", token, "", 0, nil, 403)
		requestJSON(t, s, "DELETE", path, token, "not-admin", 1, nil, 403)
	}
	requestJSON(t, s, "GET", path+"/deletion", other, "", 0, nil, 404)
	requestJSON(t, s, "DELETE", path, other, "other-tenant", 1, nil, 404)
	v := requestJSON(t, s, "GET", path, key, "", 0, nil, 200)
	requestJSON(t, s, "DELETE", path, key, "published", int(v["version"].(float64)), nil, 409)
	disabled := action(v, "disable", 200)
	version := int(disabled["version"].(float64))
	d := preview(sid)
	if d["allowed"] != true || d["has_artifact"] != true || d["reserved_bytes"].(float64) <= 0 || !slices.Contains(disabled["actions"].([]any), "delete") {
		t.Fatalf("delete unavailable %v", d["blockers"])
	}
	requestJSON(t, s, "DELETE", path, key, "old", version-1, nil, 409)
	factory.lock.Lock()
	factory.failRelease = sid
	factory.lock.Unlock()
	for range 2 {
		got := requestJSON(t, s, "DELETE", path, key, "del-1", version, nil, 202)
		if got["state"] != "deleting" || len(got["actions"].([]any)) != 0 {
			t.Fatal("accepted delete allowed more actions")
		}
	}
	var retry row
	waitMatrixCondition(t, ctx, func() bool {
		retry = requestJSON(t, s, "GET", path, key, "", 0, nil, 200)
		return retry["state"] == "delete_failed"
	})
	if retry["error_code"] != "IMAGE_IN_USE" || preview(sid)["reserved_bytes"] != d["reserved_bytes"] {
		t.Fatal("lost charge on failure")
	}
	action(retry, "publish", 409)
	dv := int(retry["version"].(float64))
	requestJSON(t, s, "DELETE", path, key, "del-2", dv, nil, 202)
	waitRemoved := func(id string) {
		t.Helper()
		waitMatrixCondition(t, ctx, func() bool {
			var removed bool
			if err := pg.QueryRow(ctx, "SELECT state='deleted' AND reservation=0 FROM vm_image_revisions WHERE tenant_id=$1 AND id=$2", a.TenantID, id).Scan(&removed); err != nil {
				t.Fatal(err)
			}
			return removed
		})
		requestJSON(t, s, "GET", api+"/"+id, key, "", 0, nil, 404)
		requestJSON(t, s, "GET", api+"/"+id+"/deletion", key, "", 0, nil, 404)
		for _, r := range requestJSON(t, s, "GET", api, key, "", 0, nil, 200)["items"].([]any) {
			if r.(row)["template_revision_id"] == id {
				t.Fatal("deleted revision still visible")
			}
		}
	}
	waitRemoved(sid)
	requestJSON(t, s, "DELETE", path, key, "del-2", dv, nil, 202)
	requestJSON(t, s, "DELETE", path, key, "gone", dv, nil, 404)
	requestJSON(t, s, "POST", "/api/v1/sandboxes", key, "deleted-plan", 0, row{"project_id": project, "plan_id": v2["plan_id"]}, 409)
	var events int
	if err = pg.QueryRow(ctx, "SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND resource_id=$2 AND action IN ('vm.image.delete','vm.image.delete.finish')", a.TenantID, sid).Scan(&events); err != nil || events != 4 {
		t.Fatal("unexpected delete audit", events, err)
	}
	factory.lock.Lock()
	_, exists := factory.receipts[sid]
	_, parentExists := factory.receipts[id]
	factory.lock.Unlock()
	if exists || !parentExists {
		t.Fatal("incorrect physical deletion scope")
	}
	aid := aborted["template_revision_id"].(string)
	ac := preview(aid)
	if ac["has_artifact"] != false || ac["allowed"] != true || ac["reserved_bytes"] != float64(0) {
		t.Fatal("cancelled history not removable")
	}
	requestJSON(t, s, "DELETE", api+"/"+aid, key, "del-cancelled", int(ac["version"].(float64)), nil, 202)
	waitRemoved(aid)
	if aborted["state"] != "cancelled" {
		t.Fatal("upload not cancelled")
	}
}
