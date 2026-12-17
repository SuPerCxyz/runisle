//go:build linux

package httpapi

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"runisle/internal/connector"
	"runisle/internal/guestarchive"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type meteredSessionGuest struct {
	*sessionRuntimeFixture
	received []int64
}

func (g *meteredSessionGuest) ImportWorkspace(ctx context.Context, ref runtime.Ref, r guestarchive.Receipt, in io.Reader) (guestarchive.Receipt, error) {
	got, err := g.sessionRuntimeFixture.ImportWorkspace(ctx, ref, r, in)
	if err == nil {
		g.mu.Lock()
		g.received = append(g.received, got.Size)
		g.mu.Unlock()
	}
	return got, err
}

func TestPostgresRegisteredConnectorSessions(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 47*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, apiKey, err := server.Bootstrap(ctx, platform.NewID("local"), "Local", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := server.Bootstrap(ctx, platform.NewID("outside"), "Outside", "Another")
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	guest := &meteredSessionGuest{sessionRuntimeFixture: &sessionRuntimeFixture{&taskGuestFixture{
		instances: map[string]runtime.Instance{}, roots: map[string]*os.Root{}, staging: t.TempDir()}}}
	defer func() {
		guest.mu.Lock()
		defer guest.mu.Unlock()
		for _, r := range guest.roots {
			r.Close()
		}
	}()
	const template = "connector-template"
	const instance = "connector-instance"
	digest := "sha256:" + strings.Repeat("a", 64)
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: instance, TemplateRevisionID: template, BuildRef: digest, BuildMarkerSHA256: strings.Repeat("c", 64), Provider: guest,
		CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: digest, RootFSDigest: digest, GuestAgentDigest: "sha256:" + taskGuestDigest, FirecrackerVersion: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	post := func(path, key string, input any, status int) map[string]any {
		t.Helper()
		return requestJSON(t, server, "POST", "/api/v1"+path, apiKey, key, 0, input, status)
	}
	get := func(path string) map[string]any {
		t.Helper()
		return requestJSON(t, server, "GET", "/api/v1"+path, apiKey, "", 0, nil, 200)
	}
	pid := post("/projects", "directory", map[string]any{"name": "Local", "project_kind": "directory"}, 201)["project_id"].(string)
	root := "/projects/" + pid
	local := connector.LocalAccess{AuthorizedRoot: t.TempDir(), State: t.TempDir()}
	local.Root = filepath.Join(local.AuthorizedRoot, "initial")
	if os.Mkdir(local.Root, 0700) != nil || os.Chmod(local.State, 0700) != nil {
		t.Fatal("directory preparation failed")
	}
	write := func(path, body string) {
		t.Helper()
		if os.WriteFile(filepath.Join(local.Root, path), []byte(body), 0600) != nil {
			t.Fatal("fixture write failed")
		}
	}
	write("marker", "saved")
	write("retained", "retain")
	c, err := connector.NewClient(server.URL, apiKey)
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.SyncDirectory(ctx, connector.DirectorySync{Root: local.Root, ProjectID: pid})
	if err != nil || first.UploadedBytes != 11 {
		t.Fatalf("first sync: %v", err)
	}
	wrong := local
	wrong.State = t.TempDir()
	if os.Chmod(wrong.State, 0700) != nil {
		t.Fatal("state permissions")
	}
	write("marker", "different")
	if _, err := c.RegisterLocal(ctx, wrong, pid, first.SourceID, first.ID); err == nil {
		t.Fatal("mismatched directory enrolled")
	}
	write("marker", "saved")
	b, err := c.RegisterLocal(ctx, local, pid, first.SourceID, first.ID)
	if err != nil || b.Kind != "directory" || b.Project != pid {
		t.Fatalf("registration: %v", err)
	}
	if _, err := c.RegisterLocal(ctx, local, pid, first.SourceID, first.ID); err == nil {
		t.Fatal("existing credential replaced")
	}
	checkMatch := func() {
		t.Helper()
		result, err := c.ResolveLocal(ctx, local)
		if err != nil || result.SelectedProject == nil || *result.SelectedProject != pid || len(result.Candidates) != 1 || !slices.Contains(result.Candidates[0].Evidence, "local_connector") {
			t.Fatalf("wrong connector resolution: %v", err)
		}
	}
	checkMatch()
	mcp := connectMCP(t, ctx, mcpHTTP(server, apiKey), mcpapi.ModernProtocol)
	legacy := connectMCP(t, ctx, mcpHTTP(server, apiKey), mcpapi.LegacyProtocol)
	credential, err := os.ReadFile(filepath.Join(local.State, "runisle-connector.key"))
	var stored struct {
		Token string `json:"workspace_token"`
		Seed  []byte `json:"seed"`
		Dir   string `json:"directory"`
	}
	if err != nil || json.Unmarshal(credential, &stored) != nil || stored.Token == "" || bytes.Contains(credential, []byte(local.Root)) {
		t.Fatal("unsafe credential storage")
	}
	metadata := callMCP(t, ctx, mcp, "project_get", map[string]any{"project_id": pid}, "ok", "")
	var hint map[string]any
	for _, raw := range metadata["identities"].([]any) {
		item := raw.(map[string]any)
		if item["kind"] == "local_connector" {
			hint = map[string]any{"kind": "local_connector", "issuer": item["issuer"], "credential_free_fingerprint": item["credential_free_fingerprint"], "proof_ref": b.ID}
		}
	}
	if hint == nil {
		t.Fatal("connector identity missing")
	}
	if callMCP(t, ctx, mcp, "project_resolve", map[string]any{"hints": map[string]any{"identity_hints": []any{hint}}}, "unavailable", "")["selected_project_id"] != nil {
		t.Fatal("public fingerprint gave access")
	}
	for _, id := range []string{b.ID, platform.NewID("other")} {
		callMCP(t, ctx, legacy, "project_resolve", map[string]any{"hints": map[string]string{"local_connector_id": id, "local_repository_token": stored.Token}}, "error", "LOCAL_SOURCE_UNAVAILABLE")
	}
	for _, name := range []string{"project_resolve", "session_open", "repository_probe"} {
		callMCP(t, ctx, mcp, name, map[string]any{"path": "/synthetic/client"}, "error", "LOCAL_SOURCE_UNAVAILABLE")
		callMCP(t, ctx, legacy, name, map[string]any{"hints": map[string]string{"local_path": "C:\\synthetic\\client"}}, "error", "LOCAL_SOURCE_UNAVAILABLE")
	}
	requestJSON(t, server, "POST", "/api/v1/projects/resolve", apiKey, "", 0, map[string]string{"path": "/synthetic/client"}, 422)
	for _, name := range []string{"project_resolve", "repository_probe"} {
		address := map[string]any{"repository_url": "/synthetic/client"}
		if name == "project_resolve" {
			address = map[string]any{"hints": address}
		}
		callMCP(t, ctx, mcp, name, address, "error", "LOCAL_SOURCE_UNAVAILABLE")
	}
	directory, err := hex.DecodeString(stored.Dir)
	if err != nil {
		t.Fatal("digest")
	}
	hints := platform.ResolveHints{LocalConnectorID: b.ID}
	signature, err := (platform.ConnectorAction{Purpose: "resolve", Hints: &hints}).Sign(b.ID, stored.Seed, directory, stored.Token)
	if err != nil {
		t.Fatal("sign proof")
	}
	hints.LocalRepositoryToken = signature
	if callMCP(t, ctx, mcp, "project_resolve", map[string]any{"hints": hints}, "ok", "")["selected_project_id"] != pid {
		t.Fatal("signed MCP resolution")
	}
	forged := hints
	forged.LocalConnectorID = platform.NewID("copy")
	callMCP(t, ctx, legacy, "project_resolve", map[string]any{"hints": forged}, "error", "LOCAL_SOURCE_UNAVAILABLE")
	callMCP(t, ctx, mcp, "session_open", map[string]any{"hints": hints, "idempotency_key": "reuse-resolve", "resume_mode": "new_from_saved_revision", "baseline": map[string]string{"project_revision_manifest_id": first.ID}}, "error", "LOCAL_SOURCE_UNAVAILABLE")
	requestJSON(t, server, "POST", "/api/v1/projects/resolve", other, "", 0, map[string]any{"hints": hints}, 422)
	outsider, _ := connector.NewClient(server.URL, other)
	if _, err := outsider.ResolveLocal(ctx, local); err == nil {
		t.Fatal("tenant mismatch")
	}
	seed := post("/sandboxes", "seed", map[string]any{"project_id": pid, "template_id": template}, 202)
	requireRuntimeOperation(t, server, apiKey, seed)
	sandbox := "/sandboxes/" + seed["resource_id"].(string)
	requireRuntimeOperation(t, server, apiKey, post(sandbox+"/image-probe", "probe", map[string]any{}, 202))
	destroy := func(id, key string) {
		t.Helper()
		requireRuntimeOperation(t, server, apiKey, requestJSON(t, server, "DELETE", "/api/v1/sandboxes/"+id, apiKey, key, 0, map[string]any{}, 202))
	}
	destroy(seed["resource_id"].(string), "seed-done")
	profile := post("/environment-profiles", "profile", map[string]any{"name": "Build", "spec": map[string]any{
		"selection": map[string]any{"mode": "pinned_template", "template_revision_id": template}, "runtime_instance_ids": []string{instance}, "platform": map[string]any{"os": "linux", "architecture": "amd64"},
		"tool_requirements": []any{}, "required_capabilities": []any{}, "secret_refs": []any{}, "resource_limits": map[string]int{"vcpu": 1, "memory_mb": 320},
		"package_install_policy": "allow_declared", "fallback_policy": "none", "working_directory": ".",
	}}, 201)
	callMCP(t, ctx, mcp, "project_environment_bind", map[string]any{"project_id": pid, "scope": map[string]string{"kind": "project"}, "task_kind": "build", "role": "workspace", "profile_id": profile["profile_id"], "profile_revision_id": profile["profile_revision_id"], "policy": map[string]any{"selection": "pinned_revision", "fallback": "none", "revalidate_on_dependency_change": true}, "expected_version": 0, "idempotency_key": "bind"}, "ok", "")
	opening := platform.SessionOpen{Mode: "new_from_saved_revision", Baseline: platform.SessionBaseline{ProjectRevision: first.ID},
		EnvironmentContext: json.RawMessage(`{"scope":{"kind":"project"},"task_kind":"build","role":"workspace"}`), EnvironmentRequest: json.RawMessage(`{"mode":"auto"}`)}
	open := func(key string) platform.SessionOpening {
		t.Helper()
		res, err := c.OpenLocal(ctx, local, opening, key)
		if err != nil || res.PlanID == nil || res.SandboxID == nil || res.OperationID == nil || len(res.WorkspaceIDs) != 1 || res.Resolution == nil || res.Resolution.SelectedProject == nil || *res.Resolution.SelectedProject != pid || res.EnvironmentResolution == nil || res.EnvironmentResolution.Status != "resolved" {
			t.Fatalf("open stage: %s, %v", res.Stage, err)
		}
		plan := get("/environments/plans/" + *res.PlanID)
		if plan["profile_revision_id"] != profile["profile_revision_id"] || plan["selection_origin"] != "binding" {
			t.Fatal("environment binding was not reused")
		}
		requireRuntimeOperation(t, server, apiKey, map[string]any{"operation_id": *res.OperationID})
		ready, err := c.OpenLocal(ctx, local, opening, key)
		if err != nil || ready.Stage != "ready" || ready.ID != res.ID || !ready.WorkspaceReady || !ready.ToolsReady || !ready.GuestAgentReady || !ready.ImageReady {
			t.Fatalf("session replay: %v %s", err, ready.Stage)
		}
		id := get("/sandboxes/" + *res.SandboxID)["provider_sandbox_id"].(string)
		guest.mu.Lock()
		marker, err := guest.roots[id].ReadFile("marker")
		guest.mu.Unlock()
		if err != nil || string(marker) != "saved" {
			t.Fatal("restored content mismatch")
		}
		return res
	}
	initial := open("first")
	cp := get("/workspaces/" + initial.WorkspaceIDs[0])["last_checkpoint_id"].(string)
	destroy(*initial.SandboxID, "first-done")
	renamed := filepath.Join(local.AuthorizedRoot, "renamed")
	if err := os.Rename(local.Root, renamed); err != nil {
		t.Fatal("rename failed")
	}
	local.Root = renamed
	checkMatch()
	same, err := c.SyncLocal(ctx, local, first.ID)
	if err != nil || same.UploadedBytes != 0 || !same.Unchanged || same.ID != first.ID {
		t.Fatalf("unchanged after rename: %v", err)
	}
	opening.Baseline = platform.SessionBaseline{CheckpointID: cp}
	second := open("second")
	if second.ID == initial.ID || second.WorkspaceIDs[0] == initial.WorkspaceIDs[0] {
		t.Fatal("session or single-writer workspace aliased")
	}
	destroy(*second.SandboxID, "second-done")
	guest.mu.Lock()
	received := slices.Clone(guest.received)
	guest.mu.Unlock()
	if len(received) != 2 || received[0] == 0 || received[1] == 0 {
		t.Fatal("missing independent backend materializations")
	}
	write("marker", "new")
	update, err := c.SyncLocal(ctx, local, first.ID)
	if err != nil || update.UploadedBytes != 3 || update.ChangedFiles != 1 || update.ID == first.ID {
		t.Fatalf("changed bytes: %v", err)
	}
	t.Logf("directory first=%d renamed=%d changed=%d backend=%v", first.UploadedBytes, same.UploadedBytes, update.UploadedBytes, received)
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND action='connector.register'`, owner.TenantID).Scan(&count); err != nil || count != 1 {
		t.Fatal("audit registration")
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM idempotency_keys WHERE tenant_id=$1 AND (response::text LIKE '%'||$2||'%' OR response::text LIKE '%'||$3||'%')`, owner.TenantID, stored.Token, signature).Scan(&count); err != nil || count != 0 {
		t.Fatal("credential logged in idempotency response")
	}
	latest := get(root)
	requestJSON(t, server, "DELETE", "/api/v1"+root+"/identities/"+b.Identity, apiKey, "revoke", int(latest["version"].(float64)), nil, 200)
	if _, err := c.OpenLocal(ctx, local, opening, "second"); err == nil {
		t.Fatal("revoked connector replayed a receipt")
	}
	if _, err := c.SyncLocal(ctx, local, update.ID); err == nil {
		t.Fatal("revoked connector synchronized")
	}
	callMCP(t, ctx, mcp, "project_resolve", map[string]any{"hints": hints}, "error", "LOCAL_SOURCE_UNAVAILABLE")
	if get(root)["project_revision_manifest_id"] != update.ID {
		t.Fatal("revocation deleted saved data")
	}
	local.State = t.TempDir()
	if os.Chmod(local.State, 0700) != nil {
		t.Fatal("permissions")
	}
	next, err := c.RegisterLocal(ctx, local, pid, first.SourceID, update.ID)
	if err != nil || next.ID == b.ID || next.Identity == b.Identity {
		t.Fatalf("re-registration: %v", err)
	}
	checkMatch()
	if _, err := server.RevokeKey(ctx, platform.Command{Actor: owner, RequestID: platform.NewID("req"), Key: "revoke-key"}, owner.KeyID); err != nil {
		t.Fatal(err)
	}
	_, err = c.ResolveLocal(ctx, local)
	var problem *connector.APIError
	if !errors.As(err, &problem) || problem.Status != 401 {
		t.Fatal("retired key still active")
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM project_identities WHERE tenant_id=$1 AND kind='local_connector' AND revoked_at IS NULL`, owner.TenantID).Scan(&count); err != nil || count != 0 {
		t.Fatal("key revocation retained enrollment")
	}
}
