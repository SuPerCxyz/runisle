package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func applicationTestKey(t *testing.T) (string, ed25519.PrivateKey) {
	t.Helper()
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(pub), private
}

func TestPostgresApplicationIssuer(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	actor, token, err := server.Bootstrap(ctx, platform.NewID("apps"), "Registry", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := server.Bootstrap(ctx, platform.NewID("other"), "Another registry", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := server.CreateUser(ctx, platform.Command{Actor: actor, RequestID: "user", Key: "reader"}, "Viewer", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	_, reader, err := server.IssueKey(ctx, platform.Command{Actor: actor, RequestID: "key", Key: "reader"}, viewer.ID, "Viewer", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mcp := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	legacy := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.LegacyProtocol)
	const issuers = "/api/v1/application-issuers"
	const projects = "/api/v1/projects"
	const targets = "/api/v1/test-targets"
	const namespace = "synthetic-app-registry"
	const app = "synthetic-app-41"
	pub, priv := applicationTestKey(t)
	otherPub, otherPriv := applicationTestKey(t)
	registry := func(namespace, key string) schema {
		return schema{"namespace": namespace, "public_key": key, "expires_at": time.Now().Add(2 * time.Hour).UTC()}
	}
	key := registry(namespace, pub)
	for _, first := range []byte{0, 1} {
		invalid := make([]byte, ed25519.PublicKeySize)
		invalid[0] = first
		requestJSON(t, server, "POST", issuers, token, platform.NewID("weak"), 0, registry(namespace, base64.RawURLEncoding.EncodeToString(invalid)), 400)
	}
	requestJSON(t, server, "GET", issuers, reader, "", 0, nil, 403)
	requestJSON(t, server, "POST", issuers, reader, "forbidden", 0, key, 403)
	issuer := requestJSON(t, server, "POST", issuers, token, "register", 0, key, 201)
	id := issuer["issuer_id"].(string)
	requestJSON(t, server, "POST", issuers, token, "collision", 0, registry(namespace, otherPub), 409)
	requestJSON(t, server, "POST", issuers, token, "key-reuse", 0, registry("other", pub), 409)
	requestJSON(t, server, "POST", issuers, token, "reserved", 0, registry("runisle", otherPub), 400)
	second := requestJSON(t, server, "POST", issuers, token, "other", 0, registry("other-registry", otherPub), 201)
	requestJSON(t, server, "POST", issuers, outside, "same", 0, key, 201)
	if listed := requestJSON(t, server, "GET", issuers+"?limit=1", token, "", 0, nil, 200); len(listed["items"].([]any)) != 1 || listed["next_cursor"] == nil {
		t.Fatal("issuer pagination")
	}
	project := func(name string) schema {
		return requestJSON(t, server, "POST", projects, token, name, 0, schema{"name": name, "project_kind": "target_only"}, 201)
	}
	one, two := project("One"), project("Two")
	pid, pid2 := one["project_id"].(string), two["project_id"].(string)
	root := projects + "/" + pid
	targetSpec := schema{"kind": "external_url", "base_url": "https://old.example.invalid/test", "allowed_origins": []string{"https://old.example.invalid"}, "network_policy_id": "test-egress", "ownership_proof_ref": "unverified", "credential_secret_refs": []string{}}
	target := func(project string) schema {
		return requestJSON(t, server, "POST", targets, token, "target-"+project, 0, schema{"project_id": project, "name": "Target", "spec": targetSpec}, 201)
	}
	t1, t2 := target(pid), target(pid2)
	if t1["target_id"] == t2["target_id"] || t1["verification_state"] != "unverified" {
		t.Fatal("URL authorized two targets")
	}
	current := func(project string) int {
		return int(requestJSON(t, server, "GET", projects+"/"+project, token, "", 0, nil, 200)["version"].(float64))
	}
	statement := func(project string) platform.ApplicationStatement {
		return platform.ApplicationStatement{Audience: "runisle.project-identity/v1", Purpose: "bind_external_application", Tenant: actor.TenantID, User: actor.UserID, Project: project, Version: current(project), Namespace: namespace, Issuer: id, App: app, Nonce: platform.NewID("nonce"), Issued: time.Now().Unix(), BindBefore: time.Now().Unix() + 120, Expires: time.Now().Unix() + 1800}
	}
	submit := func(v platform.ApplicationStatement, priv ed25519.PrivateKey, request string, status int) (platform.IdentityHint, platform.ApplicationAttestation) {
		t.Helper()
		in := platform.ApplicationAttestation{Statement: v, Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, v.SigningPayload()))}
		res := requestJSON(t, server, "POST", projects+"/"+v.Project+"/application-proofs", token, request, v.Version, in, status)
		raw, _ := json.Marshal(res)
		if strings.Contains(string(raw), in.Signature) || strings.Contains(string(raw), app) || strings.Contains(string(raw), v.Nonce) {
			t.Fatal("statement returned")
		}
		var parsed platform.ApplicationProof
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatal("invalid proof")
		}
		return parsed.Identity, in
	}
	for _, change := range []func(*platform.ApplicationStatement){
		func(a *platform.ApplicationStatement) { a.Purpose = "repository_push" },
		func(a *platform.ApplicationStatement) { a.Audience = "other" },
		func(a *platform.ApplicationStatement) { a.Tenant = "someone" },
		func(a *platform.ApplicationStatement) { a.User = viewer.ID },
		func(a *platform.ApplicationStatement) { a.Namespace = "other-registry" },
		func(a *platform.ApplicationStatement) { a.BindBefore = time.Now().Unix() - 1 },
		func(a *platform.ApplicationStatement) { a.Issued = time.Now().Unix() + 60 },
		func(a *platform.ApplicationStatement) { a.Expires = time.Now().Unix() + 10000 },
		func(a *platform.ApplicationStatement) { a.App = "https://old.example.invalid" },
	} {
		v := statement(pid)
		change(&v)
		submit(v, priv, platform.NewID("invalid"), 409)
	}
	submit(statement(pid), otherPriv, "forged", 409)
	a := statement(pid)
	hint, in := submit(a, priv, "statement", 201)
	again, _ := submit(a, priv, "statement", 201)
	if again != hint {
		t.Fatal("lost proof receipt")
	}
	submit(a, priv, "replay", 409)
	requestJSON(t, server, "POST", root+"/application-proofs", outside, "foreign", a.Version, in, 409)
	requestJSON(t, server, "POST", projects+"/"+pid2+"/application-proofs", token, "different-project", a.Version, in, 409)
	resolve := func(token string, h platform.IdentityHint, project, expected string, n int) {
		t.Helper()
		res := requestJSON(t, server, "POST", projects+"/resolve", token, "", 0, schema{"hints": platform.ResolveHints{ExplicitProjectID: project, IdentityHints: []platform.IdentityHint{h}}}, 200)
		if res["status"] != expected || len(res["candidates"].([]any)) != n || project != "" && expected == "matched" && res["selected_project_id"] != project {
			t.Fatalf("wanted %s (%d), got %v (%d)", expected, n, res["status"], len(res["candidates"].([]any)))
		}
	}
	resolve(token, hint, "", "unknown", 0)
	bind := func(h platform.IdentityHint, pid, key string, version, status int) schema {
		return requestJSON(t, server, "POST", projects+"/"+pid+"/identities", token, key, version, schema{"identity": h}, status)
	}
	bind(hint, pid2, "wrong-project", a.Version, 409)
	wrong := hint
	wrong.Fingerprint = "sha256:" + strings.Repeat("a", 64)
	bind(wrong, pid, "wrong-fingerprint", a.Version, 409)
	arguments := schema{"identity": hint, "project_id": pid, "expected_version": a.Version, "idempotency_key": "bind"}
	first := callMCP(t, ctx, mcp, "project_identity_bind", arguments, "ok", "")
	if bind(hint, pid, "bind", a.Version, 201)["identity_id"] != first["identity_id"] {
		t.Fatal("cross-protocol receipt")
	}
	resolve(token, hint, "", "matched", 1)
	resolve(outside, hint, "", "unknown", 0)
	resolve(reader, hint, "", "unknown", 0)
	requestJSON(t, server, "PATCH", targets+"/"+t1["target_id"].(string), token, "update-target", 1, schema{"project_id": pid, "spec": schema{"kind": "external_url", "base_url": "https://new.example.invalid", "allowed_origins": []string{"https://new.example.invalid"}, "network_policy_id": "test-egress", "ownership_proof_ref": hint.ProofRef, "credential_secret_refs": []string{}}}, 200)
	if endpoint := requestJSON(t, server, "GET", targets+"/"+t1["target_id"].(string)+"?project_id="+pid, token, "", 0, nil, 200); endpoint["verification_state"] != "unverified" {
		t.Fatal("identity approved a network target")
	}
	got := callMCP(t, ctx, legacy, "project_resolve", schema{"hints": platform.ResolveHints{IdentityHints: []platform.IdentityHint{hint}}}, "ok", "")
	if got["selected_project_id"] != pid {
		t.Fatal("URL change lost project")
	}
	sessionRequest := schema{"hints": platform.ResolveHints{IdentityHints: []platform.IdentityHint{hint}}, "resume_mode": "new_from_saved_revision", "baseline": schema{"empty_project_manifest_id": one["project_revision_manifest_id"]}, "idempotency_key": "app-session"}
	session := callMCP(t, ctx, mcp, "session_open", sessionRequest, "needs_selection", "")
	if session["sandbox_id"] != nil || session["resolution"].(map[string]any)["selected_project_id"] != pid {
		t.Fatal("missing project or automatic execution")
	}
	other := statement(pid2)
	other.Namespace = "other-registry"
	other.Issuer = second["issuer_id"].(string)
	distinct, _ := submit(other, otherPriv, "other-proof", 201)
	bind(distinct, pid2, "other-bind", other.Version, 201)
	resolve(token, hint, "", "matched", 1)
	resolve(token, distinct, "", "matched", 1)
	cross := hint
	cross.Issuer = "other-registry"
	resolve(token, cross, "", "unknown", 0)
	stale := statement(pid2)
	pending, _ := submit(stale, priv, "pending", 201)
	requestJSON(t, server, "PATCH", projects+"/"+pid2, token, "rename", stale.Version, schema{"name": "Revised project"}, 200)
	bind(pending, pid2, "outdated", stale.Version, 409)
	fresh := statement(pid2)
	shared, _ := submit(fresh, priv, "shared", 201)
	bind(shared, pid2, "bind-second", fresh.Version, 201)
	resolve(token, hint, "", "ambiguous", 2)
	resolve(token, hint, pid2, "matched", 1)
	requestJSON(t, server, "DELETE", root+"/identities/"+first["identity_id"].(string), token, "revoke", current(pid), nil, 200)
	submit(a, priv, "statement", 409)
	callMCP(t, ctx, mcp, "project_identity_bind", arguments, "error", "IDENTITY_UNVERIFIED")
	callMCP(t, ctx, mcp, "session_open", sessionRequest, "error", "IDENTITY_UNVERIFIED")
	resolve(token, hint, "", "unknown", 0)
	resolve(token, shared, "", "matched", 1)
	rebound := statement(pid)
	again, _ = submit(rebound, priv, "again", 201)
	bind(again, pid, "rebind", rebound.Version, 201)
	resolve(token, again, "", "ambiguous", 2)
	// A signed identity is part of the authorized deletion inventory.
	// Revocation changes that inventory and requires a fresh decision.
	retained := project("Retained")["project_id"].(string)
	retention := projects + "/" + retained
	v := statement(retained)
	toRevoke, _ := submit(v, priv, "retained-proof", 201)
	bind(toRevoke, retained, "retained-bind", v.Version, 201)
	stop := runFixtureWorker(ctx, server.Service)
	defer func() { stop() }()
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "POST", retention+"/archive", token, "archive-retained", current(retained), nil, 202))
	v0 := current(retained)
	preview := func() schema { return requestJSON(t, server, "GET", retention+"/deletion", token, "", 0, nil, 200) }
	before := preview()
	requestJSON(t, server, "POST", retention+"/deletion-grants", token, "approved", v0, schema{"request_digest": before["request_digest"]}, 201)
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", retention, token, "retained-delete", v0, nil, 202))
	requestJSON(t, server, "DELETE", issuers+"/"+id, token, "stale-revoke", 2, nil, 409)
	requestJSON(t, server, "DELETE", issuers+"/"+id, token, "retire", 1, nil, 200)
	if tag, err := db.Exec(ctx, `UPDATE project_retention_actions SET scheduled_at=now()-interval '1 second'-retention_days*interval '24 hours',
		purge_after=now()-interval '1 second' WHERE tenant_id=$1 AND project_id=$2 AND outcome='scheduled'`, actor.TenantID, retained); err != nil || tag.RowsAffected() != 1 {
		t.Fatal("retention fixture failed")
	}
	// RunWorker sweeps once a minute. Restart to exercise its initial sweep.
	stop()
	stop = runFixtureWorker(ctx, server.Service)
	until := time.Now().Add(7 * time.Second)
	for preview()["outcome"] != "blocked" {
		if time.Now().After(until) {
			t.Fatal("destructive stale deletion was not blocked")
		}
		time.Sleep(40 * time.Millisecond)
	}
	requestJSON(t, server, "POST", retention+"/restore", token, "wrong-version", v0+1, nil, 409)
	requestJSON(t, server, "POST", retention+"/restore", token, "recover", v0+2, nil, 200)
	live := requestJSON(t, server, "POST", retention+"/restore", token, "activate", v0+3, nil, 200)
	matched := false
	for _, raw := range live["identities"].([]any) {
		item := raw.(map[string]any)
		if item["kind"] == "external_application" && item["verification"].(map[string]any)["state"] == "revoked" {
			matched = true
		}
	}
	if !matched {
		t.Fatal("restoring project did not preserve issuer revocation")
	}
	resolve(token, toRevoke, "", "unknown", 0)
	resolve(token, again, "", "unknown", 0)
	resolve(token, shared, "", "unknown", 0)
	resolve(token, distinct, "", "matched", 1)
	submit(rebound, priv, "again", 409)
	newPub, newPriv := applicationTestKey(t)
	nextKey := registry(namespace, newPub)
	requestJSON(t, server, "POST", issuers+"/"+id+"/replace", token, "stale", 1, nextKey, 409)
	next := requestJSON(t, server, "POST", issuers+"/"+id+"/replace", token, "replace", 2, nextKey, 201)
	old := statement(pid)
	submit(old, priv, "old-key", 409)
	prior := id
	id = next["issuer_id"].(string)
	requestJSON(t, server, "POST", issuers+"/"+prior+"/replace", token, "replacement-replay", 2, nextKey, 409)
	renewed := statement(pid)
	submit(renewed, priv, "old-signature", 409)
	accepted, final := submit(renewed, newPriv, "renewed", 201)
	bind(accepted, pid, "renewed-bind", renewed.Version, 201)
	resolve(token, accepted, "", "matched", 1)
	var leaked bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (
 SELECT 1 FROM idempotency_keys WHERE tenant_id=$1 AND (position($2 in response::text)>0 OR position($3 in response::text)>0 OR position($4 in response::text)>0)
 UNION ALL SELECT 1 FROM audit_logs l WHERE tenant_id=$1 AND (position($2 in to_jsonb(l)::text)>0 OR position($3 in to_jsonb(l)::text)>0 OR position($4 in to_jsonb(l)::text)>0)
 UNION ALL SELECT 1 FROM repository_pushes WHERE tenant_id=$1
 UNION ALL SELECT 1 FROM repository_push_approvals WHERE tenant_id=$1
 UNION ALL SELECT 1 FROM runtime_sandboxes WHERE tenant_id=$1)`, actor.TenantID, final.Signature, renewed.App, renewed.Nonce).Scan(&leaked); err != nil || leaked {
		t.Fatalf("sensitive data or unintended side effect: %v", err)
	}
	if _, err := db.Exec(ctx, `UPDATE application_issuers SET expires_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id); err != nil {
		t.Fatal(err)
	}
	resolve(token, accepted, "", "unknown", 0)
}
