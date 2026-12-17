package httpapi

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresSignedProjectIdentities(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	s, _ := startMCPTest(t, ctx, dsn)
	a, token, err := s.Bootstrap(ctx, platform.NewID("signed"), "Signing", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outside, err := s.Bootstrap(ctx, platform.NewID("other"), "Outside", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	cmd := func() platform.Command {
		return platform.Command{Actor: a, RequestID: platform.NewID("req"), Key: platform.NewID("issue")}
	}
	viewer, err := s.CreateUser(ctx, cmd(), "Viewer", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	_, reader, err := s.IssueKey(ctx, cmd(), viewer.ID, "Viewer", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	modern := connectMCP(t, ctx, mcpHTTP(s, token), mcpapi.ModernProtocol)
	legacy := connectMCP(t, ctx, mcpHTTP(s, token), mcpapi.LegacyProtocol)
	const projects = "/api/v1/projects"
	const name = "Same project"
	create := func(kind string) schema {
		return requestJSON(t, s, "POST", projects, token, platform.NewID("create"), 0, schema{"name": name, "project_kind": kind}, 201)
	}
	p, q := create("target_only"), create("target_only")
	pid, qid := p["project_id"].(string), q["project_id"].(string)
	empty := create("empty")["project_id"].(string)
	path := func(id string) string { return projects + "/" + id }
	get := func(id string) schema { return requestJSON(t, s, "GET", path(id), token, "", 0, nil, 200) }
	version := func(id string) int { return int(get(id)["version"].(float64)) }
	resolve := func(actor string, h schema, expected string) {
		t.Helper()
		result := requestJSON(t, s, "POST", projects+"/resolve", actor, "", 0, schema{"hints": schema{"identity_hints": []schema{h}}}, 200)
		if expected == "" {
			if result["status"] != "unknown" || result["selected_project_id"] != nil || len(result["candidates"].([]any)) != 0 {
				t.Fatal("unauthorized or retired identity resolved")
			}
		} else if result["status"] != "matched" || result["selected_project_id"] != expected || len(result["candidates"].([]any)) != 1 {
			t.Fatalf("wrong project resolution: %v", result["status"])
		}
	}
	idFor := func(id string, h schema) string {
		t.Helper()
		for _, v := range get(id)["identities"].([]any) {
			item := v.(map[string]any)
			if item["verification"].(map[string]any)["proof_ref"] == h["proof_ref"] {
				return item["identity_id"].(string)
			}
		}
		t.Fatal("missing linked identity")
		return ""
	}
	revoke := func(id, identity string) {
		t.Helper()
		requestJSON(t, s, "DELETE", path(id)+"/identities/"+identity, token, platform.NewID("revoke"), version(id), nil, 200)
	}
	const rev = "project_revision_manifest_id"
	input := schema{rev: p[rev], "expires_at": time.Now().UTC().Add(time.Hour)}
	sign := func(actor, id, key string, v, status int, in schema) schema {
		t.Helper()
		return requestJSON(t, s, "POST", path(id)+"/manifest-signatures", actor, key, v, in, status)
	}
	sign(outside, pid, "foreign", 1, 404, input)
	sign(reader, pid, "viewer", 1, 404, input)
	sign(token, qid, "wrong-project", 1, 404, input)
	sign(token, pid, "expired", 1, 400, schema{rev: p[rev], "expires_at": time.Now().UTC().Add(-time.Hour)})
	sign(token, pid, "stale", 2, 409, input)
	h := sign(token, pid, "sign", 1, 201, input)["identity"].(map[string]any)
	ref := h["proof_ref"].(string)
	if !strings.HasPrefix(ref, "mf1_") || sign(token, pid, "sign", 1, 201, input)["identity"].(map[string]any)["proof_ref"] != ref || version(pid) != 2 {
		t.Fatal("signature receipt mismatch")
	}
	sign(token, pid, "duplicate", 2, 409, input)
	resolve(token, h, pid)
	resolve(outside, h, "")
	resolve(reader, h, "")
	weak := schema{"kind": h["kind"], "credential_free_fingerprint": h["credential_free_fingerprint"], "issuer": h["issuer"], "proof_ref": ref + "A"}
	resolve(token, weak, "")
	wrong := callMCP(t, ctx, legacy, "project_resolve", schema{"hints": schema{"identity_hints": []schema{weak}, "project_name": name}}, "needs_selection", "")
	if wrong["selected_project_id"] != nil || wrong["status"] != "ambiguous" {
		t.Fatal("weak name auto-selected project")
	}
	open := func(h schema) schema {
		return schema{"hints": schema{"identity_hints": []schema{h}}, "resume_mode": "new_from_saved_revision", "baseline": schema{"empty_project_manifest_id": p[rev]}, "idempotency_key": "manifest-session"}
	}
	callMCP(t, ctx, modern, "session_open", open(weak), "error", "IDENTITY_UNVERIFIED")
	session := callMCP(t, ctx, modern, "session_open", open(h), "needs_selection", "")
	if session["sandbox_id"] != nil || session["resolution"].(map[string]any)["selected_project_id"] != pid {
		t.Fatal("unexpected signed session")
	}
	identity := idFor(pid, h)
	// Exercise actual signature verification after the database lookup; compare
	// against a different valid public key only inside the ephemeral DB.
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if tag, err := db.Exec(ctx, `UPDATE signed_manifest_bindings SET signer=$4 WHERE tenant_id=$1 AND project_id=$2 AND identity_id=$3`, a.TenantID, pid, identity, pub); err != nil || tag.RowsAffected() != 1 {
		t.Fatal("public-key test setup")
	}
	resolve(token, h, "")
	callMCP(t, ctx, modern, "session_open", open(h), "error", "IDENTITY_UNVERIFIED")
	revoke(pid, identity)
	resolve(token, h, "")
	sign(token, pid, "sign", 1, 409, input)
	replacement := sign(token, pid, "reissue", 3, 201, input)["identity"].(map[string]any)
	if replacement["proof_ref"] == ref || replacement["credential_free_fingerprint"] != h["credential_free_fingerprint"] {
		t.Fatal("reissue lost canonical identity")
	}
	resolve(token, h, "")
	resolve(token, replacement, pid)
	nextID := idFor(pid, replacement)
	revoke(pid, nextID)
	resolve(token, replacement, "")
	if get(pid)[rev] != p[rev] || version(pid) != 5 {
		t.Fatal("signing altered project contents")
	}

	const issuers = "/api/v1/suite-issuers"
	const application = "/api/v1/application-issuers"
	const namespace = "synthetic-test-registry"
	suitePublic, suitePrivate := applicationTestKey(t)
	appPublic, appPrivate := applicationTestKey(t)
	registration := func(ns, key string) schema {
		return schema{"namespace": ns, "public_key": key, "expires_at": time.Now().UTC().Add(2 * time.Hour)}
	}
	requestJSON(t, s, "GET", issuers, reader, "", 0, nil, 403)
	requestJSON(t, s, "POST", issuers, reader, "forbidden", 0, registration(namespace, suitePublic), 403)
	reg := requestJSON(t, s, "POST", issuers, token, "register", 0, registration(namespace, suitePublic), 201)
	issuer := reg["issuer_id"].(string)
	app := requestJSON(t, s, "POST", application, token, "register", 0, registration("synthetic-app", appPublic), 201)
	requestJSON(t, s, "POST", application, token, "copy", 0, registration("copy", suitePublic), 409)
	requestJSON(t, s, "DELETE", application+"/"+issuer, token, "cross", 1, nil, 404)
	if rows := requestJSON(t, s, "GET", issuers, token, "", 0, nil, 200)["items"].([]any); len(rows) != 1 || rows[0].(map[string]any)["issuer_id"] != issuer {
		t.Fatal("issuer list mixed purposes")
	}
	statement := func(id string) platform.ApplicationStatement {
		now := time.Now().Unix()
		return platform.ApplicationStatement{Audience: "runisle.project-identity/v1", Purpose: "bind_test_suite", Tenant: a.TenantID, User: a.UserID, Project: id, Version: version(id), Namespace: namespace, Issuer: issuer, Suite: "synthetic-suite-1", Nonce: platform.NewID("nonce"), Issued: now, BindBefore: now + 120, Expires: now + 3600}
	}
	present := func(v platform.ApplicationStatement, private ed25519.PrivateKey, expected int) schema {
		t.Helper()
		in := platform.ApplicationAttestation{Statement: v, Signature: base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, v.SigningPayload()))}
		value := requestJSON(t, s, "POST", path(v.Project)+"/suite-proofs", token, platform.NewID("proof"), v.Version, in, expected)
		if expected != 201 {
			return nil
		}
		return value["identity"].(map[string]any)
	}
	bind := func(h schema, id, key string, ver, status int) schema {
		t.Helper()
		return requestJSON(t, s, "POST", path(id)+"/identities", token, key, ver, schema{"identity": h}, status)
	}
	present(statement(empty), suitePrivate, 404)
	cross := statement(pid)
	cross.Issuer = app["issuer_id"].(string)
	cross.Namespace = "synthetic-app"
	present(cross, appPrivate, 409)
	cross = statement(pid)
	cross.App, cross.Suite, cross.Purpose = cross.Suite, "", "bind_external_application"
	present(cross, suitePrivate, 409)
	present(statement(pid), appPrivate, 409)
	cross = statement(pid)
	cross.BindBefore = cross.Issued - 1
	present(cross, suitePrivate, 409)
	first := statement(pid)
	proof := present(first, suitePrivate, 201)
	present(first, suitePrivate, 409)
	resolve(token, proof, "")
	bind(proof, qid, "wrong-target", version(qid), 409)
	args := schema{"project_id": pid, "identity": proof, "expected_version": first.Version, "idempotency_key": "bind"}
	bound := callMCP(t, ctx, modern, "project_identity_bind", args, "ok", "")
	previous := bound["identity_id"].(string)
	resolve(token, proof, pid)
	resolve(outside, proof, "")
	resolve(reader, proof, "")
	suiteResolve := schema{"hints": schema{"identity_hints": []schema{proof}}}
	selected := callMCP(t, ctx, legacy, "project_resolve", suiteResolve, "ok", "")
	if selected["selected_project_id"] != pid || selected["status"] != "matched" {
		t.Fatal("wrong suite owner")
	}
	if project := callMCP(t, ctx, modern, "project_get", schema{"project_id": pid}, "ok", ""); project["project_kind"] != "target_only" || len(project["identities"].([]any)) < 4 {
		t.Fatal("suite project mismatch")
	}
	suiteSession := open(proof)
	suiteSession["idempotency_key"] = "suite-open"
	callMCP(t, ctx, modern, "session_open", suiteSession, "needs_selection", "")
	old := statement(qid)
	pending := present(old, suitePrivate, 201)
	bind(pending, qid, "overlap", old.Version, 409)
	premature := old
	premature.Nonce = platform.NewID("nonce")
	premature.Replaces = previous
	present(premature, suitePrivate, 409)
	revoke(pid, previous)
	callMCP(t, ctx, modern, "session_open", suiteSession, "error", "IDENTITY_UNVERIFIED")
	callMCP(t, ctx, modern, "project_identity_bind", args, "error", "IDENTITY_UNVERIFIED")
	resolve(token, proof, "")
	bind(pending, qid, "stale-owner", old.Version, 409)
	afterRevocation := func(id, identity string) platform.ApplicationStatement {
		t.Helper()
		var revoked time.Time
		if err := db.QueryRow(ctx, `SELECT revoked_at FROM project_identities WHERE tenant_id=$1 AND id=$2`, a.TenantID, identity).Scan(&revoked); err != nil {
			t.Fatal(err)
		}
		// Statements are timestamped in full seconds. A statement in the same
		// second cannot prove that it was issued strictly after revocation.
		if revoked.Nanosecond() != 0 {
			old := statement(id)
			old.Issued = revoked.Unix()
			old.Replaces = identity
			present(old, suitePrivate, 409)
		}
		until := time.Unix(revoked.Unix()+1, 0)
		if time.Now().Before(until) {
			select {
			case <-time.After(time.Until(until)):
			case <-ctx.Done():
				t.Fatal("issuance deadline")
			}
		}
		after := statement(id)
		after.Replaces = identity
		return after
	}
	changed := afterRevocation(qid, previous)
	moved := present(changed, suitePrivate, 201)
	newBinding := bind(moved, qid, "move", changed.Version, 201)
	resolve(token, moved, qid)
	resolve(token, proof, "")
	requestJSON(t, s, "DELETE", issuers+"/"+issuer, token, "retire", 1, nil, 200)
	resolve(token, moved, "")
	bind(moved, qid, "move", changed.Version, 409)
	next, private := applicationTestKey(t)
	requestJSON(t, s, "POST", application+"/"+issuer+"/replace", token, "wrong-kind", 2, registration(namespace, next), 404)
	nextIssuer := requestJSON(t, s, "POST", issuers+"/"+issuer+"/replace", token, "replace", 2, registration(namespace, next), 201)
	issuer = nextIssuer["issuer_id"].(string)
	renewed := afterRevocation(qid, newBinding["identity_id"].(string))
	present(renewed, suitePrivate, 409)
	current := present(renewed, private, 201)
	bind(current, qid, "renew", renewed.Version, 201)
	resolve(token, moved, "")
	resolve(token, current, qid)
	if _, err := db.Exec(ctx, `UPDATE application_issuers SET expires_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, a.TenantID, issuer); err != nil {
		t.Fatal(err)
	}
	resolve(token, current, "")
	var unexpected bool
	if err := db.QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM audit_logs l WHERE tenant_id=$1 AND (position($2 in to_jsonb(l)::text)>0 OR position($3 in to_jsonb(l)::text)>0 OR position($4 in to_jsonb(l)::text)>0)
 UNION ALL SELECT 1 FROM idempotency_keys WHERE tenant_id=$1 AND (position($2 in response::text)>0 OR position($3 in response::text)>0)
 UNION ALL SELECT 1 FROM runtime_sandboxes WHERE tenant_id=$1
 UNION ALL SELECT 1 FROM operations WHERE tenant_id=$1 AND kind='sandbox.create'
 UNION ALL SELECT 1 FROM repository_probe_evidence WHERE tenant_id=$1
 UNION ALL SELECT 1 FROM repository_push_approvals WHERE tenant_id=$1)`, a.TenantID, renewed.Nonce, renewed.Suite, ref).Scan(&unexpected); err != nil || unexpected {
		t.Fatal("identity caused a side effect or disclosed private content")
	}
}
