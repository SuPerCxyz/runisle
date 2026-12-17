package httpapi

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/guestpreview"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type targetSessionGuest struct{ *sessionRuntimeFixture }

func (f *targetSessionGuest) VerifyIsolation(ctx context.Context, r runtime.Ref) error {
	_, err := f.Get(ctx, r)
	return err
}
func (*targetSessionGuest) ReadPreview(context.Context, runtime.Ref, guestpreview.Request) (guestpreview.Page, error) {
	return guestpreview.Page{}, errors.New("no preview")
}

func TestPostgresTargetSession(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Target sessions", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	guest := &targetSessionGuest{&sessionRuntimeFixture{&newCheckpointGuestFixture(t).taskGuestFixture}}
	const template = "plain-native"
	digest := "sha256:" + strings.Repeat("a", 64)
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, TemplateRevisionID: template, InstanceID: "isolated", BuildRef: digest, BuildMarkerSHA256: strings.Repeat("b", 64), Provider: guest, NativePlaywrightPolicy: "private-suite",
		CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: digest, RootFSDigest: digest, GuestAgentDigest: "sha256:" + taskGuestDigest, FirecrackerVersion: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	pid, source, revision := prepareNativeFixtureSource(t, server, token, []string{"case.ts"}, []string{"saved"})
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	type row = map[string]any
	post := func(path, key string, body row, status int) row {
		t.Helper()
		return requestJSON(t, server, "POST", "/api/v1"+path, token, key, 0, body, status)
	}
	seed := post("/sandboxes", "seed", row{"project_id": pid, "template_id": template}, 202)
	requireRuntimeOperation(t, server, token, seed)
	seedPath := "/sandboxes/" + seed["resource_id"].(string)
	requireRuntimeOperation(t, server, token, post(seedPath+"/image-probe", "probe", row{}, 202))
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", "/api/v1"+seedPath, token, "seed-stop", 0, row{}, 202))
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	profile := post("/environment-profiles", "profile", row{"name": "Isolated tests", "spec": row{"selection": row{"mode": "pinned_template", "template_revision_id": template}, "required_capabilities": []string{}, "runtime_instance_ids": []string{"isolated"}, "platform": row{"os": "linux", "architecture": "amd64"}, "tool_requirements": []row{}, "resource_limits": row{"vcpu": 1, "memory_mb": 320}, "working_directory": ".", "package_install_policy": "allow_declared", "fallback_policy": "none", "secret_refs": []string{}}}, 201)
	spec := func(policy, origin string) row {
		return row{"kind": "sandbox_service", "network_policy_id": policy, "allowed_origins": []string{origin}, "service_component_key": "runner", "credential_secret_refs": []string{}}
	}
	version := 0
	bind := func(key string, target row) row {
		t.Helper()
		value := post("/test-targets", key, row{"project_id": pid, "name": key, "spec": target}, 201)
		scope := row{"kind": "source", "source_id": source}
		callMCP(t, ctx, client, "project_environment_bind", row{"scope": scope, "task_kind": "e2e", "role": "test_runner", "target_id": value["target_id"], "project_id": pid, "profile_id": profile["profile_id"], "profile_revision_id": profile["profile_revision_id"], "policy": row{"selection": "pinned_revision", "revalidate_on_dependency_change": true, "fallback": "none"}, "expected_version": version, "idempotency_key": "bind-" + key}, "ok", "")
		version++
		return row{"scope": scope, "task_kind": "e2e", "role": "test_runner", "target_id": value["target_id"]}
	}
	open := func(intent row) row {
		return row{"explicit_project_id": pid, "baseline": row{"project_revision_manifest_id": revision}, "resume_mode": "new_from_saved_revision", "environment_context": intent, "environment_request": row{"mode": "auto"}}
	}
	assertBlocked := func(key string, body row) {
		t.Helper()
		result := post("/sessions/open", key, body, 200)
		if result["plan_id"] != nil || result["operation_id"] != nil || result["sandbox_id"] != nil || result["environment_resolution"].(row)["status"] != "blocked" {
			t.Fatal("expected blocked target", key, result["stage"])
		}
	}
	const origin = "http://127.0.0.1:3197"
	assertBlocked("wrong-policy", open(bind("outside", spec("another", origin))))
	assertBlocked("wrong-origin", open(bind("external", spec("private-suite", "https://test.invalid"))))
	assertBlocked("wrong-port", open(bind("port", spec("private-suite", "http://127.0.0.1:80"))))
	assertBlocked("no-provider", open(bind("outside-web", row{"kind": "external_url", "network_policy_id": "private-suite", "allowed_origins": []string{"https://fixture.invalid"}, "base_url": "https://fixture.invalid/test", "credential_secret_refs": []string{}, "ownership_proof_ref": "unconfirmed"})))
	withSecret := spec("private-suite", origin)
	withSecret["credential_secret_refs"] = []string{"untrusted"}
	assertBlocked("with-secret", open(bind("secret", withSecret)))
	intent := bind("approved", spec("private-suite", origin))
	body := open(intent)
	launch := post("/sessions/open", "ready", body, 200)
	if launch["operation_id"] == nil {
		t.Fatal("allowed session not queued", launch["environment_resolution"])
	}
	requireRuntimeOperation(t, server, token, row{"operation_id": launch["operation_id"]})
	repeat := open(intent)
	repeat["idempotency_key"] = "ready"
	ready := callMCP(t, ctx, client, "session_open", repeat, "ok", "")
	if ready["stage"] != "ready" || ready["session_id"] != launch["session_id"] || ready["plan_id"] != launch["plan_id"] || ready["guest_agent_ready"] != true || ready["workspace_ready"] != true || ready["image_ready"] != true || ready["tools_ready"] != true {
		t.Fatal("MCP did not confirm the same session")
	}
	denied := post("/sandboxes", "no-direct", row{"project_id": pid, "plan_id": ready["plan_id"]}, 409)
	if denied["code"] != "TEST_RUN_MANAGED" {
		t.Fatal("target plan allowed standalone use")
	}
	locked := open(intent)
	locked["environment_request"] = row{"mode": "locked_plan", "plan_id": ready["plan_id"]}
	assertBlocked("cross-session", locked)
	path := "/api/v1/sandboxes/" + ready["sandbox_id"].(string)
	denied = requestJSON(t, server, "PUT", path+"/network", token, "network", 0, row{"network_policy_id": "isolated-preview"}, 409)
	if denied["code"] != "TEST_RUN_MANAGED" {
		t.Fatal("private target workspace preview was not denied")
	}
	requestJSON(t, server, "PATCH", "/api/v1/test-targets/"+intent["target_id"].(string), token, "edit-target", 1, row{"project_id": pid, "spec": spec("private-suite", origin)}, 200)
	stale := post("/sessions/open", "ready", body, 200)
	if stale["stage"] != "needs_revalidation" || stale["guest_agent_ready"] == true || stale["operation_id"] != nil || stale["sandbox_id"] != nil {
		t.Fatal("target change exposed a stale ready receipt")
	}
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", path, token, "finish", 0, row{}, 202))
	var count int
	err = db.QueryRow(ctx, `SELECT count(*) FROM runtime_sandboxes WHERE tenant_id=$1 AND session_id IS NOT NULL`, owner.TenantID).Scan(&count)
	if err != nil || count != 1 {
		t.Fatal("unexpected standalone target allocations", count, err)
	}
	wid := ready["workspace_ids"].([]any)[0].(string)
	assertBlocked("foreign-continue", row{"resume_mode": "continue_workspace", "workspace_id": wid, "environment_context": intent, "environment_request": row{"mode": "auto"}})
	generic := post("/sessions/open", "ordinary", row{"resume_mode": "continue_workspace", "workspace_id": wid, "template_id": template}, 200)
	if generic["operation_id"] == nil || generic["plan_id"] == ready["plan_id"] || generic["session_id"] == ready["session_id"] {
		t.Fatal("owner cannot reuse private source independently of expired target")
	}
	requireRuntimeOperation(t, server, token, generic)
	plan := requestJSON(t, server, "GET", "/api/v1/environments/plans/"+generic["plan_id"].(string), token, "", 0, nil, 200)
	if value, _ := plan["environment_context"].(row)["target_id"].(string); value != "" {
		t.Fatal("ordinary use inherited a target")
	}
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", "/api/v1/sandboxes/"+generic["sandbox_id"].(string), token, "ordinary-stop", 0, row{}, 202))
	another := post("/sessions/open", "fresh", body, 200)
	requireRuntimeOperation(t, server, token, another)
	if _, err := db.Exec(ctx, `UPDATE environment_image_probes SET observed_at=clock_timestamp()-interval '2 hours', expires_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1`, owner.TenantID); err != nil {
		t.Fatal(err)
	}
	expired := post("/sessions/open", "fresh", body, 200)
	if expired["stage"] != "needs_revalidation" || expired["plan_id"] != nil || expired["sandbox_id"] != nil || expired["tools_ready"] == true {
		t.Fatal("expired evidence replayed as ready")
	}
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", "/api/v1/sandboxes/"+another["sandbox_id"].(string), token, "fresh-stop", 0, row{}, 202))
	t.Log("PE-019 REST launch / MCP replay, isolation, policy, target scope, direct launch, cross-session lock, ordinary source reuse, stale target and expired proof verified")
}
