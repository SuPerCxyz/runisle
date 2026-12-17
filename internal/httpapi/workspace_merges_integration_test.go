package httpapi

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresWorkspaceMergeCASAndConflicts(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for workspace merge tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	_, token, err := server.Bootstrap(ctx, platform.NewID("merge"), "Workspace merges", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, stranger, err := server.Bootstrap(ctx, platform.NewID("outside"), "Unrelated", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]string{"name": "Fixture"}, 201)
	id, base := project["project_id"].(string), project["project_revision_manifest_id"].(string)
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	outsider := connectMCP(t, ctx, mcpHTTP(server, stranger), mcpapi.LegacyProtocol)

	makeWorkspace := func(name string) string {
		t.Helper()
		return requestJSON(t, server, "POST", "/api/v1/workspaces", token, "open-"+name, 0,
			map[string]string{"project_id": id, "base_revision": base, "name": name}, 201)["workspace_id"].(string)
	}
	n := 0
	editAndSave := func(workspace string, path, value string, generation int) string {
		t.Helper()
		n++
		key := fmt.Sprintf("merge-step-%d", n)
		endpoint := "/api/v1/workspaces/" + workspace
		ref := object([]byte(value))
		up := requestJSON(t, server, "POST", "/api/v1/uploads", token, key+"/upload", 0,
			map[string]any{"project_id": id, "chunks": []platform.ObjectRef{ref}}, 201)
		if up["required_upload_bytes"].(float64) > 0 {
			rawRequest(t, server, "PUT", "/api/v1/uploads/"+up["upload_id"].(string)+"/chunks/0", token, []byte(value), 204).Body.Close()
		}
		lease := requestJSON(t, server, "POST", endpoint+"/lease", token, key+"/lease", 0, map[string]int{"ttl_seconds": 60}, 200)
		requestJSON(t, server, "PATCH", endpoint+"/files", token, key+"/write", 0, map[string]any{"expected_generation": generation,
			"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"],
			"changes": []platform.FileChange{{Path: path, File: &platform.File{Size: ref.Size, SHA256: ref.SHA256, Mode: 0600}}}}, 200)
		released := requestJSON(t, server, "DELETE", endpoint+"/lease", token, key+"/release", 0,
			map[string]any{"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"]}, 200)
		cp := requestJSON(t, server, "POST", endpoint+"/checkpoints", token, key+"/save", int(released["version"].(float64)),
			map[string]string{"target_durability": "host_local"}, 201)
		return cp["checkpoint_id"].(string)
	}
	left, right := makeWorkspace("left"), makeWorkspace("right")
	editAndSave(left, "same", "left-only", 0)
	editAndSave(right, "same", "right-only", 0)
	planArgs := map[string]any{"source_workspace_id": left, "target_workspace_id": right, "base_revision": base}
	conflict := callMCP(t, ctx, mcp, "workspace_merge_plan", planArgs, "ok", "")
	if !slices.Equal(conflict["conflicts"].([]any), []any{"same"}) {
		t.Fatal("the independent same-path changes were not reported")
	}
	applyArgs := map[string]any{"merge_plan_id": conflict["merge_plan_id"], "expected_target_generation": conflict["target_generation"], "idempotency_key": "conflict"}
	callMCP(t, ctx, mcp, "workspace_merge_apply", applyArgs, "error", "MERGE_CONFLICT")
	callMCP(t, ctx, outsider, "workspace_merge_apply", applyArgs, "error", "NOT_FOUND")

	clean := makeWorkspace("target")
	editAndSave(clean, "separate", "target-only", 0)
	endpoint := "/api/v1/workspaces/" + clean
	body := map[string]any{"source_workspace_id": left, "base_revision": base}
	plan := requestJSON(t, server, "POST", endpoint+"/merge-plans", token, "", 0, body, 200)
	review := requestJSON(t, server, "GET", endpoint+"/merge-plans/"+plan["merge_plan_id"].(string), token, "", 0, nil, 200)
	if review["merge_plan_id"] != plan["merge_plan_id"] || len(plan["conflicts"].([]any)) > 0 {
		t.Fatal("disjoint edits should merge")
	}
	editAndSave(clean, "latest", "new target generation", 1)
	requestJSON(t, server, "POST", endpoint+"/merges", token, "stale", 0,
		map[string]any{"merge_plan_id": plan["merge_plan_id"], "expected_target_generation": plan["target_generation"]}, 409)
	plan = requestJSON(t, server, "POST", endpoint+"/merge-plans", token, "", 0, body, 200)
	apply := map[string]any{"merge_plan_id": plan["merge_plan_id"], "expected_target_generation": plan["target_generation"]}
	requestJSON(t, server, "POST", "/api/v1/workspaces/"+right+"/merges", token, "wrong-target", 0, apply, 404)

	// The original plan remains pinned even when the source saves a newer checkpoint.
	editAndSave(left, "same", "left after plan", 1)
	result := requestJSON(t, server, "POST", endpoint+"/merges", token, "apply", 0, apply, 200)
	apply["idempotency_key"] = "replay"
	replayed := callMCP(t, ctx, mcp, "workspace_merge_apply", apply, "ok", "")
	if result["state"] != "succeeded" || result["operation_id"] != replayed["operation_id"] {
		t.Fatal("a repeated plan applied twice")
	}
	files := requestJSON(t, server, "GET", endpoint+"/files", token, "", 0, nil, 200)["files"].([]any)
	matches := make(map[string]string)
	for _, item := range files {
		entry := item.(map[string]any)
		matches[entry["path"].(string)] = entry["sha256"].(string)
	}
	for name, value := range map[string]string{"same": "left-only", "separate": "target-only", "latest": "new target generation"} {
		if matches[name] != object([]byte(value)).SHA256 {
			t.Fatalf("merged %s does not match its immutable input", name)
		}
	}
	meta := requestJSON(t, server, "GET", endpoint, token, "", 0, nil, 200)
	if meta["current_generation"] != float64(3) || meta["checkpoint_generation"] != float64(2) {
		t.Fatal("merge must keep current and saved generations distinct")
	}
}
