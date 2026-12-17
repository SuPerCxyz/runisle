package platform_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

type fetchArgs = map[string]any
type fetchCall func(string, string, fetchArgs, int) fetchArgs

func remoteFixtureAPI(t *testing.T, ctx context.Context, count int) (*platform.RepositoryFetchFixture, fetchCall) {
	t.Helper()
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	f := platform.NewRepositoryFetchFixture(t, ctx, dsn, count)
	server := pushConsoleServer(t, f.RepositoryPushFixture)
	session := func(version string) *mcp.ClientSession {
		client := mcp.NewClient(&mcp.Implementation{Name: "fetch-test", Version: "1"}, nil)
		conn, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true, HTTPClient: &http.Client{Transport: pushAuth{f.Token}}}, &mcp.ClientSessionOptions{ProtocolVersion: version})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	legacy, modern := session(mcpapi.LegacyProtocol), session(mcpapi.ModernProtocol)
	_, foreign, err := f.Service.Bootstrap(ctx, platform.NewID("tenant"), "Outside", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	return f, func(protocol, key string, body fetchArgs, want int) fetchArgs {
		t.Helper()
		input := fetchArgs{"explicit_project_id": f.Input.Project, "resume_mode": "new_from_remote_ref", "baseline": body}
		if protocol == "http" || protocol == "other" {
			payload, _ := json.Marshal(input)
			req, _ := http.NewRequestWithContext(ctx, "POST", server.URL+"/api/v1/sessions/open", bytes.NewReader(payload))
			token := f.Token
			if protocol == "other" {
				token = foreign
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", key)
			res, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			raw, err := io.ReadAll(res.Body)
			var value fetchArgs
			if err != nil || json.Unmarshal(raw, &value) != nil || want != 0 && res.StatusCode != want || want == 0 && res.StatusCode < 400 {
				problem, _ := value["error"].(map[string]any)
				t.Fatalf("remote session expected %d, got %d (%v)", want, res.StatusCode, problem["code"])
			}
			return value
		}
		c := modern
		if protocol == "legacy" {
			c = legacy
		}
		input["idempotency_key"] = key
		result, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "session_open", Arguments: input})
		if err != nil || len(result.Content) != 1 {
			t.Fatal("remote MCP session", err)
		}
		raw, _ := json.Marshal(result.StructuredContent)
		var content, envelope fetchArgs
		data, ok := result.Content[0].(*mcp.TextContent)
		if !ok || json.Unmarshal([]byte(data.Text), &content) != nil || json.Unmarshal(raw, &envelope) != nil || !reflect.DeepEqual(content, envelope) {
			t.Fatal("MCP envelope")
		}
		if want != 200 {
			if !result.IsError || envelope["data"] != nil {
				t.Fatal("MCP invalid read grant")
			}
			return nil
		}
		if result.IsError || envelope["status"] != "needs_selection" {
			problem, _ := envelope["error"].(map[string]any)
			t.Fatalf("MCP %s status %v (%v)", protocol, envelope["status"], problem["code"])
		}
		return envelope["data"].(map[string]any)
	}
}
func fetchWorkspace(t *testing.T, ctx context.Context, f *platform.RepositoryFetchFixture, opened fetchArgs) platform.Workspace {
	t.Helper()
	ids, _ := opened["workspace_ids"].([]any)
	if len(ids) != 1 || opened["sandbox_id"] != nil || opened["stage"] != "needs_environment_selection" {
		t.Fatalf("unexpected stage %v, workspaces=%d", opened["stage"], len(ids))
	}
	w, err := f.Service.GetWorkspace(ctx, f.Owner, ids[0].(string))
	if err != nil || w.BaseRevisionID == f.VersionID || len(w.GitHeads) != len(f.Heads) {
		t.Fatal("workspace missing fixed source", err)
	}
	for _, head := range w.GitHeads {
		seen := false
		for i, repo := range f.Repos {
			if repo == head.RepositoryID && head.Head == f.Heads[i] {
				seen = true
			}
		}
		if !seen {
			t.Fatal("remote source was not pinned")
		}
	}
	return w
}

func TestPostgresRepositoryFetchTransport(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	f, call := remoteFixtureAPI(t, ctx, 1)
	ref := fetchArgs{"remote_ref": "main"}
	foreign := call("other", "foreign", ref, 200)
	other, _ := foreign["resolution"].(fetchArgs)
	candidates, _ := other["candidates"].([]any)
	if other["status"] != "not_found" || other["selected_project_id"] != nil || len(candidates) > 0 || foreign["project_id"] != nil {
		t.Fatalf("cross-tenant project was visible, status %v", other["status"])
	}
	call("legacy", "other-branch", fetchArgs{"remote_ref": "private"}, 0)
	call("http", "path", fetchArgs{"remote_ref": "../outside"}, 400)
	if f.Reads.Load() != 0 {
		t.Fatal("unapproved remote contacted")
	}
	first := fetchWorkspace(t, ctx, f, call("http", "once", ref, 200))
	count, wire := f.Reads.Load(), f.Wire.Load()
	if count != 3 || f.Requests.Load() != 1 || wire == 0 {
		t.Fatal("first transfer", count, f.Requests.Load())
	}
	second := fetchWorkspace(t, ctx, f, call("legacy", "once", ref, 200))
	if first.ID != second.ID || f.Reads.Load() != count {
		t.Fatal("REST/MCP replay repeated a remote read")
	}
	cached := fetchWorkspace(t, ctx, f, call("modern", "cached", ref, 200))
	if cached.ID == first.ID || cached.BaseRevisionID != first.BaseRevisionID || f.Wire.Load() != wire {
		t.Fatal("unchanged branch was downloaded again")
	}
	f.Damage(t, ctx, first, false)
	_ = fetchWorkspace(t, ctx, f, call("http", "repair-file", ref, 200))
	if f.Wire.Load() != wire {
		t.Fatal("worktree repair fetched a healthy pack")
	}
	f.Damage(t, ctx, first, true)
	repaired := fetchWorkspace(t, ctx, f, call("http", "repair-pack", ref, 200))
	if f.Requests.Load() != 2 || f.Reused.Load() != 0 || repaired.BaseRevisionID != first.BaseRevisionID {
		t.Fatal("did not repair damaged pack safely")
	}
	body := []byte("updated source\n")
	f.Advance(t, ctx, 0, "100644", "README", body)
	before := f.Wire.Load()
	updated := fetchWorkspace(t, ctx, f, call("modern", "new-head", ref, 200))
	if updated.BaseRevisionID == first.BaseRevisionID || f.Reused.Load() != 1 {
		t.Fatal("missing incremental negotiation")
	}
	t.Logf("verified full %d response bytes, unchanged and file repair +0, changed incremental %d bytes", wire, f.Wire.Load()-before)
	f.Validate(t, ctx, updated, body)
	f.Failure.Store(403)
	before = f.Reads.Load()
	f.Offline(t, ctx, updated)
	if f.Reads.Load() != before {
		t.Fatal("saved checkpoint contacted remote")
	}
	f.Retire(t, ctx)
	call("http", "once", ref, 0)
	call("legacy", "revoke", ref, 0)
	if f.Reads.Load() != before {
		t.Fatal("contacted remote after revocation")
	}
	f.Check(t, ctx)
}

func TestPostgresRepositoryFetchInterrupted(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	f, call := remoteFixtureAPI(t, ctx, 2)
	refs := []fetchArgs{}
	for _, id := range f.Repos {
		refs = append(refs, fetchArgs{"repository_id": id, "source_id": id, "remote_ref": "refs/heads/main"})
	}
	all := fetchArgs{"source_refs": refs}
	call("http", "partial", fetchArgs{"remote_ref": "main"}, 400)
	call("http", "missing", fetchArgs{"source_refs": refs[:1]}, 400)
	call("http", "repeat", fetchArgs{"source_refs": []fetchArgs{refs[0], refs[0]}}, 400)
	if f.Reads.Load() != 0 {
		t.Fatal("contacted before complete selection")
	}
	before := f.Inventory(t, ctx)
	for _, code := range []int32{401, 403, 404, 307} {
		f.Failure.Store(code)
		call("http", "interrupt", all, 409)
		f.PrivatePending(t, ctx)
		if before != f.Inventory(t, ctx) {
			t.Fatal("partial publication")
		}
	}
	if f.Requests.Load() != 5 || f.Wrong.Load() {
		t.Fatal("redirect followed or previous success redownloaded")
	}
	f.Failure.Store(0)
	f.Corrupt.Store(true)
	call("http", "interrupt", all, 400)
	f.Corrupt.Store(false)
	if before != f.Inventory(t, ctx) {
		t.Fatal("damaged pack published")
	}
	f.Advance(t, ctx, 1, "100644", "README", []byte("new second\n"))
	call("http", "interrupt", all, 409)
	if before != f.Inventory(t, ctx) {
		t.Fatal("repinned partial request")
	}
	result := fetchWorkspace(t, ctx, f, call("legacy", "new-selection", all, 200))
	f.Validate(t, ctx, result, []byte("new second\n"))
	f.Check(t, ctx)
}

func TestPostgresRepositoryFetchRejectsUnsafeSources(t *testing.T) {
	for _, tc := range []struct{ name, mode, file, body string }{
		{"sensitive", "100644", ".env", "not a real credential"},
		{"link", "120000", "outside", "../private/key"},
		{"lfs", "100644", "image", "version https://git-lfs.github.com/spec/v1\noid sha256:0000\nsize 0\n"},
		{"submodule", "160000", "module", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			f, call := remoteFixtureAPI(t, ctx, 1)
			f.Advance(t, ctx, 0, tc.mode, tc.file, []byte(tc.body))
			before := f.Inventory(t, ctx)
			call("http", "unsafe", fetchArgs{"remote_ref": "main"}, 0)
			if before != f.Inventory(t, ctx) {
				t.Fatal("unsafe source published")
			}
			f.Check(t, ctx)
		})
	}
}

func TestPostgresRepositoryFetchConsole(t *testing.T) {
	if os.Getenv("RUNISLE_TEST_FETCH_UI") != "1" {
		t.Skip("requires isolated PostgreSQL and a built console")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancel()
	f := platform.NewRepositoryFetchFixture(t, ctx, os.Getenv("RUNISLE_TEST_DATABASE_URL"), 2)
	server := pushConsoleServer(t, f.RepositoryPushFixture)
	temp := t.TempDir()
	file := filepath.Join(temp, "auth.json")
	raw, err := json.Marshal(fetchArgs{"token": f.Token, "project": f.Input.Project, "repos": f.Repos, "heads": f.Heads})
	if err != nil || os.WriteFile(file, raw, 0600) != nil {
		t.Fatal("console fixture")
	}
	cmd := exec.CommandContext(ctx, "node", "node_modules/@playwright/test/cli.js", "test", "tests/session-fetch.spec.ts", "--output", filepath.Join(temp, "artifacts"), "--reporter", "line")
	cmd.Dir = "../../frontend"
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "RUNISLE_UI_TEST_URL=" + server.URL, "RUNISLE_FETCH_FIXTURE=" + file}
	if dir := os.Getenv("PLAYWRIGHT_BROWSERS_PATH"); dir != "" {
		cmd.Env = append(cmd.Env, "PLAYWRIGHT_BROWSERS_PATH="+dir)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fetch console: %v\n%s", err, bytes.ReplaceAll(out, []byte(f.Token), []byte("[redacted]")))
	}
	if f.Requests.Load() != 2 || f.Reads.Load() != 6 {
		t.Fatal("unexpected remote access count")
	}
	f.Check(t, ctx)
	t.Logf("2 fixed sources, %d response bytes", f.Wire.Load())
}

func TestPostgresRepositoryFetchBoundaries(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f, call := remoteFixtureAPI(t, ctx, 1)
	ref := fetchArgs{"remote_ref": "main"}
	before := f.Inventory(t, ctx)
	loosen := f.TightQuota(t, ctx)
	call("http", "limit", ref, 429)
	loosen()
	if f.Requests.Load() != 0 || f.Inventory(t, ctx) != before {
		t.Fatal("charged before capacity was checked")
	}
	f.Flip.Store(true)
	call("http", "moved", ref, 409)
	if f.Requests.Load() != 1 || f.Inventory(t, ctx) != before {
		t.Fatal("ref changed before publication")
	}
	f.PrivatePending(t, ctx)
	f.Sweep(t, ctx)
	f.PrivatePending(t, ctx)
	f.Flip.Store(false)
	f.CloseDuringTransfer(t, ctx)
	call("http", "withdrawn", ref, 409)
	call("http", "withdrawn", ref, 409)
	if f.Requests.Load() != 2 || f.Inventory(t, ctx) != before {
		t.Fatal("published despite withdrawal")
	}
	f.Check(t, ctx)
}
