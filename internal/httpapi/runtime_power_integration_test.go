package httpapi

import (
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type powerFixture struct {
	*sessionRuntimeFixture
	stops          atomic.Int32
	holdReceipt    atomic.Bool
	missingReceipt atomic.Bool
}

func (f *powerFixture) Get(ctx context.Context, ref runtime.Ref) (runtime.Instance, error) {
	b, err := f.taskGuestFixture.Get(ctx, ref)
	if err == nil && b.State == "stopped" && f.holdReceipt.Load() {
		// An uncertain host read may recover later. A definite stopped claim
		// without proof, exercised separately below, cannot be retried.
		return runtime.Instance{}, &runtime.Error{Code: "PROVIDER_OUTCOME_UNKNOWN", Status: 503, Uncertain: true}
	}
	return b, err
}

func (*powerFixture) AllowsGracefulStop() bool { return true }

func (f *powerFixture) GracefulStop(ctx context.Context, ref runtime.Ref) error {
	f.stops.Add(1)
	if err := f.Kill(ctx, ref); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b := f.instances[ref.ID]
	b.GracefulShutdown = !f.missingReceipt.Load()
	f.instances[ref.ID] = b
	return nil
}

func TestPostgresSandboxPower(t *testing.T) {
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
	guest := &powerFixture{sessionRuntimeFixture: &sessionRuntimeFixture{&taskGuestFixture{instances: map[string]runtime.Instance{}, roots: map[string]*os.Root{}, staging: t.TempDir()}}}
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
	stop := runFixtureWorker(ctx, server.Service)
	defer func() { stop() }()
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]string{"name": "Power project"}, 201)
	ws := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "workspace", 0, map[string]any{
		"project_id": project["project_id"], "name": "Draft", "base_revision": project["project_revision_manifest_id"],
	}, 201)
	created := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "sandbox", 0, map[string]any{
		"project_id": project["project_id"], "workspace_ids": []any{ws["workspace_id"]}, "template_id": "power-template",
		"lifecycle_policy": map[string]any{"max_runtime_seconds": 90, "hard_expires_at": time.Now().Add(time.Hour)},
	}, 202)
	requireRuntimeOperation(t, server, token, created)
	id := created["resource_id"].(string)
	path := "/api/v1/sandboxes/" + id
	get := func(at string) map[string]any { return requestJSON(t, server, "GET", at, token, "", 0, nil, 200) }
	view := func() map[string]any { return get(path) }
	ready := func() map[string]any { return get(path + "/readiness") }
	elapsed := func() float64 { return ready()["runtime_budget"].(map[string]any)["running_elapsed_seconds"].(float64) }
	version := func() int { return int(view()["version"].(float64)) }
	root := func() *os.Root {
		current := view()["provider_sandbox_id"].(string)
		guest.mu.Lock()
		defer guest.mu.Unlock()
		return guest.roots[current]
	}
	write := func(value string) {
		t.Helper()
		if err := root().WriteFile("marker", []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	first, initial := view(), ready()
	t0 := elapsed()
	if bad := requestJSON(t, server, "POST", path+"/start", token, "already-started", version(), map[string]any{}, 409); bad["code"] != "INVALID_STATE" {
		t.Fatal(bad["code"])
	}
	requestJSON(t, server, "POST", path+"/stop", other, "foreign", 0, map[string]any{}, 404)
	requestJSON(t, server, "POST", path+"/stop", token, "stale", 9999, map[string]any{}, 409)
	write("from-stop")
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	checkAttachment := func(state string, attached any) {
		t.Helper()
		storage := get("/api/v1/workspaces/" + ws["workspace_id"].(string) + "/storage")
		output := callMCP(t, ctx, client, "workspace_status", map[string]any{"workspace_id": ws["workspace_id"]}, "ok", "")
		if storage["attachment_state"] != state || storage["attached_sandbox_id"] != attached ||
			output["attached_sandbox_id"] != attached || output["runtime_instance_id"] != storage["runtime_instance_id"] {
			t.Fatal("workspace materialization and writer lease do not match the sandbox lifecycle")
		}
	}
	checkAttachment("materialized", id)
	power := func(action, key string) map[string]any {
		t.Helper()
		v := version()
		op := callMCP(t, ctx, client, "sandbox_"+action, map[string]any{"sandbox_id": id, "idempotency_key": key, "expected_version": v, "save_workspace": action != "start"}, "accepted", "")
		requireRuntimeOperation(t, server, token, op)
		replay := requestJSON(t, server, "POST", path+"/"+action, token, key, v, map[string]any{"save_workspace": action != "start"}, 202)
		if replay["operation_id"] != op["operation_id"] {
			t.Fatal("power replay created a second job")
		}
		return get("/api/v1/operations/" + op["operation_id"].(string))
	}
	stopped := power("stop", "stop")
	checkAttachment("detached", nil)
	if view()["state"] != "STOPPED" || ready()["workspace_ready"] != false || stopped["result_checkpoint"] == nil ||
		get("/api/v1/workspaces/" + ws["workspace_id"].(string))["writer_lease_owner"] != nil || guest.stops.Load() != 1 || elapsed() < t0 {
		t.Fatal("stop omitted a checkpoint, left a lease or reset the running clock")
	}
	requestJSON(t, server, "POST", path+"/stop", token, "wrong-state", version(), map[string]any{}, 409)
	stopElapsed := elapsed()
	power("start", "start")
	assertLive := func(previous map[string]any, content string) {
		t.Helper()
		record, current := view(), ready()
		if record["state"] != "RUNNING" || record["hard_expires_at"] != first["hard_expires_at"] || current["workspace_ready"] != true ||
			current["incarnation_id"] == previous["incarnation_id"] || elapsed() < stopElapsed {
			t.Fatal("start did not publish a fresh, bounded and verified Guest")
		}
		data, err := root().ReadFile("marker")
		if err != nil || string(data) != content {
			t.Fatal("restored Guest bytes differ from checkpoint", err)
		}
	}
	assertLive(initial, "from-stop")
	checkAttachment("materialized", id)
	before := ready()
	write("from-reboot")
	op := power("reboot", "reboot")
	assertLive(before, "from-reboot")
	if guest.stops.Load() != 2 || op["result_checkpoint"] == nil {
		t.Fatal("reboot repeated shutdown or omitted proof")
	}
	original := "/api/v1/workspaces/" + ws["workspace_id"].(string)
	otherWS := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "workspace-second", 0, map[string]any{
		"project_id": project["project_id"], "name": "Replacement", "base_revision": project["project_revision_manifest_id"],
	}, 201)
	next := "/api/v1/workspaces/" + otherWS["workspace_id"].(string)
	move := func(method, at, key string, status int) map[string]any {
		t.Helper()
		var body any = map[string]any{"sandbox_id": id}
		url := at + "/attachments"
		if method == "DELETE" {
			url += "/" + id
			body = map[string]any{}
		}
		return requestJSON(t, server, method, url, token, key, version(), body, status)
	}
	if problem := move("POST", next, "attach-live", 409); problem["code"] != "REQUIRES_STOP_RECONFIGURE" {
		t.Fatal(problem["code"])
	}
	move("DELETE", original, "detach-live", 409)
	power("stop", "switch-stop")
	move("POST", next, "replace-without-detach", 409)
	move("DELETE", next, "detach-foreign-workspace", 404)
	requestJSON(t, server, "DELETE", original+"/attachments/"+id, other, "foreign-detach", 0, map[string]any{}, 404)
	requestJSON(t, server, "DELETE", original+"/attachments/"+id, token, "stale-detach", 9999, map[string]any{}, 409)
	pinned := get(original)["last_checkpoint_id"]
	v := version()
	detach := move("DELETE", original, "detach", 200)
	replayed := callMCP(t, ctx, client, "workspace_detach", map[string]any{"workspace_id": ws["workspace_id"], "sandbox_id": id, "idempotency_key": "detach", "expected_version": v}, "ok", "")
	if detach["observed_mount_state"] != "detached" || detach["operation_id"] != replayed["operation_id"] || len(view()["workspace_ids"].([]any)) != 0 || get(original)["last_checkpoint_id"] != pinned {
		t.Fatal("detaching the original did not preserve the original checkpoint and receipt")
	}
	if problem := move("POST", next, "unsaved", 409); problem["code"] != "NEEDS_SYNC" {
		t.Fatal(problem["code"])
	}
	requestJSON(t, server, "POST", next+"/checkpoints", token, "checkpoint-next", 1, map[string]string{"target_durability": "host_local"}, 201)
	stop()
	racing := move("POST", next, "racing", 202)
	lease := requestJSON(t, server, "POST", next+"/lease", token, "lease-next", 0, map[string]any{"ttl_seconds": 60}, 200)
	move("POST", original, "second-request", 409)
	requestJSON(t, server, "DELETE", next+"/lease", token, "drop-lease", 0, map[string]any{"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"]}, 200)
	stop = runFixtureWorker(ctx, server.Service)
	waitRuntimeOperation(t, server, token, racing, "failed")
	if failed := get("/api/v1/operations/" + racing["operation_id"].(string)); failed["error_code"] != "PLAN_STALE" || failed["observed_mount_state"] != nil || view()["state"] != "STOPPED" {
		t.Fatal("a different writer acquired the workspace before dispatch")
	}
	lease = requestJSON(t, server, "POST", next+"/lease", token, "lease-again", 0, map[string]any{"ttl_seconds": 60}, 200)
	move("POST", next, "already-writing", 409)
	requestJSON(t, server, "DELETE", next+"/lease", token, "drop-again", 0, map[string]any{"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"]}, 200)
	v = version()
	attached := callMCP(t, ctx, client, "workspace_attach", map[string]any{"workspace_id": otherWS["workspace_id"], "sandbox_id": id, "idempotency_key": "attach", "expected_version": v}, "accepted", "")
	requireRuntimeOperation(t, server, token, attached)
	replay := requestJSON(t, server, "POST", next+"/attachments", token, "attach", v, map[string]any{"sandbox_id": id}, 202)
	if attached["operation_id"] != replay["operation_id"] || get("/api/v1/operations/" + attached["operation_id"].(string))["observed_mount_state"] != "materialized" ||
		get(next + "/storage")["attached_sandbox_id"] != id || ready()["workspace_ready"] != true {
		t.Fatal("no verified Guest materialization after attaching a different checkpoint")
	}
	if _, err := root().ReadFile("marker"); !os.IsNotExist(err) {
		t.Fatal("the new Guest reused the original working disk")
	}
	checkAttachment("detached", nil)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	alterLease := func(expired bool) {
		t.Helper()
		tag, err := pool.Exec(ctx, `UPDATE workspaces SET writer_expires_at=CASE WHEN $3 THEN clock_timestamp()-interval '1 second' ELSE clock_timestamp()+interval '90 seconds' END
			WHERE tenant_id=$1 AND id=$2 AND writer_id IS NOT NULL`, owner.TenantID, otherWS["workspace_id"], expired)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatal("failed to simulate a lost lease", err)
		}
	}
	alterLease(true)
	if get(next + "/storage")["attachment_state"] != "unverified" || ready()["workspace_ready"] != false {
		t.Fatal("expired lease was treated as a clean detach")
	}
	requestJSON(t, server, "POST", next+"/lease", token, "while-expired", 0, map[string]any{"ttl_seconds": 60}, 409)
	requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "second-vm", 0, map[string]any{
		"project_id": project["project_id"], "template_id": "power-template", "workspace_ids": []any{otherWS["workspace_id"]},
	}, 409)
	alterLease(false)
	before = ready()
	write("from-next")
	power("reboot", "save-next")
	assertLive(before, "from-next")
	if get(original)["last_checkpoint_id"] != pinned {
		t.Fatal("saving the new workspace changed the original")
	}
	power("stop", "return-stop")
	move("DELETE", next, "return-detach", 200)
	before = ready()
	requireRuntimeOperation(t, server, token, move("POST", original, "return-attach", 202))
	assertLive(before, "from-reboot")
	checkAttachment("materialized", id)
	old := view()["provider_sandbox_id"]
	guest.holdReceipt.Store(true)
	blocked := requestJSON(t, server, "POST", path+"/reboot", token, "missing-proof", version(), map[string]any{}, 202)
	waitMatrixCondition(t, ctx, func() bool { return view()["state"] == "UNKNOWN" })
	if view()["provider_sandbox_id"] != old || ready()["guest_agent_ready"] != false {
		t.Fatal("a replacement appeared before shutdown proof")
	}
	requestJSON(t, server, "POST", path+"/start", token, "while-unknown", 0, map[string]any{}, 409)
	move("DELETE", original, "detach-while-unknown", 409)
	guest.holdReceipt.Store(false)
	requireRuntimeOperation(t, server, token, blocked)
	assertLive(before, "from-reboot")
	power("stop", "last-stop")
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", path, token, "destroy-stopped", version(), map[string]any{}, 202))
	if view()["state"] != "DELETED" {
		t.Fatal("explicit destroy left a stopped sandbox")
	}

	// Recreate the case where the original Host has definitively reclaimed the
	// process but has no verified sync receipt. The standalone checkpoint is
	// usable independently, while the source workspace remains fenced.
	created = requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "dedicated", 0, map[string]any{
		"project_id": project["project_id"], "workspace_ids": []any{ws["workspace_id"]}, "template_id": "power-template",
	}, 202)
	requireRuntimeOperation(t, server, token, created)
	id = created["resource_id"].(string)
	path = "/api/v1/sandboxes/" + id
	write("saved-but-not-graceful")
	beforeStop := get(original)
	providerID := view()["provider_sandbox_id"]
	guest.missingReceipt.Store(true)
	stopCount := guest.stops.Load()
	v = version()
	input := map[string]any{"save_workspace": true}
	unknown := requestJSON(t, server, "POST", path+"/stop", token, "missing-permanent", v, input, 202)
	waitRuntimeOperation(t, server, token, unknown, "failed")
	opPath := "/api/v1/operations/" + unknown["operation_id"].(string)
	failed := get(opPath)
	source := get(original)
	cp := source["last_checkpoint_id"]
	if failed["error_code"] != "PROVIDER_TERMINATION_UNVERIFIED" || failed["result_checkpoint"] == nil || cp == nil || cp == beforeStop["last_checkpoint_id"] || source["writer_lease_owner"] != owner.UserID || source["fencing_epoch"] != beforeStop["fencing_epoch"] {
		t.Fatal("missing shutdown proof lost the saved checkpoint or released the writer")
	}
	blockedView := func() {
		t.Helper()
		b, r, current := view(), ready(), get(original)
		if b["state"] != "UNKNOWN" || b["provider_state"] != "stopped" || b["provider_sandbox_id"] != providerID ||
			r["desired_state"] != "STOPPED" || r["guest_agent_ready"] != false || r["workspace_ready"] != false ||
			current["writer_lease_owner"] != owner.UserID || current["fencing_epoch"] != source["fencing_epoch"] ||
			current["last_checkpoint_id"] != cp || guest.stops.Load() != stopCount+1 {
			t.Fatal("unverified stop was promoted, redispatched or lost its physical observation")
		}
	}
	blockedView()
	repeated := requestJSON(t, server, "POST", path+"/stop", token, "missing-permanent", v, input, 202)
	if repeated["operation_id"] != unknown["operation_id"] {
		t.Fatal("stop receipt replay changed the operation")
	}
	requestJSON(t, server, "POST", opPath+"/retry", token, "invalid-retry", int(failed["version"].(float64)), nil, 409)
	requestJSON(t, server, "POST", path+"/start", token, "unverified-start", version(), map[string]any{}, 409)
	move("DELETE", original, "unverified-detach", 409)
	requestJSON(t, server, "POST", path+"/reconcile", other, "unknown-foreign", 0, map[string]any{}, 404)
	recheck := requestJSON(t, server, "POST", path+"/reconcile", token, "unverified-reconcile", version(), map[string]any{}, 202)
	waitRuntimeOperation(t, server, token, recheck, "failed")
	requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "unverified-remount", 0, map[string]any{
		"project_id": project["project_id"], "workspace_ids": []any{ws["workspace_id"]}, "template_id": "power-template",
	}, 409)
	blockedView()
	copyInput := map[string]any{"checkpoint_id": cp, "name": "Recovered copy"}
	requestJSON(t, server, "POST", original+"/restore", other, "foreign-copy", int(source["version"].(float64)), copyInput, 404)
	restored := requestJSON(t, server, "POST", original+"/restore", token, "independent-copy", int(source["version"].(float64)), copyInput, 201)
	if restored["workspace_id"] == ws["workspace_id"] || restored["writer_lease_owner"] != nil {
		t.Fatal("restore reused the uncertain attachment")
	}
	newBox := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "start-copy", 0, map[string]any{
		"project_id": project["project_id"], "workspace_ids": []any{restored["workspace_id"]}, "template_id": "power-template",
	}, 202)
	requireRuntimeOperation(t, server, token, newBox)
	fresh := "/api/v1/sandboxes/" + newBox["resource_id"].(string)
	freshProvider := get(fresh)["provider_sandbox_id"].(string)
	guest.mu.Lock()
	content, loadErr := guest.roots[freshProvider].ReadFile("marker")
	guest.mu.Unlock()
	if freshProvider == providerID || loadErr != nil || string(content) != "saved-but-not-graceful" {
		t.Fatal("confirmed checkpoint did not survive independent restore")
	}
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", fresh, token, "release-copy", int(get(fresh)["version"].(float64)), map[string]any{}, 202))
	blockedView()
}

type heldPowerFixture struct {
	*taskGuestFixture
	holdCreate atomic.Bool
	holdKill   atomic.Bool
	dispatched chan string
	release    chan struct{}
}

func (*heldPowerFixture) Kind() string { return runtime.E2BKind }
func (f *heldPowerFixture) block(ctx context.Context, action string) error {
	select {
	case f.dispatched <- action:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-f.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (f *heldPowerFixture) Create(ctx context.Context, req runtime.CreateRequest) (runtime.Instance, error) {
	b, err := f.taskGuestFixture.Create(ctx, req)
	if err == nil && f.holdCreate.Load() {
		err = f.block(ctx, "create")
	}
	return b, err
}
func (f *heldPowerFixture) Kill(ctx context.Context, ref runtime.Ref) error {
	f.mu.Lock()
	delete(f.instances, ref.ID)
	f.mu.Unlock()
	if f.holdKill.Load() {
		return f.block(ctx, "kill")
	}
	return nil
}
func (f *heldPowerFixture) Get(ctx context.Context, ref runtime.Ref) (runtime.Instance, error) {
	b, err := f.taskGuestFixture.Get(ctx, ref)
	if err != nil {
		return runtime.Instance{}, &runtime.Error{Code: "PROVIDER_NOT_FOUND", Status: 404}
	}
	return b, nil
}

func TestPostgresSandboxPowerRevocation(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	actor, admin, err := server.Bootstrap(ctx, platform.NewID("power"), "Power revocations", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	provider := &heldPowerFixture{taskGuestFixture: &taskGuestFixture{instances: map[string]runtime.Instance{}, roots: map[string]*os.Root{}, staging: t.TempDir()}, dispatched: make(chan string), release: make(chan struct{})}
	defer func() {
		provider.mu.Lock()
		defer provider.mu.Unlock()
		for _, r := range provider.roots {
			if err := r.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: actor.TenantID, InstanceID: "power-e2b", TemplateRevisionID: "power-template",
		BuildRef: testBuildRef, BuildMarkerSHA256: strings.Repeat("a", 64), Provider: provider}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	project := requestJSON(t, server, "POST", "/api/v1/projects", admin, "project", 0, map[string]string{"name": "Power project"}, 201)
	ws := requestJSON(t, server, "POST", "/api/v1/workspaces", admin, "workspace", 0, map[string]any{
		"project_id": project["project_id"], "name": "Draft", "base_revision": project["project_revision_manifest_id"],
	}, 201)
	created := requestJSON(t, server, "POST", "/api/v1/sandboxes", admin, "sandbox", 0, map[string]any{
		"project_id": project["project_id"], "workspace_ids": []any{ws["workspace_id"]}, "template_id": "power-template",
	}, 202)
	requireRuntimeOperation(t, server, admin, created)
	path := "/api/v1/sandboxes/" + created["resource_id"].(string)
	held := func(power, action string) map[string]any {
		t.Helper()
		issue := requestJSON(t, server, "POST", "/api/v1/api-keys", admin, "issue-"+action, 0, map[string]any{
			"name": "power-" + action, "user_id": actor.UserID, "expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		}, 201)
		op := requestJSON(t, server, "POST", path+"/"+power, issue["token"].(string), power, 0, map[string]any{}, 202)
		select {
		case got := <-provider.dispatched:
			if got != action {
				t.Fatal("unexpected provider request", got)
			}
		case <-time.After(7 * time.Second):
			state := requestJSON(t, server, "GET", "/api/v1/operations/"+op["operation_id"].(string), admin, "", 0, nil, 200)
			t.Fatal("provider request was not observed", state["state"], state["error_code"])
		}
		requestJSON(t, server, "DELETE", "/api/v1/api-keys/"+issue["api_key_id"].(string), admin, "revoke-"+action, 0, nil, 200)
		select {
		case provider.release <- struct{}{}:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return op
	}
	provider.holdKill.Store(true)
	op := held("stop", "kill")
	requireRuntimeOperation(t, server, admin, op)
	provider.holdKill.Store(false)
	r := requestJSON(t, server, "GET", path+"/readiness", admin, "", 0, nil, 200)
	if r["provider_termination_accepted_at"] == nil || r["desired_state"] != "STOPPED" {
		t.Fatal("revocation erased an irreversible termination receipt")
	}
	provider.holdCreate.Store(true)
	next := held("start", "create")
	waitRuntimeOperation(t, server, admin, next, "failed")
	box := requestJSON(t, server, "GET", path, admin, "", 0, nil, 200)
	r = requestJSON(t, server, "GET", path+"/readiness", admin, "", 0, nil, 200)
	if box["state"] != "UNKNOWN" || box["provider_sandbox_id"] == nil || r["desired_state"] != "KILLED" || r["guest_agent_ready"] != false || r["workspace_ready"] != false {
		t.Fatalf("revoked in-flight creation lost its identity or published Guest access: %v %v", box, r)
	}
	requireRuntimeOperation(t, server, admin, requestJSON(t, server, "DELETE", path, admin, "cleanup", 0, map[string]any{}, 202))
	requireRuntimeOperation(t, server, admin, requestJSON(t, server, "POST", path+"/reconcile", admin, "cleanup-check", 0, map[string]any{}, 202))
	if requestJSON(t, server, "GET", path, admin, "", 0, nil, 200)["state"] != "DELETED" {
		t.Fatal("admin could not recover the revoked creation")
	}
}
