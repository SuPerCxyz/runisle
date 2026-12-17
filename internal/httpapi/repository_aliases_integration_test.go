package httpapi

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresRepositoryAliasesHTTPMCP(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use scripts/test-control-plane.sh for repository aliases")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	s, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := s.Bootstrap(ctx, platform.NewID("tenant"), "Aliases", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, foreign, err := s.Bootstrap(ctx, platform.NewID("tenant"), "Foreign", "Other")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureRepositoryProbe("https://git.example.invalid:8443"); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("database fixture unavailable")
	}
	defer db.Close(context.WithoutCancel(ctx))
	const alias = "git@work-git:team/app.git"
	const destination = "https://git.example.invalid:8443/team/app.git"
	source := map[string]any{"provider_instance_id": "selfhost", "provider_repo_id": "repo100", "repository_url": destination,
		"ssh_aliases": []string{alias}, "expires_at": time.Now().UTC().Add(time.Hour)}
	add := func(name string) (string, string) {
		project := requestJSON(t, s, "POST", "/api/v1/projects", token, name, 0, map[string]any{"name": name}, 201)
		p, repo := project["project_id"].(string), platform.NewID("repo")
		if _, err := db.Exec(ctx, `INSERT INTO project_repositories(tenant_id,project_id,id,creator_id,connector_id,connector_repository_ref)
		 VALUES($1,$2,$3,$4,'fixture','repository')`, owner.TenantID, p, repo, owner.UserID); err != nil {
			t.Fatal(err)
		}
		path := "/api/v1/projects/" + p + "/repositories/" + repo + "/aliases"
		requestJSON(t, s, "POST", path, foreign, "cross", 1, source, 404)
		response := requestJSON(t, s, "POST", path, token, "register-"+name, 1, source, 201)
		requestJSON(t, s, "POST", path, token, "stale-"+name, 1, source, 409)
		if response["source"] != "admin_mapping" || response["state"] != "active" {
			t.Fatal("incorrect registration evidence")
		}
		return p, response["identity_id"].(string)
	}
	first, claim := add("first")
	client := connectMCP(t, ctx, mcpHTTP(s, token), mcpapi.ModernProtocol)
	outsider := connectMCP(t, ctx, mcpHTTP(s, foreign), mcpapi.LegacyProtocol)
	args := map[string]any{"hints": map[string]any{"repository_url": alias}}
	if matched := callMCP(t, ctx, client, "project_resolve", args, "ok", ""); matched["selected_project_id"] != first {
		t.Fatal("SSH alias was not recognized")
	}
	if denied := callMCP(t, ctx, outsider, "project_resolve", args, "unavailable", ""); len(denied["candidates"].([]any)) != 0 || denied["selected_project_id"] != nil {
		t.Fatal("project count crossed tenants")
	}
	probe := callMCP(t, ctx, client, "repository_probe", map[string]any{"repository_url": alias}, "ok", "")
	if probe["canonical_identity"] != "selfhost:repo100" || probe["remote_check_status"] != "not_checked" {
		t.Fatal("alias lookup changed remote state")
	}
	second, _ := add("second")
	if matched := callMCP(t, ctx, client, "project_resolve", args, "needs_selection", ""); len(matched["candidates"].([]any)) != 2 || matched["selected_project_id"] != nil {
		t.Fatal("shared repository not ambiguous")
	}
	hints := map[string]any{"repository_url": destination, "explicit_project_id": second}
	if matched := callMCP(t, ctx, client, "project_resolve", map[string]any{"hints": hints}, "ok", ""); matched["selected_project_id"] != second {
		t.Fatal("authorized selection lost")
	}
	path := "/api/v1/projects/" + first
	requestJSON(t, s, "DELETE", path+"/identities/"+claim, token, "revoke", 2, nil, 200)
	if matched := callMCP(t, ctx, client, "project_resolve", args, "ok", ""); matched["selected_project_id"] != second {
		t.Fatal("revocation not applied")
	}
	history := requestJSON(t, s, "GET", path+"/repository-aliases", token, "", 0, nil, 200)
	if history["items"].([]any)[0].(map[string]any)["state"] != "revoked" {
		t.Fatal("revocation missing from history")
	}
	requestJSON(t, s, "GET", path+"/repository-aliases", foreign, "", 0, nil, 404)
}
