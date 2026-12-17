package httpapi

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type catalogGuest struct {
	runtime.Provider
	mu        sync.Mutex
	instances map[string]runtime.Instance
	identity  string
	build     string
	marker    string
	digest    string
	tag       string
	extraTool bool
}

func (g *catalogGuest) Fingerprint() string             { return g.identity }
func (*catalogGuest) Kind() string                      { return runtime.NativeKind }
func (*catalogGuest) VerifyScope(context.Context) error { return nil }

func (g *catalogGuest) Create(_ context.Context, req runtime.CreateRequest) (runtime.Instance, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if req.BuildRef != g.build {
		return runtime.Instance{}, &runtime.Error{Code: "BUILD_MISMATCH", Status: 409}
	}
	instance := runtime.Instance{ID: req.CreationKey, State: "running", CPUCount: max(req.CPUCount, 1), MemoryMB: max(req.MemoryMB, 512),
		EndAt: time.Now().Add(req.Timeout - time.Second)}
	g.instances[instance.ID] = instance
	return instance, nil
}

func (g *catalogGuest) Get(_ context.Context, ref runtime.Ref) (runtime.Instance, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if box, ok := g.instances[ref.ID]; ok && ref.CreationKey == ref.ID {
		return box, nil
	}
	return runtime.Instance{}, &runtime.Error{Code: "PROVIDER_NOT_FOUND", Status: 404}
}

func (g *catalogGuest) Probe(ctx context.Context, ref runtime.Ref, marker string) (runtime.Readiness, error) {
	if _, err := g.Get(ctx, ref); err != nil {
		return runtime.Readiness{}, err
	}
	return runtime.Readiness{GuestAgentReady: true, BuildVerified: marker == g.marker, GuestAgentSHA256: g.digest}, nil
}

func (g *catalogGuest) Exec(ctx context.Context, ref runtime.Ref, input runtime.Command) (runtime.Exit, error) {
	if _, err := g.Get(ctx, ref); err != nil {
		return runtime.Exit{}, err
	}
	switch input.Executable {
	case "/usr/bin/uname":
		return runtime.Exit{Stdout: "x86_64\n"}, nil
	case "/bin/busybox":
		if len(input.Args) == 0 && g.extraTool {
			return runtime.Exit{Stdout: "BusyBox v1.37.0 (RunIsle fixture)\n" + strings.Repeat("command ", 400)}, nil
		}
	case "/usr/bin/cat":
		if len(input.Args) == 1 && input.Args[0] == "/usr/local/share/runisle-build" {
			return runtime.Exit{Stdout: g.tag}, nil
		}
	}
	return runtime.Exit{Code: 127}, nil
}

func (g *catalogGuest) Kill(_ context.Context, ref runtime.Ref) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	box, ok := g.instances[ref.ID]
	if !ok || ref.CreationKey != ref.ID {
		return &runtime.Error{Code: "PROVIDER_NOT_FOUND", Status: 404}
	}
	box.State = "stopped"
	g.instances[ref.ID] = box
	return nil
}

func TestPostgresNativeCatalogRouting(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use scripts/test-control-plane.sh for catalog routing")
	}
	first, second := catalogFixture("a", false), catalogFixture("b", true)
	exerciseNativeCatalog(t, dsn, []platform.RuntimeBinding{first, second}, []string{"catalog-a\n", "catalog-b\n"})
}

func catalogFixture(name string, extraTool bool) platform.RuntimeBinding {
	digest := strings.Repeat(name, 64)
	fixture := &catalogGuest{instances: make(map[string]runtime.Instance), build: "sha256:" + digest,
		identity: "manager-" + name, marker: digest, digest: digest, tag: "catalog-" + name + "\n", extraTool: extraTool}
	return platform.RuntimeBinding{Provider: fixture, InstanceID: "native-" + name, TemplateRevisionID: "image-" + name,
		BuildRef: fixture.build, BuildMarkerSHA256: digest, CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker",
			KernelDigest: "sha256:" + digest, RootFSDigest: "sha256:" + digest, GuestAgentDigest: "sha256:" + digest,
			FirecrackerVersion: runtime.NativeFirecrackerVersion}}
}

func exerciseNativeCatalog(t *testing.T, dsn string, bindings []platform.RuntimeBinding, markers []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("catalog"), "Native catalog", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("foreign"), "Unrelated catalog", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	for i := range bindings {
		bindings[i].TenantID = owner.TenantID
		if err := server.ConfigureRuntime(ctx, bindings[i]); err != nil {
			t.Fatal(err)
		}
	}
	alias := bindings[0]
	alias.InstanceID, alias.TemplateRevisionID = "foreign-manager-alias", "foreign-image-alias"
	if err := server.ConfigureRuntime(ctx, alias); err == nil {
		t.Fatal("the same runtime manager was registered twice")
	}
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	list := requestJSON(t, server, "GET", "/api/v1/runtime-providers", token, "", 0, nil, 200)
	if len(list["items"].([]any)) != 2 {
		t.Fatalf("REST did not expose both configured runtime managers: %v", list)
	}
	page := callMCP(t, ctx, client, "runtime_provider_list", map[string]any{"limit": 1}, "ok", "")
	next := callMCP(t, ctx, client, "runtime_provider_list", map[string]any{"limit": 1, "cursor": page["next_cursor"]}, "ok", "")
	if len(page["items"].([]any)) != 1 || len(next["items"].([]any)) != 1 || next["next_cursor"] != nil ||
		page["items"].([]any)[0].(map[string]any)["runtime_instance_id"] == next["items"].([]any)[0].(map[string]any)["runtime_instance_id"] {
		t.Fatal("MCP pagination failed to traverse distinct runtime managers")
	}
	foreign := requestJSON(t, server, "GET", "/api/v1/runtime-providers", outsider, "", 0, nil, 200)
	if len(foreign["items"].([]any)) != 0 {
		t.Fatal("unrelated tenant discovered a runtime manager")
	}
	project, source, revision := prepareNativeMatrixSource(t, server, token)
	for i, binding := range bindings {
		t.Logf("probing runtime=%s template=%s", binding.InstanceID, binding.TemplateRevisionID)
		op := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, fmt.Sprintf("probe-box-%d", i), 0,
			map[string]any{"project_id": project, "template_id": binding.TemplateRevisionID, "vcpu": 1, "memory_mb": 512}, 202)
		waitMatrixOperation(t, ctx, server, token, op)
		box := "/api/v1/sandboxes/" + op["resource_id"].(string)
		waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "POST", box+"/image-probe", token,
			fmt.Sprintf("probe-%d", i), 0, map[string]any{}, 202))
		waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "DELETE", box, token,
			fmt.Sprintf("cleanup-%d", i), 0, map[string]any{}, 202))
	}
	intent := map[string]any{"scope": map[string]any{"kind": "project"}, "task_kind": "develop", "role": "workspace"}
	resolve := func(key string, extra map[string]any) map[string]any {
		t.Helper()
		input := map[string]any{"project_id": project, "project_revision_manifest_id": revision, "environment_context": intent}
		for name, value := range extra {
			input[name] = value
		}
		return requestJSON(t, server, "POST", "/api/v1/environments/resolve", token, key, 0, input, 200)
	}
	potential := resolve("ambiguous", nil)["environment_resolution"].(map[string]any)
	if potential["status"] != "needs_selection" || len(potential["candidate_template_revision_ids"].([]any)) != 2 {
		t.Fatalf("equally eligible builds were silently resolved: %v", potential)
	}
	profile := func(name, image string, requirements []map[string]any) string {
		t.Helper()
		selection := map[string]any{"mode": "capability_match"}
		if image != "" {
			selection = map[string]any{"mode": "pinned_template", "template_revision_id": image}
		}
		spec := map[string]any{"selection": selection, "runtime_instance_ids": []string{bindings[0].InstanceID, bindings[1].InstanceID},
			"platform":          map[string]any{"os": "linux", "architecture": "amd64"},
			"tool_requirements": requirements, "required_capabilities": []string{"process_exec"}, "secret_refs": []string{},
			"resource_limits": map[string]int{"vcpu": 1, "memory_mb": 512}, "working_directory": ".",
			"package_install_policy": "allow_declared", "fallback_policy": "none"}
		created := requestJSON(t, server, "POST", "/api/v1/environment-profiles", token, "profile-"+name, 0,
			map[string]any{"name": "Profile " + name, "spec": spec}, 201)
		return created["profile_id"].(string)
	}
	profiles := []string{profile("first", bindings[0].TemplateRevisionID, []map[string]any{}), profile("second", bindings[1].TemplateRevisionID, []map[string]any{})}
	toolProfile := profile("tool-selection", "", []map[string]any{{"name": "busybox", "version_constraint": ">=1.0.0", "required": true, "purpose": "utility"}})
	resolvedTool := resolve("tool-plan", map[string]any{"environment_request": map[string]string{"mode": "profile", "profile_id": toolProfile}})
	toolPlan, _ := resolvedTool["plan"].(map[string]any)
	if toolPlan == nil || toolPlan["template_revision_id"] != bindings[1].TemplateRevisionID {
		t.Fatalf("catalog did not select the build with the measured required tool: %v", resolvedTool["environment_resolution"])
	}
	plans := make([]string, 0, 2)
	for i, binding := range bindings {
		plan := resolve(fmt.Sprintf("plan-%d", i), map[string]any{"environment_request": map[string]string{"mode": "profile", "profile_id": profiles[i]}})["plan"].(map[string]any)
		if plan["runtime_instance_id"] != binding.InstanceID || plan["template_revision_id"] != binding.TemplateRevisionID {
			t.Fatalf("profile selected the wrong provider or build: %v", plan)
		}
		plans = append(plans, plan["plan_id"].(string))
		launch := callMCP(t, ctx, client, "sandbox_create", map[string]any{"project_id": project, "plan_id": plans[i], "idempotency_key": fmt.Sprintf("launch-%d", i)}, "accepted", "")
		waitMatrixOperation(t, ctx, server, token, launch)
		box := "/api/v1/sandboxes/" + launch["resource_id"].(string)
		observed := requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
		if observed["runtime_instance_id"] != binding.InstanceID || observed["template_revision_id"] != binding.TemplateRevisionID {
			t.Fatal("running Sandbox was assigned to another provider or image")
		}
		exec := requestJSON(t, server, "POST", box+"/exec", token, fmt.Sprintf("marker-%d", i), 0, map[string]any{
			"executable": "/usr/bin/cat", "args": []string{"/usr/local/share/runisle-build"}, "working_dir": "/workspace", "timeout_seconds": 4,
		}, 202)
		waitMatrixOperation(t, ctx, server, token, exec)
		output := requestJSON(t, server, "GET", "/api/v1/executions/"+exec["resource_id"].(string), token, "", 0, nil, 200)
		if output["stdout"] != markers[i] || output["exit_code"] != float64(0) {
			t.Fatalf("the pinned build did not return its expected marker: %v", output)
		}
		waitMatrixOperation(t, ctx, server, token, requestJSON(t, server, "DELETE", box, token, fmt.Sprintf("close-%d", i), 0, map[string]any{}, 202))
		t.Logf("runtime=%s template=%s, separate execution and marker confirmed", binding.InstanceID, binding.TemplateRevisionID)
	}
	requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "contradictory-template", 0,
		map[string]any{"project_id": project, "plan_id": plans[1], "template_id": bindings[0].TemplateRevisionID}, 400)
	checkMultiRuntimePreview(t, server, token, project, source, revision, profiles, bindings)
}

func checkMultiRuntimePreview(t *testing.T, server *testServer, token, project, source, revision string,
	profiles []string, bindings []platform.RuntimeBinding) {
	t.Helper()
	target := requestJSON(t, server, "POST", "/api/v1/test-targets", token, "dag-target", 0, map[string]any{"project_id": project, "name": "Multi-Guest target",
		"spec": map[string]any{"kind": "sandbox_service", "allowed_origins": []string{"http://127.0.0.1:3197"},
			"network_policy_id": "catalog-route", "credential_secret_refs": []string{}, "health_path": "/health", "service_component_key": "app"}}, 201)
	targetID := target["target_id"]
	components := []map[string]any{
		{"component_key": "app", "role": "app_under_test", "scope": map[string]string{"kind": "project"}, "depends_on": []string{},
			"expose_ports": []int{3197}, "environment_request": map[string]string{"mode": "profile", "profile_id": profiles[0]},
			"start_command": map[string]any{"executable": "/usr/bin/node", "args": []string{"/workspace/suite/app.cjs"},
				"working_dir": "/workspace", "timeout_seconds": 40}},
		{"component_key": "runner", "role": "test_runner", "scope": map[string]string{"kind": "project"}, "depends_on": []string{"app"},
			"environment_request": map[string]string{"mode": "profile", "profile_id": profiles[1]},
			"test_command": map[string]any{"executable": "/usr/bin/node", "args": []string{"/opt/runisle-browser/run.cjs", "/workspace/suite/passing.cjs"},
				"working_dir": "/workspace", "timeout_seconds": 40}},
	}
	browser := map[string]any{"engine": "chromium", "brand": "chromium", "version": "151.0.7922.34", "os": map[string]string{"family": "linux"}}
	axis := map[string]any{"axis_id": "browser", "values": []any{map[string]any{"value_id": "chromium", "component_key": "runner", "kind": "browser", "browser": browser}}}
	spec := map[string]any{"suite": map[string]any{"kind": "project_source", "source_id": source, "project_revision_manifest_id": revision, "path": "."},
		"target_id": targetID, "expected_target_version": 1, "parallelism_limit": 1, "timeout_seconds": 120, "fail_fast": false, "environments": components,
		"browser_execution":   map[string]any{"location": "local", "framework": "playwright", "protocol": "playwright", "browser": browser},
		"matrix":              map[string]any{"axes": []any{axis}, "exclude": []any{}, "optional_combinations": []any{}, "max_cells": 1},
		"test_data_isolation": map[string]any{"mode": "per_attempt_namespace"},
		"artifact_policy":     map[string]any{"collect_on": "always", "kinds": []string{"environment_proof"}, "retention_seconds": 3600, "redact_secrets": true}}
	plan := requestJSON(t, server, "POST", "/api/v1/test-plans", token, "dag-plan", 0,
		map[string]any{"project_id": project, "name": "Multiple fixed images", "spec": spec}, 201)
	preview := requestJSON(t, server, "POST", "/api/v1/test-plans/"+plan["test_plan_id"].(string)+"/matrix-previews", token, "dag-preview", 1,
		map[string]any{"project_id": project, "test_plan_revision_id": plan["test_plan_revision_id"], "project_revision_manifest_id": revision}, 200)
	cell := preview["cells"].([]any)[0].(map[string]any)
	resolved := cell["environment_plans"].([]any)
	if cell["capability_status"] == "supported" || len(resolved) != 2 ||
		resolved[0].(map[string]any)["runtime_instance_id"] != bindings[0].InstanceID || resolved[1].(map[string]any)["runtime_instance_id"] != bindings[1].InstanceID {
		t.Fatalf("matrix did not pin independent images or did not report the missing private link: %v", cell)
	}
}
