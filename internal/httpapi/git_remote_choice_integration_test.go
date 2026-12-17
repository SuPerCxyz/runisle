package httpapi

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"runisle/internal/connector"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func TestPostgresConnectorRemoteChoice(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use scripts/test-control-plane.sh with PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	_, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Remote choice", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git fixture: %v: %s", err, output)
		}
	}
	git("init", "--quiet", "--initial-branch=main")
	urls := []string{"ssh://git@git.example.invalid/team/App.git", "ssh://git@git.example.invalid/team/app.git"}
	git("remote", "add", "origin", urls[0])
	git("remote", "add", "upstream", urls[1])
	snapshot, err := connector.Inspect(ctx, dir, connector.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Git == nil || len(snapshot.Git.Remotes) != 2 || snapshot.Git.TrackingRemote != "" {
		t.Fatal("the untracked branch must keep both remote descriptions")
	}
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	hints := platform.ResolveHints{}
	for i, remote := range snapshot.Git.Remotes {
		if !slices.Equal(remote.FetchURLs, []string{urls[i]}) {
			t.Fatalf("the connector changed the spelling of remote %d: %v", i, remote.FetchURLs)
		}
		hints.Remotes = append(hints.Remotes, platform.ResolveRemote{Name: remote.Name, FetchURLs: remote.FetchURLs, PushURLs: remote.PushURLs})
	}
	resolve := func(hints platform.ResolveHints, wireStatus, resolution string) map[string]any {
		t.Helper()
		out := callMCP(t, ctx, client, "project_resolve", map[string]any{"hints": hints}, wireStatus, "")
		if out["status"] != resolution {
			t.Fatalf("got project resolution %v, want %s", out, resolution)
		}
		return out
	}
	// An unknown service can distinguish path case. Neither supplied spelling is an identity proof.
	for _, endpoint := range urls {
		selected := hints
		selected.RepositoryURL = endpoint
		got := resolve(selected, "unavailable", "unknown")
		if got["selected_project_id"] != nil || len(got["candidates"].([]any)) != 0 {
			t.Fatal("an unverified URL selected a project")
		}
	}
	unselected := resolve(hints, "needs_selection", "ambiguous")
	if unselected["required_action"] != "provide_more_context" || unselected["selected_project_id"] != nil {
		t.Fatal("origin was implicitly selected in a multi-remote worktree")
	}
	open := callMCP(t, ctx, client, "session_open", map[string]any{
		"hints": hints, "resume_mode": "new_from_remote_ref",
		"baseline": map[string]any{"remote_ref": "refs/heads/main"}, "idempotency_key": "unselected-remotes",
	}, "needs_selection", "")
	if open["resolution"].(map[string]any)["status"] != "ambiguous" || open["sandbox_id"] != nil ||
		open["operation_id"] != nil || len(open["workspace_ids"].([]any)) != 0 {
		t.Fatal("ambiguous remotes allocated session resources")
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "explicit", 0, map[string]string{"name": "Authorized choice"}, 201)
	hints.ExplicitProjectID = project["project_id"].(string)
	if got := resolve(hints, "ok", "matched"); got["selected_project_id"] != hints.ExplicitProjectID {
		t.Fatal("remote ambiguity overrode an explicit authorized project")
	}
}
