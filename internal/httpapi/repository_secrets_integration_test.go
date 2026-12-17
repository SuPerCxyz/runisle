package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresRepositorySecretsHTTPMCP(t *testing.T) {
	dsn, binary := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_TEST_BINARY")
	if dsn == "" || binary == "" {
		t.Skip("use bash scripts/test-control-plane.sh for private repository connectors")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := s.Bootstrap(ctx, platform.NewID("tenant"), "Connector", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, foreign, err := s.Bootstrap(ctx, platform.NewID("tenant"), "Outside", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, s, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "Connector"}, 201)["project_id"].(string)
	repo := platform.NewID("repo")
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("fixture database unavailable")
	}
	defer db.Close(context.WithoutCancel(ctx))
	if _, err := db.Exec(ctx, `INSERT INTO project_repositories(tenant_id,project_id,id,creator_id,connector_id,connector_repository_ref)
	 VALUES($1,$2,$3,$4,'fixture','repository')`, owner.TenantID, project, repo, owner.UserID); err != nil {
		t.Fatal(err)
	}
	const origin = "https://127.0.0.1:1"
	root := t.TempDir()
	if os.Chmod(root, 0700) != nil {
		t.Fatal("private directory")
	}
	var sources []platform.RepositorySecretSource
	var private []string
	for _, name := range []string{"primary", "replacement"} {
		file := filepath.Join(root, name)
		secret := rand.Text() + rand.Text()
		private = append(private, secret)
		if os.WriteFile(file, []byte(secret), 0600) != nil {
			t.Fatal("private material")
		}
		sources = append(sources, platform.RepositorySecretSource{ID: name, Tenant: owner.TenantID, User: owner.UserID, Project: project,
			Repository: repo, Name: "origin", Remote: origin + "/o/p.git", Username: "test-credential-login", File: file,
			Purpose: "repository_probe", Expires: time.Now().UTC().Add(time.Hour)})
	}
	if err := s.ConfigureRepositoryProbe(origin); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureRepositorySecrets(sources); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(sources)
	manifest := filepath.Join(root, "manifest")
	if os.WriteFile(manifest, data, 0600) != nil {
		t.Fatal("private policy")
	}
	path := "/api/v1/secret-refs"
	params := map[string]any{"source_id": sources[0].ID}
	requestJSON(t, s, "POST", path, token, "unsafe", 0, map[string]any{"source_id": sources[0].ID, "token_file": "forbidden"}, 400)
	created := requestJSON(t, s, "POST", path, token, "enroll", 0, params, 201)
	ref := created["secret_ref"].(string)
	link := created["credential_connection_id"].(string)
	if link == ref || created["state"] != "active" {
		t.Fatal("invalid reference")
	}
	requestJSON(t, s, "GET", path+"/"+ref, foreign, "", 0, nil, 404)
	requestJSON(t, s, "GET", path, token, "", 0, nil, 200)
	probe := map[string]any{"credential_connection_id": link, "repository_id": repo, "check_remote": false}
	if result := requestJSON(t, s, "POST", "/api/v1/repositories/probe", token, "", 0, probe, 200); result["remote_check_status"] != "not_checked" {
		t.Fatal("user did not request a network call")
	}
	requestJSON(t, s, "POST", "/api/v1/repositories/probe", foreign, "", 0, probe, 404)
	client := connectMCP(t, ctx, mcpHTTP(s, token), mcpapi.ModernProtocol)
	if data := callMCP(t, ctx, client, "repository_probe", probe, "ok", ""); data["platform_has_repository"] != true {
		t.Fatal("expected exact authorized registry match")
	}
	transport := mcpStdio(ctx, binary, dsn, token).(*mcp.CommandTransport)
	transport.Command.Env = append(transport.Command.Env, "RUNISLE_REPOSITORY_PROBE_ORIGINS="+origin, "RUNISLE_REPOSITORY_SECRETS_FILE="+manifest)
	stdio := connectMCP(t, ctx, transport, mcpapi.LegacyProtocol)
	probe["check_remote"] = true
	if os.Geteuid() != 0 {
		if data := callMCP(t, ctx, stdio, "repository_probe", probe, "ok", ""); data["remote_check_status"] != "unreachable" {
			t.Fatal("the production process did not refuse a loopback destination")
		}
	}
	updated := requestJSON(t, s, "POST", path+"/"+ref+"/rotate", token, "rotate", 1, map[string]any{"source_id": sources[1].ID}, 200)
	if updated["credential_connection_id"] == link || updated["version"] != 2.0 {
		t.Fatal("rotation reused old credentials")
	}
	callMCP(t, ctx, client, "repository_probe", probe, "error", "NOT_FOUND")
	callMCP(t, ctx, stdio, "repository_probe", probe, "error", "NOT_FOUND")
	requestJSON(t, s, "DELETE", path+"/"+ref, token, "body", 2, map[string]any{"source_id": sources[0].ID}, 400)
	req, _ := http.NewRequestWithContext(ctx, http.MethodDelete, s.URL+path+"/"+ref, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("If-Match", `"2"`)
	req.Header.Set("Idempotency-Key", "disable")
	res, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("revoking: %d", res.StatusCode)
	}
	if replay := requestJSON(t, s, "POST", path, token, "enroll", 0, params, 201); replay["state"] != "revoked" {
		t.Fatal("replay restored authorization")
	}
	history := requestJSON(t, s, "GET", path+"/"+ref+"/versions", token, "", 0, nil, 200)
	if len(history["items"].([]any)) != 2 {
		t.Fatal("missing history")
	}
	encoded, _ := json.Marshal(history)
	for _, marker := range append(private, root, sources[0].Username, "private_config", "fingerprint") {
		if strings.Contains(string(encoded), marker) {
			t.Fatal("sensitive material in credential history")
		}
	}
}
