package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func TestPostgresLiveImageBuild(t *testing.T) {
	filename := os.Getenv("RUNISLE_TEST_IMAGE_BUILDERS_FILE")
	if filename == "" {
		t.Skip("requires one isolated, unused deployment slot and a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 17*time.Minute)
	defer cancel()
	data, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal("read dedicated builder configuration")
	}
	var slots []platform.ImageBuilder
	if json.Unmarshal(data, &slots) != nil || len(slots) != 1 {
		t.Fatal("a single dedicated builder configuration is required")
	}
	slot := slots[0]
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, slot.Recipe.Tenant, "Image acceptance", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	if slot.Recipe.Kind == runtime.E2BKind {
		provider, err := runtime.NewE2B(runtime.E2BConfig{
			APIOrigin: os.Getenv("RUNISLE_TEST_E2B_API_ORIGIN"), ProxyOrigin: os.Getenv("RUNISLE_TEST_E2B_PROXY_ORIGIN"),
			TeamID: os.Getenv("RUNISLE_TEST_E2B_TEAM_ID"), APIKey: readLiveE2BTestKey(t, os.Getenv("RUNISLE_TEST_E2B_API_KEY_FILE")),
			GuestUser: "runisle", WorkspaceHelperSHA256: slot.Recipe.Guest,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, Provider: provider,
			BuildRef: slot.Recipe.BaseBuild, TemplateRevisionID: slot.Recipe.BaseTemplate, InstanceID: slot.Recipe.Runtime,
			BuildMarkerSHA256: os.Getenv("RUNISLE_TEST_E2B_MARKER_SHA")}); err != nil {
			t.Fatal(err)
		}
	}
	if err := server.ConfigureImageBuilders(ctx, slots); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	admin := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	legacy := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.LegacyProtocol)
	list := requestJSON(t, server, "GET", "/api/v1/image-build-recipes", token, "", 0, nil, 200)
	item := list["items"].([]any)[0].(map[string]any)
	fields := map[string]any{"runtime_instance_id": slot.Recipe.Runtime, "recipe_artifact_id": slot.Recipe.ID, "name": "Launch verification", "recipe_sha256": item["recipe_sha256"], "idempotency_key": "create"}
	if slot.Recipe.BaseTemplate != "" {
		fields["base_template_revision_id"] = slot.Recipe.BaseTemplate
	}
	callMCP(t, ctx, admin, "image_build_start", fields, "error", "UNSUPPORTED_CAPABILITY")
	delete(fields, "idempotency_key")
	build := requestJSON(t, server, "POST", "/api/v1/image-builds", token, "create", 0, fields, 202)
	start := time.Now()
	replay := requestJSON(t, server, "POST", "/api/v1/image-builds", token, "create", 0, fields, 202)
	if replay["image_build_id"] != build["image_build_id"] {
		t.Fatal("admin REST replay mismatch")
	}
	waitLiveE2BOperation(t, ctx, server, token, build)
	id := build["image_build_id"].(string)
	final := callMCP(t, ctx, legacy, "image_build_get", map[string]any{"image_build_id": id}, "ok", "")
	if final["state"] != "succeeded" {
		t.Fatal("build did not settle")
	}
	probe := requestJSON(t, server, "GET", "/api/v1/image-builds/"+id+"/artifacts/"+final["verification_artifact_ids"].([]any)[0].(string), token, "", 0, nil, 200)
	verify := probe["verification"].(map[string]any)
	if verify["build_ref"] == slot.Recipe.BaseBuild || verify["guest_agent_version"] == "" {
		t.Fatal("invalid template or probe")
	}
	revision := final["result_template_revision_id"].(string)
	var defaults int
	for _, measured := range verify["tools"].([]any) {
		tool := measured.(map[string]any)
		if tool["active_by_default"] == true {
			defaults++
		}
		t.Logf("tool=%s version=%s default=%t", tool["name"], tool["version"], tool["active_by_default"])
	}
	if defaults == 0 {
		t.Fatal("expected at least one measured default tool in the acceptance fixture")
	}
	t.Logf("provider=%s recipe_sha256=%s evidence_sha256=%s marker_sha256=%s build_duration_s=%d guest_version=%s installed_tools=%d",
		slot.Recipe.Kind, item["recipe_sha256"], probe["sha256"], verify["marker_sha256"], int(time.Since(start).Seconds()), verify["guest_agent_version"], len(verify["tools"].([]any)))
	image := requestJSON(t, server, "GET", "/api/v1/image-catalog/"+revision, token, "", 0, nil, 200)
	if image["catalog_status"] != "quarantined" {
		t.Fatal("candidate published without a decision")
	}
	mutate := func(status string) {
		t.Helper()
		image = requestJSON(t, server, "PATCH", "/api/v1/image-catalog/"+image["image_id"].(string)+"/status", token, status, int(image["version"].(float64)), map[string]any{"catalog_status": status, "reason": "Launch verification"}, 200)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "Launch"}, 201)
	payload := map[string]any{"project_id": project["project_id"], "template_id": revision,
		"lifecycle_policy": map[string]any{"hard_expires_at": time.Now().UTC().Add(130 * time.Second)}}
	requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "quarantined", 0, payload, 409)
	mutate("enabled")
	launched := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "live", 0, payload, 202)
	waitLiveE2BOperation(t, ctx, server, token, launched)
	path := "/api/v1/sandboxes/" + launched["resource_id"].(string)
	defer func() {
		stop := requestJSON(t, server, "POST", path+"/kill", token, "stop", 0, map[string]any{}, 202)
		waitLiveE2BOperation(t, ctx, server, token, stop)
		if slot.Recipe.Kind == runtime.E2BKind {
			reconcile := requestJSON(t, server, "POST", path+"/reconcile", token, "confirm-stop", 0, map[string]any{}, 202)
			waitLiveE2BOperation(t, ctx, server, token, reconcile)
		}
		if requestJSON(t, server, "GET", path, token, "", 0, nil, 200)["state"] != "KILLED" {
			t.Fatal("sandbox termination did not converge")
		}
	}()
	mutate("deprecated")
	requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "retired", 0, payload, 409)
	active := requestJSON(t, server, "GET", path, token, "", 0, nil, 200)
	ready := requestJSON(t, server, "GET", path+"/readiness", token, "", 0, nil, 200)
	if active["template_revision_id"] != revision || active["state"] != "RUNNING" || ready["build_verified"] != true {
		t.Fatal("retirement invalidated an existing verified sandbox")
	}
	t.Log("quarantine, approval, immutable launch, retirement, historical sandbox retention and new placement denial verified")
}
