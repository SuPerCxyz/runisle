package httpapi

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresManifestIdentityRevocation(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for manifest identity verification")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	_, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Manifest identity", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Another tenant", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	create := func(key string) map[string]any {
		return requestJSON(t, server, "POST", "/api/v1/projects", token, key, 0, map[string]any{"name": "Same name and empty contents"}, 201)
	}
	first, second := create("manifest-a"), create("manifest-b")
	projectID := first["project_id"].(string)
	if projectID == second["project_id"] || first["project_revision_manifest_id"] == second["project_revision_manifest_id"] {
		t.Fatal("projects with the same name and content were merged")
	}
	identity := first["identities"].([]any)[0].(map[string]any)
	verified := identity["verification"].(map[string]any)
	hint := platform.IdentityHint{Kind: "platform_manifest", Issuer: "runisle", ProofRef: verified["proof_ref"].(string),
		Fingerprint: identity["credential_free_fingerprint"].(string)}
	resolve := func(auth string, evidence platform.IdentityHint, expected string) {
		t.Helper()
		result := requestJSON(t, server, "POST", "/api/v1/projects/resolve", auth, "", 0,
			map[string]any{"hints": platform.ResolveHints{IdentityHints: []platform.IdentityHint{evidence}}}, 200)
		selected := result["selected_project_id"]
		if result["status"] != expected || expected == "matched" && selected != projectID || expected != "matched" && selected != nil {
			t.Fatalf("identity resolution returned %v, expected %s", result, expected)
		}
	}
	resolve(token, hint, "matched")
	resolve(outsider, hint, "unknown")
	wrong := hint
	wrong.Fingerprint = "sha256:" + strings.Repeat("0", 64)
	resolve(token, wrong, "unknown")
	unregistered := hint
	unregistered.ProofRef = "unregistered-manifest"
	unregistered.Fingerprint = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(unregistered.ProofRef)))
	resolve(token, unregistered, "unknown")
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	matched := callMCP(t, ctx, client, "project_resolve", map[string]any{"hints": platform.ResolveHints{IdentityHints: []platform.IdentityHint{hint}}}, "ok", "")
	if matched["status"] != "matched" || matched["selected_project_id"] != projectID {
		t.Fatalf("MCP did not resolve the registered manifest identity: %v", matched)
	}
	path := "/api/v1/projects/" + projectID + "/identities/" + identity["identity_id"].(string)
	requestJSON(t, server, "DELETE", path, outsider, "foreign-revocation", 1, nil, 404)
	requestJSON(t, server, "DELETE", path, token, "revoke-manifest", 2, nil, 409)
	revoked := requestJSON(t, server, "DELETE", path, token, "revoke-manifest-current", 1, nil, 200)
	if revoked["project_revision_manifest_id"] != first["project_revision_manifest_id"] ||
		revoked["identities"].([]any)[0].(map[string]any)["verification"].(map[string]any)["state"] != "revoked" {
		t.Fatalf("revocation changed the project baseline or failed to persist: %v", revoked)
	}
	resolve(token, hint, "unknown")
	requestJSON(t, server, "GET", "/api/v1/projects/"+projectID, token, "", 0, nil, 200)
}

func TestPostgresProjectIdentityBindProofs(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh for identity binding verification")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Binding suite", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Outside identity scope", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := server.CreateUser(ctx, platform.Command{Actor: owner, RequestID: "viewer-req", Key: "identity-viewer"}, "Reader", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	_, viewerToken, err := server.IssueKey(ctx, platform.Command{Actor: owner, RequestID: "viewer-key-req", Key: "identity-viewer-key"},
		viewer.ID, "Read-only test", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "identity-project", 0,
		map[string]any{"name": "Stable test project", "project_kind": "target_only"}, 201)
	projectID, base := project["project_id"].(string), project["project_revision_manifest_id"].(string)
	root := "/api/v1/projects/" + projectID
	bindPath := root + "/identities"
	ws := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "identity-source", 0,
		map[string]any{"project_id": projectID, "base_revision": base, "name": "Suite confirmation"}, 201)
	workspace := "/api/v1/workspaces/" + ws["workspace_id"].(string)
	data := []byte(`{"suite_id":"file-declared-suite","suite_revision_id":"file-declared-revision"}` + "\n")
	ref := object(data)
	upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "identity-object", 0,
		map[string]any{"project_id": projectID, "chunks": []platform.ObjectRef{ref}}, 201)
	rawRequest(t, server, "PUT", "/api/v1/uploads/"+upload["upload_id"].(string)+"/chunks/0", token, data, 204).Body.Close()
	lease := requestJSON(t, server, "POST", workspace+"/lease", token, "identity-lease", 0, map[string]int{"ttl_seconds": 60}, 200)
	fence := platform.WriteFence{LeaseID: lease["lease_id"].(string), Epoch: int64(lease["fencing_epoch"].(float64))}
	edit := requestJSON(t, server, "PATCH", workspace+"/files", token, "identity-write", 0, platform.WorkspaceEdit{WriteFence: fence, ExpectedGeneration: 0,
		Changes: []platform.FileChange{{Path: "suite.json", File: &platform.File{SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}}}}, 200)
	checkpoint := requestJSON(t, server, "POST", workspace+"/checkpoints", token, "identity-checkpoint", int(edit["version"].(float64)),
		map[string]any{"target_durability": "host_local", "writer": fence}, 201)
	imported := requestJSON(t, server, "POST", root+"/import", token, "identity-suite", 1, map[string]any{
		"source_type": "workspace_checkpoint", "project_kind": "target_only", "checkpoint_id": checkpoint["checkpoint_id"],
		"suite_registration": map[string]any{"name": "Identity suite"},
	}, 201)
	observed := callMCP(t, ctx, client, "operation_get", map[string]any{"operation_id": imported["operation_id"]}, "ok", "")
	resources := observed["result_source_import"].(map[string]any)
	revision := resources["project_revision_manifest_id"].(string)
	newHint := func(kind, proof, key string) platform.IdentityHint {
		return platform.IdentityHint{Kind: kind, Issuer: "runisle", ProofRef: proof,
			Fingerprint: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(key)))}
	}
	manifest := newHint("platform_manifest", revision, revision)
	suite := newHint("test_suite", resources["test_suite_revision_id"].(string), resources["test_suite_id"].(string))
	resolve := func(auth string, hint platform.IdentityHint, expected string) {
		t.Helper()
		result := requestJSON(t, server, "POST", "/api/v1/projects/resolve", auth, "", 0,
			map[string]any{"hints": platform.ResolveHints{IdentityHints: []platform.IdentityHint{hint}}}, 200)
		if result["status"] != expected || expected == "matched" && result["selected_project_id"] != projectID ||
			expected == "unknown" && len(result["candidates"].([]any)) != 0 {
			t.Fatalf("project resolution for %s returned %v, wanted %s", hint.Kind, result, expected)
		}
	}
	bind := func(auth, key string, version, status int, hint platform.IdentityHint) map[string]any {
		t.Helper()
		return requestJSON(t, server, "POST", bindPath, auth, key, version, map[string]any{"identity": hint}, status)
	}
	resolve(token, manifest, "unknown")
	resolve(token, suite, "unknown")
	fileDeclared := newHint("test_suite", "file-declared-revision", "file-declared-suite")
	resolve(token, fileDeclared, "unknown")
	bind(token, "file-declared", 2, 404, fileDeclared)
	failedOpen := callMCP(t, ctx, client, "session_open", map[string]any{
		"hints": platform.ResolveHints{IdentityHints: []platform.IdentityHint{fileDeclared}}, "resume_mode": "new_from_saved_revision",
		"baseline": map[string]any{"test_suite_revision_id": fileDeclared.ProofRef}, "idempotency_key": "open-file-declared-suite",
	}, "needs_selection", "")
	if failedOpen["resolution"].(map[string]any)["selected_project_id"] != nil || failedOpen["operation_id"] != nil ||
		failedOpen["sandbox_id"] != nil || len(failedOpen["workspace_ids"].([]any)) != 0 {
		t.Fatalf("the uploaded suite declaration opened a project or scheduled a run: %v", failedOpen)
	}
	bind(outsider, "foreign-bind", 2, 404, manifest)
	bind(viewerToken, "viewer-bind", 2, 404, manifest)
	bind(token, "stale-bind", 1, 409, manifest)
	wrong := manifest
	wrong.Fingerprint = suite.Fingerprint
	if p := bind(token, "false-fingerprint", 2, 409, wrong); p["code"] != "IDENTITY_UNVERIFIED" {
		t.Fatalf("a wrong manifest fingerprint was not rejected: %v", p)
	}
	for _, kind := range []string{"external_application", "local_connector"} {
		forged := newHint(kind, revision, revision)
		if p := bind(token, "forged-"+kind, 2, 422, forged); p["code"] != "UNSUPPORTED_CAPABILITY" {
			t.Fatalf("an unsupported issuer namespace was treated as trusted: %v", p)
		}
	}
	boundManifest := bind(token, "bind-manifest", 2, 201, manifest)
	boundSuite := callMCP(t, ctx, client, "project_identity_bind", map[string]any{"project_id": projectID, "expected_version": 3,
		"idempotency_key": "bind-suite", "identity": suite}, "ok", "")
	if boundSuite["kind"] != "test_suite" || boundSuite["credential_free_fingerprint"] != suite.Fingerprint ||
		boundSuite["verification"].(map[string]any)["proof_ref"] != suite.ProofRef {
		t.Fatalf("the registered suite proof was not recorded: %v", boundSuite)
	}
	if replay := bind(token, "bind-suite", 3, 201, suite); replay["identity_id"] != boundSuite["identity_id"] {
		t.Fatal("cross-transport replay did not return the recorded identity")
	}
	if duplicate := bind(token, "same-proof", 4, 201, suite); duplicate["identity_id"] != boundSuite["identity_id"] {
		t.Fatal("another request created a duplicate identity")
	}
	resolve(token, manifest, "matched")
	resolve(token, suite, "matched")
	resolve(outsider, suite, "unknown")
	current := requestJSON(t, server, "GET", root, token, "", 0, nil, 200)
	if current["version"] != float64(4) || len(current["identities"].([]any)) != 3 {
		t.Fatalf("identity binding did not preserve project CAS or record uniqueness: %v", current)
	}
	opened := callMCP(t, ctx, client, "session_open", map[string]any{
		"hints": platform.ResolveHints{IdentityHints: []platform.IdentityHint{suite}}, "resume_mode": "new_from_saved_revision",
		"baseline": map[string]any{"test_suite_revision_id": suite.ProofRef}, "idempotency_key": "resume-bound-suite",
	}, "needs_selection", "")
	if opened["resolution"].(map[string]any)["selected_project_id"] != projectID || len(opened["workspace_ids"].([]any)) != 1 {
		t.Fatalf("an authorized suite did not reopen its own project: %v", opened)
	}
	restored := requestJSON(t, server, "GET", "/api/v1/workspaces/"+opened["workspace_ids"].([]any)[0].(string), token, "", 0, nil, 200)
	if restored["base_revision"] != revision {
		t.Fatalf("the reopened suite did not restore its registered revision: %v", restored)
	}
	requestJSON(t, server, "DELETE", bindPath+"/"+boundManifest["identity_id"].(string), token, "revoke-bound-manifest", 4, nil, 200)
	resolve(token, manifest, "unknown")
	if p := bind(token, "replay-revoked-proof", 5, 409, manifest); p["code"] != "IDENTITY_REVOKED" {
		t.Fatalf("binding reactivated a revoked proof: %v", p)
	}
	published := requestJSON(t, server, "POST", root+"/sync", token, "fresh-manifest", 5, platform.SyncSource{SourceType: "directory",
		Name: "New version", MountPath: "new", BaseRevisionID: &revision, Changes: []platform.FileChange{{Path: "marker", File: &platform.File{
			SHA256: ref.SHA256, Size: ref.Size, Mode: 0644}}}}, 201)
	updated := published["project_revision_manifest_id"].(string)
	newProof := newHint("platform_manifest", updated, updated)
	rebound := bind(token, "bind-new-proof", 6, 201, newProof)
	if rebound["identity_id"] == boundManifest["identity_id"] {
		t.Fatal("the rebind reused the revoked identity ID")
	}
	resolve(token, newProof, "matched")
	resolve(token, manifest, "unknown")
}
