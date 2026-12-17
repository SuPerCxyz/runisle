//go:build linux

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

// Forward real API calls. A one-shot fixture change after a successful PUT
// is complete before the CLI can read the receipt or ask for the next part.
type transferMeter struct {
	http.Handler
	changes                             chan func() error
	count, bytes, uploads, publications atomic.Int64
}

func (m *transferMeter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == "POST" {
		if r.URL.Path == "/api/v1/uploads" {
			m.uploads.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/sync") {
			m.publications.Add(1)
		}
	}
	if r.Method != "PUT" || !strings.HasPrefix(r.URL.Path, "/api/v1/uploads/") {
		m.Handler.ServeHTTP(w, r)
		return
	}
	rec := httptest.NewRecorder()
	m.Handler.ServeHTTP(rec, r)
	res := rec.Result()
	defer res.Body.Close()
	if res.StatusCode == 204 {
		m.count.Add(1)
		m.bytes.Add(r.ContentLength)
		select {
		case change := <-m.changes:
			if err := change(); err != nil {
				http.Error(w, "fixture failed", 400)
				return
			}
		default:
		}
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

func TestPostgresConnectorTransferGuard(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	exe := filepath.Join(t.TempDir(), "connector")
	if err := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", exe, "../../cmd/runisle-connector").Run(); err != nil {
		t.Fatalf("build CLI: %v", err)
	}
	objects := filepath.Join(t.TempDir(), "objects")
	server, _ := startMCPObjectTest(t, ctx, dsn, objects)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("transfer"), "Transfer", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "directory", 0, map[string]string{"project_kind": "directory", "name": "Transfer"}, 201)["project_id"].(string)
	api := "/api/v1/projects/" + project
	meter := &transferMeter{Handler: server.Config.Handler, changes: make(chan func() error, 1)}
	proxy := httptest.NewServer(meter)
	defer proxy.Close()
	parent, state := t.TempDir(), t.TempDir()
	root := filepath.Join(parent, "initial")
	if os.Mkdir(root, 0700) != nil || os.Chmod(state, 0700) != nil {
		t.Fatal("fixture directories")
	}
	run := func(failure string, args ...string) map[string]any {
		t.Helper()
		args = append(args, "--root", root)
		if args[0] != "sync" {
			args = append(args, "--authorized-root", parent, "--state-dir", state)
		}
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Env = []string{"RUNISLE_CONNECTOR_API_KEY=" + token, "RUNISLE_CONNECTOR_API_URL=" + proxy.URL}
		var out, logs bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &logs
		err := cmd.Run()
		for _, value := range []string{token, "workspace_token", "connector_proof", parent, state} {
			if strings.Contains(out.String(), value) || strings.Contains(logs.String(), value) {
				t.Fatal("sensitive CLI output")
			}
		}
		if failure != "" {
			if err == nil || !strings.Contains(logs.String(), failure) || out.Len() != 0 {
				t.Fatalf("%s: expected failure containing %q", args[0], failure)
			}
			return nil
		}
		var result map[string]any
		if err != nil || json.Unmarshal(out.Bytes(), &result) != nil {
			t.Fatalf("CLI %s failed: %v", args[0], err)
		}
		return result
	}
	const revision = "project_revision_manifest_id"
	original := []byte("confirmed")
	marker := filepath.Join(root, "C:marker")
	if os.WriteFile(marker, original, 0600) != nil {
		t.Fatal("marker")
	}
	initial := run("", "sync", "--project", project)
	source, base := initial["source_id"].(string), initial[revision].(string)
	run("", "register", "--project", project, "--source", source, "--base", base)
	get := func(path string) map[string]any {
		t.Helper()
		return requestJSON(t, server, "GET", api+path, token, "", 0, nil, 200)
	}
	current := get("")
	version := int(current["version"].(float64))
	checkManifestPaths(t, ctx, server, token, project, source, base, version)
	assertBase := func() {
		t.Helper()
		p := get("")
		files := get("/revisions/" + base + "/sources/" + source)["files"].([]any)
		if p[revision] != base || int(p["version"].(float64)) != version || len(files) != 1 || files[0].(map[string]any)["path"] != "C:marker" || files[0].(map[string]any)["sha256"] != object(original).SHA256 {
			t.Fatal("failed transfer changed confirmed revision")
		}
	}
	local := func(failure string) map[string]any {
		t.Helper()
		return run(failure, "sync-local", "--base", base)
	}
	zero := local("")
	if zero["unchanged"] != true || zero[revision] != base || zero["uploaded_bytes"] != float64(0) || meter.count.Load() != 1 {
		t.Fatal("unchanged source retransmitted")
	}
	uploads, publications := meter.uploads.Load(), meter.publications.Load()
	payload := filepath.Join(root, "payload")
	if os.WriteFile(payload, nil, 0600) != nil || os.Truncate(payload, int64(4096)*platform.MaxObjectSize+1) != nil {
		t.Fatal("sparse size fixture")
	}
	local("32 GiB")
	if os.Remove(payload) != nil {
		t.Fatal("sparse cleanup")
	}
	if os.Symlink("../private/key", payload) != nil {
		t.Fatal("link")
	}
	local("WORKSPACE_PATH_VIOLATION")
	if os.Remove(payload) != nil {
		t.Fatal("link cleanup")
	}
	many := filepath.Join(root, "many")
	if os.Mkdir(many, 0700) != nil {
		t.Fatal("many directory")
	}
	for i := range 10001 {
		if i == 4300 {
			local("1 MiB")
		}
		if os.WriteFile(filepath.Join(many, fmt.Sprintf("%06d", i)+strings.Repeat("q", 110)), nil, 0600) != nil {
			t.Fatal("names")
		}
	}
	local("10000 files")
	if meter.uploads.Load() != uploads || meter.publications.Load() != publications {
		t.Fatal("oversize input began transfer")
	}
	if os.Rename(many, filepath.Join(parent, "excluded")) != nil {
		t.Fatal("remove count fixture from root")
	}
	assertBase()

	var first int64
	tail := []byte("secondary")
	data := append(bytes.Repeat([]byte{0x53}, platform.MaxObjectSize), tail...)
	for index, scenario := range []string{"rewrite", "symlink", "inode", "hardlink", "link-swap", "directory", "root"} {
		body := data
		if index != 0 {
			body = []byte("new-" + scenario)
		}
		if os.WriteFile(payload, body, 0600) != nil {
			t.Fatal("payload")
		}
		aux := filepath.Join(parent, "outside-"+scenario)
		link := filepath.Join(root, "reference")
		if scenario == "link-swap" && os.Symlink("C:marker", link) != nil {
			t.Fatal("link precondition")
		}
		dir := filepath.Join(root, "folder")
		if scenario == "directory" && os.Mkdir(dir, 0700) != nil {
			t.Fatal("directory precondition")
		}
		done := make(chan error, 1)
		meter.changes <- func() error {
			err := func() error {
				switch scenario {
				case "rewrite":
					return os.WriteFile(payload, bytes.Repeat([]byte{0x7e}, len(data)), 0600)
				case "symlink":
					if err := os.Rename(payload, aux); err != nil {
						return err
					}
					return os.Symlink("../private/key", payload)
				case "inode":
					if err := os.Rename(payload, aux); err != nil {
						return err
					}
					return os.WriteFile(payload, body, 0600)
				case "hardlink":
					return os.Link(payload, aux)
				case "link-swap":
					if err := os.Rename(link, aux); err != nil {
						return err
					}
					return os.Symlink("C:marker", link)
				case "directory":
					if err := os.Rename(dir, aux); err != nil {
						return err
					}
					return os.Mkdir(dir, 0700)
				case "root":
					if err := os.Rename(root, aux); err != nil {
						return err
					}
					return os.Mkdir(root, 0700)
				}
				return fmt.Errorf("unknown scenario")
			}()
			done <- err
			return err
		}
		n, b := meter.count.Load(), meter.bytes.Load()
		expect := "local files changed"
		switch scenario {
		case "symlink":
			expect = "WORKSPACE_PATH_VIOLATION"
		case "hardlink", "root":
			expect = "local synchronization failed"
		}
		t.Logf("checking %s during transfer", scenario)
		local(expect)
		if len(done) != 1 || <-done != nil || meter.count.Load() != n+1 || meter.publications.Load() != publications {
			t.Fatalf("%s bypassed transfer fence", scenario)
		}
		if index == 0 {
			first = meter.bytes.Load() - b
		}
		if scenario == "root" {
			if os.Remove(root) != nil || os.Rename(aux, root) != nil {
				t.Fatal("restore pinned root")
			}
		}
		if scenario == "link-swap" && os.Remove(link) != nil || scenario == "directory" && os.Remove(dir) != nil {
			t.Fatal("restore entries")
		}
		if os.Remove(payload) != nil {
			t.Fatal("remove payload")
		}
		assertBase()
	}
	if first != platform.MaxObjectSize && first != int64(len(tail)) {
		t.Fatal("unexpected first chunk size")
	}
	if os.WriteFile(payload, data, 0600) != nil {
		t.Fatal("restore input")
	}
	before, n := meter.bytes.Load(), meter.count.Load()
	saved := local("")
	remaining := int64(len(data)) - first
	if saved[revision] == base || saved["uploaded_bytes"] != float64(remaining) || meter.bytes.Load()-before != remaining || meter.count.Load() != n+1 {
		t.Fatal("did not resume missing chunk alone")
	}
	local("STALE_VERSION")
	sourceBefore := get("/revisions/" + base + "/sources/" + source)
	if len(sourceBefore["files"].([]any)) != 1 {
		t.Fatal("historical source changed")
	}
	base = saved[revision].(string)
	before, n = meter.bytes.Load(), meter.count.Load()
	if res := local(""); res["unchanged"] != true || meter.bytes.Load() != before || meter.count.Load() != n {
		t.Fatal("unchanged upload")
	}
	if os.Remove(filepath.Join(objects, owner.TenantID, object(tail).SHA256)) != nil {
		t.Fatal("missing object fixture")
	}
	repaired := local("")
	if repaired[revision] != base || repaired["unchanged"] != true || repaired["uploaded_bytes"] != float64(len(tail)) || meter.bytes.Load()-before != int64(len(tail)) || meter.count.Load() != n+1 {
		t.Fatal("repair should preserve revision and resend only the missing chunk")
	}
	t.Logf("bytes initial=%d unchanged=0 first=%d resumed=%d repaired=%d, 7 changes prevented publication", len(original), first, remaining, len(tail))
}

func checkManifestPaths(t *testing.T, ctx context.Context, server *testServer, token, project, source, base string, version int) {
	t.Helper()
	_, other, err := server.Bootstrap(ctx, platform.NewID("outsider"), "Other", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	api := "/api/v1/projects/" + project
	key := func() string { return platform.NewID("case") }
	invalid := [][]platform.FileChange{
		{{Path: "../private/key", Delete: true}},
		{{Path: "/outside", Delete: true}},
		{{Path: "C:/private", Delete: true}},
		{{Path: "\\\\host\\share", Delete: true}},
		{{Path: "nested/../marker", Delete: true}},
		{{Path: "a\\b", Delete: true}},
		{{Path: ".GiT/config", Delete: true}},
		{{Path: "a", File: &platform.File{Path: "../private/key"}}},
		{{Path: "a", File: &platform.File{LinkTarget: "../private/key"}}},
		{{Path: "a", File: &platform.File{LinkTarget: "/private/key"}}},
		{{Path: "a", File: &platform.File{LinkTarget: "C:/outside"}}},
		{{Path: "a", File: &platform.File{LinkTarget: ".git/config"}}},
		{{Path: "a", File: &platform.File{LinkTarget: "b"}}, {Path: "b", File: &platform.File{LinkTarget: "a"}}},
		{{Path: "dir/jump", File: &platform.File{LinkTarget: ".."}}, {Path: "a", File: &platform.File{LinkTarget: "dir/jump/../outside"}}},
	}
	ws := requestJSON(t, server, "POST", "/api/v1/workspaces", token, key(), 0, map[string]string{"project_id": project, "name": "Transfer", "base_revision": base}, 201)
	wid := ws["workspace_id"].(string)
	workspace := "/api/v1/workspaces/" + wid
	lease := requestJSON(t, server, "POST", workspace+"/lease", token, key(), 0, map[string]int{"ttl_seconds": 300}, 200)
	fence := platform.WriteFence{LeaseID: lease["lease_id"].(string), Epoch: int64(lease["fencing_epoch"].(float64))}
	for i, bad := range invalid {
		sync := platform.SyncSource{SourceID: source, SourceType: "directory", MountPath: ".", BaseRevisionID: &base, Changes: bad}
		edit := platform.WorkspaceEdit{WriteFence: fence, ExpectedGeneration: int(ws["current_generation"].(float64)), Changes: bad}
		if i == 0 {
			requestJSON(t, server, "POST", api+"/sync", other, key(), version, sync, 404)
			requestJSON(t, server, "PATCH", workspace+"/files", other, key(), 0, edit, 404)
		}
		const violation = "WORKSPACE_PATH_VIOLATION"
		if got := requestJSON(t, server, "POST", api+"/sync", token, key(), version, sync, 400); got["code"] != violation {
			t.Fatalf("sync case %d returned %v", i, got["code"])
		}
		if got := requestJSON(t, server, "PATCH", workspace+"/files", token, key(), 0, edit, 400); got["code"] != violation {
			t.Fatalf("workspace case %d returned %v", i, got["code"])
		}
	}
	authorized := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	outsider := connectMCP(t, ctx, mcpHTTP(server, other), mcpapi.LegacyProtocol)
	p, w := map[string]any{"project_id": project}, map[string]any{"workspace_id": wid}
	if callMCP(t, ctx, authorized, "project_get", p, "ok", "")["project_revision_manifest_id"] != base || callMCP(t, ctx, authorized, "workspace_get", w, "ok", "")["current_generation"] != ws["current_generation"] {
		t.Fatal("rejected manifests changed project or workspace")
	}
	callMCP(t, ctx, outsider, "workspace_get", w, "error", "NOT_FOUND")
	callMCP(t, ctx, outsider, "project_get", p, "error", "NOT_FOUND")
	for _, n := range []int{1, 4097} {
		refs := make([]platform.ObjectRef, n)
		for i := range refs {
			refs[i] = object([]byte(fmt.Sprint(i)))
		}
		if n == 1 {
			refs[0].Size = platform.MaxObjectSize + 1
		}
		req := map[string]any{"project_id": project, "chunks": refs}
		if bad := requestJSON(t, server, "POST", "/api/v1/uploads", token, key(), 0, req, 400); bad["code"] != "INVALID_ARGUMENT" {
			t.Fatal("invalid chunk declaration")
		}
	}
	t.Logf("GIT-031: %d violations on both source and workspace, no revision/generation change", len(invalid))
}
