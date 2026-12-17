package platform_test

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"strconv"
	"testing"
	"time"
)

func remoteImportActor(t *testing.T, ctx context.Context) (*platform.RepositoryFetchFixture, fetchCall) {
	t.Helper()
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	f := platform.NewRemoteImportFixture(t, ctx, dsn)
	server := pushConsoleServer(t, f.RepositoryPushFixture)
	modern := mcp.NewClient(&mcp.Implementation{Name: "remote-import", Version: "1"}, nil)
	clients := map[string]*mcp.ClientSession{}
	for k, protocol := range map[string]string{"legacy": mcpapi.LegacyProtocol, "modern": mcpapi.ModernProtocol} {
		client, err := modern.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: server.URL + "/mcp", DisableStandaloneSSE: true, HTTPClient: &http.Client{Transport: pushAuth{f.Token}}}, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
		if err != nil {
			t.Fatal(err)
		}
		clients[k] = client
		t.Cleanup(func() { client.Close() })
	}
	_, other, err := f.Service.Bootstrap(ctx, platform.NewID("tenant"), "Other", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	return f, func(protocol, key string, changes fetchArgs, want int) fetchArgs {
		t.Helper()
		body := fetchArgs{"source_type": "git_remote", "repository_url": f.Secret.Remote, "project_kind": "git", "credential_connection_id": f.Secret.ID}
		version := f.Version
		for k, v := range changes {
			if k == "expected_version" {
				version = v.(int)
			} else if v == nil {
				delete(body, k)
			} else {
				body[k] = v
			}
		}
		if client := clients[protocol]; client != nil {
			body["expected_version"] = version
			body["project_id"] = f.Input.Project
			body["idempotency_key"] = key
			result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "project_import", Arguments: body})
			if err != nil || len(result.Content) != 1 {
				t.Fatal("MCP import", err)
			}
			raw, _ := json.Marshal(result.StructuredContent)
			var envelope fetchArgs
			if json.Unmarshal(raw, &envelope) != nil {
				t.Fatal("MCP envelope")
			}
			if want == 0 {
				if !result.IsError || envelope["data"] != nil {
					t.Fatal("unauthorized MCP import")
				}
				return nil
			}
			if result.IsError || envelope["status"] != "ok" {
				problem, _ := envelope["error"].(fetchArgs)
				t.Fatalf("MCP import failed (%v)", problem["code"])
			}
			return envelope["data"].(fetchArgs)
		}
		payload, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(ctx, "POST", server.URL+"/api/v1/projects/"+f.Input.Project+"/import", bytes.NewReader(payload))
		auth := f.Token
		if protocol == "other" {
			auth = other
		} else if protocol == "different-key" {
			_, rotated, err := f.Service.IssueKey(ctx, platform.Command{Actor: f.Owner, Key: "issue-again", RequestID: platform.NewID("req")}, f.Owner.UserID, "another session", time.Now().Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			auth = rotated
		}
		req.Header.Set("Authorization", "Bearer "+auth)
		req.Header.Set("If-Match", strconv.Quote(strconv.Itoa(version)))
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Content-Type", "application/json")
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		var decoded fetchArgs
		if err != nil || json.Unmarshal(raw, &decoded) != nil || want != 0 && response.StatusCode != want || want == 0 && (response.StatusCode < 400 || response.StatusCode >= 500) {
			p, _ := decoded["error"].(fetchArgs)
			t.Fatalf("import %s status %d (%v %v)", key, response.StatusCode, p["code"], decoded["code"])
		}
		return decoded
	}
}

func TestPostgresRemoteImportFirstSync(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f, call := remoteImportActor(t, ctx)
	call("other", "denied", nil, 404)
	call("modern", "redirect", fetchArgs{"repository_url": f.Secret.Remote + ".other"}, 0)
	call("legacy", "bad-connection", fetchArgs{"credential_connection_id": "other"}, 0)
	call("http", "stale", fetchArgs{"expected_version": f.Version - 1}, 409)
	f.WriteImportPolicy(t, "")
	call("http", "no-import", nil, 0)
	if f.Reads.Load() != 0 {
		t.Fatal("unapproved import contacted remote")
	}
	f.WriteImportPolicy(t, ".")
	call("http", "empty", nil, 409)
	f.CheckRemoteImport(t, ctx, "", "")
	if f.Reads.Load() != 1 || f.Requests.Load() != 0 {
		t.Fatal("no branch should be downloadable")
	}
	const first = "first authorized remote content\n"
	f.AddSHA1Commit(t, ctx, first)
	f.Failure.Store(403)
	call("http", "first", nil, 409)
	f.CheckRemoteImport(t, ctx, "", "")
	f.Failure.Store(0)
	op := call("http", "first", nil, 201)
	published := op["result_source_import"].(fetchArgs)
	revision := published["project_revision_manifest_id"].(string)
	if published["source_id"] != f.Input.Repository || op["state"] != "succeeded" {
		t.Fatal("missing committed source")
	}
	before, wire := f.Reads.Load(), f.Wire.Load()
	if wire == 0 {
		t.Fatal("empty transfer")
	}
	for _, name := range []string{"legacy", "modern", "http"} {
		replay := call(name, "first", nil, 201)
		if replay["operation_id"] != op["operation_id"] || f.Reads.Load() != before {
			t.Fatal("receipt repeated fetch", name)
		}
	}
	call("different-key", "first", nil, 409)
	if before != f.Reads.Load() {
		t.Fatal("different key replay contacted remote")
	}
	f.CheckRemoteImport(t, ctx, revision, first)
	f.Version++
	call("http", "bad-ver", fetchArgs{"expected_version": f.Version - 1}, 409)
	f.WriteImportPolicy(t, "changed")
	call("legacy", "changed", nil, 0)
	if f.Reads.Load() != before {
		t.Fatal("changed mount contacted remote")
	}
	f.WriteImportPolicy(t, ".")
	cached := call("modern", "same", fetchArgs{"credential_connection_id": nil}, 201)
	if cached["result_source_import"].(fetchArgs)["project_revision_manifest_id"] != revision || f.Wire.Load() != wire {
		t.Fatal("unchanged source fetched or republished")
	}
	const changed = "one new commit\n"
	f.AddSHA1Commit(t, ctx, changed)
	next := call("legacy", "new", nil, 201)
	r2 := next["result_source_import"].(fetchArgs)["project_revision_manifest_id"].(string)
	if r2 == revision || f.Reused.Load() != 1 {
		t.Fatal("missing incremental update")
	}
	f.CheckRemoteImport(t, ctx, r2, changed)
	old, err := f.Service.GetGitRepositoryRevision(ctx, f.Owner, f.Input.Project, revision, f.Input.Repository)
	if err != nil || old.Archive.HeadOID == f.Heads[0] {
		t.Fatal("prior archive was replaced")
	}
	f.Version--
	f.Retire(t, ctx)
	reads := f.Reads.Load()
	call("http", "first", nil, 0)
	call("modern", "first", nil, 0)
	if f.Reads.Load() != reads {
		t.Fatal("replay requested network after revocation")
	}
	t.Logf("REST + two MCP versions, SHA-1 TLS initial=%d unchanged=0 incremental=%d, retained prior revision, revoked replay denied", wire, f.Wire.Load()-wire)
}

func TestPostgresRemoteImportRollback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	f, call := remoteImportActor(t, ctx)
	f.AddSHA1Commit(t, ctx, "one\n")
	f.Flip.Store(true)
	call("http", "stale", nil, 409)
	f.CheckRemoteImport(t, ctx, "", "")
	f.Flip.Store(false)
	f.AddSHA1Commit(t, ctx, "moved\n")
	n := f.Requests.Load()
	call("http", "stale", nil, 409)
	if f.Requests.Load() != n {
		t.Fatal("moved ref redownloaded on reserved key")
	}
	f.CloseDuringTransfer(t, ctx)
	call("http", "closed", nil, 0)
	f.CheckRemoteImport(t, ctx, "", "")
}

func TestPostgresRemoteImportConsole(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" || os.Getenv("RUNISLE_TEST_FETCH_UI") != "1" {
		t.Skip("isolated PostgreSQL and console required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	f := platform.NewRemoteImportFixture(t, ctx, dsn)
	f.AddSHA1Commit(t, ctx, "approved source\n")
	server := pushConsoleServer(t, f.RepositoryPushFixture)
	temp := t.TempDir()
	file := filepath.Join(temp, "auth.json")
	data, err := json.Marshal(fetchArgs{"token": f.Token, "project": f.Input.Project, "remote": f.Secret.Remote, "connection": f.Secret.ID, "version": f.Version})
	if err != nil || os.WriteFile(file, data, 0600) != nil {
		t.Fatal("could not provide isolated browser fixture")
	}
	cmd := exec.CommandContext(ctx, "node", "node_modules/@playwright/test/cli.js", "test", "tests/repository-import.spec.ts", "--output", filepath.Join(temp, "artifacts"), "--reporter", "line")
	cmd.Dir = "../../frontend"
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "RUNISLE_UI_TEST_URL=" + server.URL, "RUNISLE_IMPORT_FIXTURE=" + file}
	if dir := os.Getenv("PLAYWRIGHT_BROWSERS_PATH"); dir != "" {
		cmd.Env = append(cmd.Env, "PLAYWRIGHT_BROWSERS_PATH="+dir)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Git import console %v\n%s", err, bytes.ReplaceAll(out, []byte(f.Token), []byte("[redacted]")))
	}
	p, err := f.Service.GetProject(ctx, f.Owner, f.Input.Project)
	if err != nil || p.RevisionID == nil || f.Requests.Load() != 1 || f.Reads.Load() != 3 {
		t.Fatal("publication or extra network request", err)
	}
	f.CheckRemoteImport(t, ctx, *p.RevisionID, "approved source\n")
	t.Logf("390px cancel + explicit import + file list %d response bytes", f.Wire.Load())
}
