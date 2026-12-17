package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"runisle/contracts"
	"runisle/internal/platform"
)

func TestOpenAPIRegisteredRoutes(t *testing.T) {
	registry := openAPIRegistry(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	server, mux := registerAPI(nil, registry, log)
	offline, err := server.openAPIDocument()
	if err != nil {
		t.Fatal(err)
	}
	paths := offline["paths"].(map[string]map[string]any)
	operations := make(map[string]string)
	for path, methods := range paths {
		for method, raw := range methods {
			operation := raw.(schema)
			id := operation["operationId"].(string)
			if previous, duplicate := operations[id]; duplicate {
				t.Fatalf("duplicate operation ID %q for %s and %s", id, previous, path)
			}
			operations[id] = path
			candidate := pathParameter.ReplaceAllString(path, "openapi-fixture")
			_, pattern := mux.Handler(httptest.NewRequest(strings.ToUpper(method), candidate, nil))
			if pattern != strings.ToUpper(method)+" "+path {
				t.Fatalf("%s %s does not match a registered route: %q", method, path, pattern)
			}
			for _, part := range pathParameter.FindAllStringSubmatch(path, -1) {
				field := openAPIParameter(t, operation, part[1], "path")
				if field["required"] != true {
					t.Fatalf("%s %s path parameter %s is optional", method, path, part[1])
				}
			}
		}
	}
	for _, path := range []string{"/healthz", "/readyz", "/api/v1/openapi.json"} {
		security, public := paths[path]["get"].(schema)["security"].([]any)
		if !public || len(security) != 0 {
			t.Fatalf("%s is missing the public security override", path)
		}
	}
	if paths["/metrics"]["get"].(schema)["security"] != nil {
		t.Fatal("metrics must inherit bearer authentication")
	}
	chunk := paths["/api/v1/uploads/{id}/chunks/{index}"]["put"].(schema)
	if index := openAPIParameter(t, chunk, "index", "path"); index["schema"].(schema)["type"] != "integer" {
		t.Fatal("the upload chunk position is not an integer")
	}
	if chunk["requestBody"].(schema)["content"].(schema)["application/octet-stream"] == nil ||
		chunk["responses"].(schema)["204"].(schema)["content"] != nil {
		t.Fatal("the chunk upload must describe raw bytes and a no-content response")
	}
	if operations["repository_sync_plan"] == operations["repository_sync_plan_by_repository"] {
		t.Fatal("the repository sync-plan routes were not documented under distinct identifiers")
	}
	profileList := paths["/api/v1/projects/{id}/environment-bindings"]["get"].(schema)
	if scope := openAPIParameter(t, profileList, "scope", "query"); scope["content"].(schema)["application/json"] == nil {
		t.Fatal("encoded scope was not documented as JSON")
	}
	runList := paths["/api/v1/test-runs"]["get"].(schema)
	if project := openAPIParameter(t, runList, "project_id", "query"); project["required"] != true {
		t.Fatal("the list request must require an authorized project")
	}
	identity := paths["/api/v1/projects/{id}/identities"]["post"].(schema)
	if version := openAPIParameter(t, identity, "If-Match", "header"); version["required"] != true {
		t.Fatal("binding a project identity must require its current project version")
	}
	limits := paths["/api/v1/hosts/{id}/limits"]["patch"].(schema)
	if limits["operationId"] != "host.limits" {
		t.Fatal("Host limits route is not documented")
	}
	limitsBody := limits["requestBody"].(schema)["content"].(schema)["application/json"].(schema)["schema"].(schema)
	for _, field := range []string{"max_guests", "max_vcpu", "max_memory_mb", "max_disk_mb"} {
		found := false
		switch required := limitsBody["required"].(type) {
		case []string:
			found = slices.Contains(required, field)
		case []any:
			found = slices.Contains(required, any(field))
		}
		if !found {
			t.Fatalf("Host limits request does not require %s", field)
		}
	}
	components := offline["components"].(schema)["schemas"].(schema)
	sandboxCreate := components["sandbox.create.request"].(schema)
	if _, ok := sandboxCreate["properties"].(schema)["disk_size_mb"]; !ok {
		t.Fatal("sandbox.create request schema omits disk_size_mb")
	}
	nativeHost := components["NativeHost"].(schema)
	capacity := nativeHost["properties"].(schema)["capacity"].(schema)
	if _, ok := capacity["properties"].(schema)["max_guest_disk_mib"]; !ok {
		t.Fatal("NativeHost capacity schema omits max_guest_disk_mib")
	}
	vmImport := paths["/api/v1/vm-images/imports"]["post"].(schema)
	importBody := vmImport["requestBody"].(schema)["content"].(schema)["application/json"].(schema)["schema"].(schema)
	if auto, ok := importBody["properties"].(schema)["auto_cleanup"].(schema); !ok || auto["type"] != "boolean" {
		t.Fatal("VM image import schema omits auto_cleanup")
	}
	vmRetry := paths["/api/v1/vm-images/{id}/retry"]["post"].(schema)
	retryBody := vmRetry["requestBody"].(schema)["content"].(schema)["application/json"].(schema)["schema"].(schema)
	if auto, ok := retryBody["properties"].(schema)["auto_cleanup"].(schema); !ok || auto["type"] != "boolean" {
		t.Fatal("VM image retry schema omits auto_cleanup")
	}
	if auto, ok := components["VMImage"].(schema)["properties"].(schema)["auto_cleanup"].(schema); !ok || auto["type"] != "boolean" {
		t.Fatal("VMImage response schema omits auto_cleanup")
	}
	vmFields := components["VMImage"].(schema)["properties"].(schema)
	if _, ok := vmFields["desktop"].(schema); !ok {
		t.Fatal("VMImage response schema omits desktop")
	}
	vmBrowsers, ok := vmFields["browsers"].(schema)
	if !ok {
		t.Fatal("VMImage response schema omits browsers")
	}
	vmBrowserItems := vmBrowsers["properties"].(schema)["items"].(schema)["items"].(schema)
	if _, ok := vmBrowserItems["properties"].(schema)["executable_path"].(schema); !ok {
		t.Fatal("management browser schema omits executable_path")
	}
	metaFields := components["VMMetadata"].(schema)["properties"].(schema)
	if _, ok := metaFields["desktop"].(schema); !ok {
		t.Fatal("VMMetadata schema omits desktop")
	}
	sharedBrowsers, ok := metaFields["browsers"].(schema)
	if !ok {
		t.Fatal("VMMetadata schema omits browsers")
	}
	sharedItems := sharedBrowsers["properties"].(schema)["items"].(schema)["items"].(schema)
	if _, ok := sharedItems["properties"].(schema)["executable_path"]; ok {
		t.Fatal("shared VMMetadata browser schema exposes executable_path")
	}
	if _, ok := sharedItems["properties"].(schema)["bundle_revision"].(schema); !ok {
		t.Fatal("shared VMMetadata browser schema omits bundle_revision")
	}
	for _, action := range []string{"test_run_get", "test_run_list"} {
		value := components[action+".response"].(schema)
		run := value["$defs"].(schema)["TestRun"].(schema)
		coverage := run["properties"].(schema)["coverage_complete"].(schema)
		if coverage["type"] != "boolean" || !slices.Contains(run["required"].([]any), any("coverage_complete")) {
			t.Fatalf("%s must expose the separate REST coverage status", action)
		}
	}
	usage := paths["/api/v1/sandbox-artifacts/usage"]["get"].(schema)
	if usage["operationId"] != "sandbox.artifact.usage" {
		t.Fatal("artifact usage route is not documented")
	}
	usageFields := usage["responses"].(schema)["200"].(schema)["content"].(schema)["application/json"].(schema)["schema"].(schema)["properties"].(schema)
	for _, field := range []string{"used_bytes", "reserved_bytes", "quota_bytes"} {
		if _, ok := usageFields[field]; !ok {
			t.Fatalf("artifact usage schema omits %s", field)
		}
	}
	deleteOp := paths["/api/v1/sandbox-artifacts/{id}"]["delete"].(schema)
	if deleteOp["operationId"] != "sandbox.artifact.delete" {
		t.Fatal("artifact delete route is not documented")
	}
	if key := openAPIParameter(t, deleteOp, "Idempotency-Key", "header"); key["required"] != true {
		t.Fatal("artifact delete must require Idempotency-Key")
	}
	deleteFields := components["sandbox.artifact.delete.response"].(schema)["properties"].(schema)
	if deleteFields["deleted"].(schema)["type"] != "boolean" {
		t.Fatal("artifact delete response schema omits deleted")
	}
	saveFields := components["sandbox.artifact.save.response"].(schema)["properties"].(schema)
	if saveFields["size_bytes"].(schema)["maximum"] != float64(10737418240) {
		t.Fatal("artifact save schema does not allow 10 GiB")
	}
	if _, ok := saveFields["expires_at"].(schema)["anyOf"]; !ok {
		t.Fatal("artifact save schema does not allow a null expiry")
	}
	membership := paths["/api/v1/users/{id}/membership"]["patch"].(schema)
	membershipBody := membership["requestBody"].(schema)["content"].(schema)["application/json"].(schema)["schema"].(schema)
	if _, ok := membershipBody["properties"].(schema)["artifact_quota_bytes"]; !ok {
		t.Fatal("membership request schema omits artifact_quota_bytes")
	}
	memberFields := components["TenantMember"].(schema)["properties"].(schema)
	if _, ok := memberFields["artifact_quota_bytes"]; !ok {
		t.Fatal("member response schema omits artifact_quota_bytes")
	}
}

func TestPostgresOpenAPIWire(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	registry := openAPIRegistry(t)
	server := startTestServer(t, ctx, dsn, registry, false, filepath.Join(t.TempDir(), "objects"))
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "OpenAPI", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	offline := new(bytes.Buffer)
	if err := WriteOpenAPI(offline, registry, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatal(err)
	}
	live := rawRequest(t, server, http.MethodGet, "/api/v1/openapi.json", "", nil, 200)
	liveDocument, err := io.ReadAll(live.Body)
	live.Body.Close()
	if err != nil || !bytes.Equal(liveDocument, offline.Bytes()) {
		t.Fatal("the offline document and live description differ")
	}
	var spec schema
	if err := json.Unmarshal(liveDocument, &spec); err != nil {
		t.Fatal(err)
	}
	validator := jsonschema.NewCompiler()
	validator.DefaultDraft(jsonschema.Draft2020)
	if err := validator.AddResource("https://openapi.runisle.invalid/document", spec); err != nil {
		t.Fatal(err)
	}
	check := func(method, path, part string, value any, valid bool) {
		t.Helper()
		pointer := strings.NewReplacer("~", "~0", "/", "~1").Replace(path)
		compiled, err := validator.Compile("https://openapi.runisle.invalid/document#/paths/" + pointer + "/" + strings.ToLower(method) + "/" + part + "/content/application~1json/schema")
		if err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := contracts.Decode(bytes.NewReader(wire))
		if err != nil {
			t.Fatal(err)
		}
		if err := compiled.Validate(decoded); (err == nil) != valid {
			t.Fatalf("%s %s %s: wanted valid=%t, validation error %v", method, path, part, valid, err)
		}
	}
	call := func(method, template, path, token, key string, version int, body any, status int) schema {
		t.Helper()
		if body != nil {
			check(method, template, "requestBody", body, true)
		}
		value := requestJSON(t, server, method, path, token, key, version, body, status)
		check(method, template, "responses/"+strconv.Itoa(status), value, true)
		return value
	}
	requestJSON(t, server, http.MethodGet, "/readyz", "", "", 0, nil, 204)
	requestJSON(t, server, http.MethodGet, "/metrics", "", "", 0, nil, 401)
	errorResponse := requestJSON(t, server, http.MethodGet, "/api/v1/projects", "", "", 0, nil, 401)
	check(http.MethodGet, "/api/v1/projects", "responses/default", errorResponse, true)
	call(http.MethodGet, "/api/v1/tenants/{id}", "/api/v1/tenants/"+owner.TenantID, token, "", 0, nil, 200)
	call(http.MethodGet, "/api/v1/users", "/api/v1/users", token, "", 0, nil, 200)
	call(http.MethodGet, "/api/v1/users/{id}", "/api/v1/users/"+owner.UserID, token, "", 0, nil, 200)
	credentials := call(http.MethodGet, "/api/v1/api-keys", "/api/v1/api-keys?user_id="+owner.UserID, token, "", 0, nil, 200)
	credentials["items"].([]any)[0].(schema)["token"] = "unexpected"
	check(http.MethodGet, "/api/v1/api-keys", "responses/200", credentials, false)
	accessProject := call(http.MethodPost, "/api/v1/projects", "/api/v1/projects", token, "access-project", 0, schema{"name": "Access fixture"}, 201)
	accessPath := "/api/v1/projects/" + accessProject["project_id"].(string)
	grantSubject := call(http.MethodPost, "/api/v1/users", "/api/v1/users", token, "grant-user", 0, schema{"role": "member", "name": "Member"}, 201)
	grantPath := accessPath + "/members/" + grantSubject["user_id"].(string)
	const grantTemplate = "/api/v1/projects/{id}/members/{user}"
	call(http.MethodPatch, grantTemplate, grantPath, token, "acl-set", 1, schema{"role": "viewer"}, 200)
	check(http.MethodPatch, grantTemplate, "requestBody", schema{"role": "admin"}, false)
	call(http.MethodGet, "/api/v1/projects/{id}/access", accessPath+"/access?limit=1", token, "", 0, nil, 200)
	call(http.MethodDelete, grantTemplate, grantPath, token, "acl-delete", 2, nil, 200)
	project := call(http.MethodPost, "/api/v1/projects", "/api/v1/projects", token, "project", 0, schema{"name": "OpenAPI fixture"}, 201)
	check(http.MethodPost, "/api/v1/projects", "requestBody", schema{"name": "Hidden", "idempotency_key": "incorrect"}, false)
	requestJSON(t, server, http.MethodPost, "/api/v1/projects", token, "bad-project", 0, schema{"name": "Hidden", "idempotency_key": "incorrect"}, 400)
	projectID := project["project_id"].(string)
	projectPath := "/api/v1/projects/" + projectID
	revision := project["project_revision_manifest_id"].(string)
	identity := platform.IdentityHint{Kind: "platform_manifest", Issuer: "runisle", ProofRef: revision,
		Fingerprint: "sha256:" + object([]byte(revision)).SHA256}
	call(http.MethodPost, "/api/v1/projects/{id}/identities", projectPath+"/identities", token, "identity", 1,
		schema{"identity": identity}, 201)
	call(http.MethodGet, "/api/v1/projects/{id}", projectPath, token, "", 0, nil, 200)
	call(http.MethodGet, "/api/v1/projects", "/api/v1/projects?limit=1", token, "", 0, nil, 200)
	call(http.MethodGet, "/api/v1/projects/{id}/environment-bindings", projectPath+"/environment-bindings?scope=%7B%22kind%22%3A%22project%22%7D", token, "", 0, nil, 200)
	call(http.MethodPost, "/api/v1/repositories/probe", "/api/v1/repositories/probe", token, "", 0,
		schema{"repository_url": "https://github.com/example/openapi-fixture", "check_remote": false}, 200)

	content := []byte("OpenAPI chunk fixture\n")
	upload := call(http.MethodPost, "/api/v1/uploads", "/api/v1/uploads", token, "upload", 0,
		schema{"project_id": projectID, "chunks": []platform.ObjectRef{object(content)}}, 201)
	chunk := "/api/v1/uploads/" + upload["upload_id"].(string) + "/chunks/"
	rawRequest(t, server, http.MethodPut, chunk+"0", token, content, 204).Body.Close()
	requestJSON(t, server, http.MethodPut, chunk+"-1", token, "", 0, nil, 400)
	workspace := call(http.MethodPost, "/api/v1/workspaces", "/api/v1/workspaces", token, "workspace", 0,
		schema{"project_id": projectID, "base_revision": project["project_revision_manifest_id"], "name": "OpenAPI workspace"}, 201)
	workspacePath := "/api/v1/workspaces/" + workspace["workspace_id"].(string)
	checkpoint := call(http.MethodPost, "/api/v1/workspaces/{id}/checkpoints", workspacePath+"/checkpoints", token, "checkpoint", 1,
		schema{"target_durability": "host_local"}, 201)
	call(http.MethodPost, "/api/v1/workspaces/{id}/restore", workspacePath+"/restore", token, "restore", int(checkpoint["workspace_version"].(float64)),
		schema{"checkpoint_id": checkpoint["checkpoint_id"], "mode": "new_workspace"}, 200)

	fixture := &providerFixture{sandboxes: make(map[string]string)}
	provider := httptest.NewServer(http.HandlerFunc(fixture.serve))
	t.Cleanup(provider.Close)
	if err := configureFixtureE2B(ctx, server.Service, owner.TenantID, provider.URL, "fixture-api"); err != nil {
		t.Fatal(err)
	}
	call(http.MethodGet, "/api/v1/runtime-providers", "/api/v1/runtime-providers", token, "", 0, nil, 200)
	check(http.MethodPost, "/api/v1/sandboxes", "requestBody", schema{"template_id": "template-1"}, false)
	check(http.MethodPost, "/api/v1/sandboxes", "requestBody", schema{"project_id": projectID, "template_id": "template-1", "lifecycle_policy": schema{"idle_action": "terminate"}}, false)
	check(http.MethodPost, "/api/v1/sandboxes", "requestBody", schema{"project_id": projectID, "template_id": "template-1",
		"lifecycle_policy": schema{"idle_action": "pause", "idle_timeout_seconds": 30, "max_runtime_seconds": 120}}, true)
	operation := call(http.MethodPost, "/api/v1/sandboxes", "/api/v1/sandboxes", token, "sandbox", 0,
		schema{"project_id": projectID, "template_id": "template-1"}, 202)
	call(http.MethodGet, "/api/v1/operations/{id}", "/api/v1/operations/"+operation["operation_id"].(string), token, "", 0, nil, 200)
	call(http.MethodGet, "/api/v1/sandboxes/{id}/readiness", "/api/v1/sandboxes/"+operation["resource_id"].(string)+"/readiness", token, "", 0, nil, 200)
}

func openAPIRegistry(t *testing.T) *contracts.Registry {
	t.Helper()
	registry, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func openAPIParameter(t *testing.T, operation schema, name, location string) schema {
	t.Helper()
	for _, value := range operation["parameters"].([]schema) {
		if value["name"] == name && value["in"] == location {
			return value
		}
	}
	t.Fatalf("%s: missing %s parameter %s", operation["operationId"], location, name)
	return nil
}
