package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/guestarchive"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type protectedFileGuest struct {
	*taskGuestFixture
	root *os.Root
}

func (f *protectedFileGuest) ReadFile(ctx context.Context, ref runtime.Ref, name string, offset, limit int) (runtime.GuestFile, error) {
	if _, err := f.Get(ctx, ref); err != nil {
		return runtime.GuestFile{}, err
	}
	data, err := guestarchive.ReadGuestFile(f.root, name)
	if err != nil {
		return runtime.GuestFile{}, &runtime.Error{Code: "GUEST_FILE_UNAVAILABLE", Message: "Unsafe Guest file.", Status: 422}
	}
	start := min(offset, len(data))
	end := min(start+limit, len(data))
	return runtime.GuestFile{Path: name, Content: data[start:end], Truncated: end < len(data), SHA256: object(data).SHA256, Size: int64(len(data))}, nil
}

func (f *protectedFileGuest) WriteFile(ctx context.Context, ref runtime.Ref, name, tag string, expected *string, data []byte) (runtime.GuestFile, error) {
	if _, err := f.Get(ctx, ref); err != nil {
		return runtime.GuestFile{}, err
	}
	if !guestarchive.ValidDigest(tag) {
		return runtime.GuestFile{}, errors.New("missing receipt identity")
	}
	if err := guestarchive.ReplaceGuestFile(f.root, name, data, expected, -1); err != nil {
		return runtime.GuestFile{}, &runtime.Error{Code: "SYNC_CONFLICT", Message: "Guest file changed.", Status: 409}
	}
	return runtime.GuestFile{Path: name, Size: int64(len(data)), SHA256: object(data).SHA256}, nil
}

func verifiedFileUpload(t *testing.T, server *testServer, token, project, key string, data []byte) string {
	t.Helper()
	ref := object(data)
	plan := requestJSON(t, server, "POST", "/api/v1/uploads", token, key+"-plan", 0, map[string]any{"project_id": project, "chunks": []platform.ObjectRef{ref}}, 201)
	id := plan["upload_id"].(string)
	base := "/api/v1/uploads/" + id
	if len(plan["missing_chunks"].([]any)) > 0 {
		requestJSON(t, server, "POST", base+"/complete", token, key+"-complete", 0, map[string]any{}, 409)
		rawRequest(t, server, "PUT", base+"/chunks/0", token, data, 204).Body.Close()
	}
	receipt := requestJSON(t, server, "POST", base+"/complete", token, key+"-complete", 0, map[string]any{}, 200)
	if receipt["artifact_id"] != id || receipt["sha256"] != ref.SHA256 || receipt["size_bytes"] != float64(len(data)) || receipt["expires_at"] == nil {
		t.Fatal("file receipt changed digest, ownership or size")
	}
	return id
}

func exerciseGuestTransfers(t *testing.T, ctx context.Context, server *testServer, client *mcp.ClientSession, token, foreign, project, id string, legacy bool) string {
	t.Helper()
	data := bytes.Repeat([]byte{0, 1, 2, 0xef, 0xfe, 0x7f, 0xff, 0x24}, 160*1024)
	ref := object(data)
	artifact := verifiedFileUpload(t, server, token, project, "file-1", data)
	const path = "transfer-保护.bin"
	box := "/api/v1/sandboxes/" + id
	files := box + "/files"
	export := map[string]any{"sandbox_id": id, "path": path}
	upload := map[string]any{"sandbox_id": id, "path": path, "artifact_id": artifact, "expected_sha256": nil, "idempotency_key": "upload-transfer"}
	if legacy {
		callMCP(t, ctx, client, "sandbox_read_file", export, "error", "UNSUPPORTED_CAPABILITY")
		callMCP(t, ctx, client, "sandbox_download_file", export, "error", "UNSUPPORTED_CAPABILITY")
		callMCP(t, ctx, client, "sandbox_upload_file", upload, "error", "UNSUPPORTED_CAPABILITY")
		t.Log("older helper refused protected inline and artifact operations")
		return artifact
	}
	op := callMCP(t, ctx, client, "sandbox_upload_file", upload, "ok", "")
	body := map[string]any{"path": path, "artifact_id": artifact, "expected_sha256": nil}
	replay := requestJSON(t, server, "POST", files+"/upload", token, "upload-transfer", 0, body, 200)
	if op["operation_id"] != replay["operation_id"] || op["state"] != "succeeded" {
		t.Fatal("cross-protocol replay did not return the original operation")
	}
	requestJSON(t, server, "POST", files+"/upload", token, "create-only", 0, body, 409)
	requestJSON(t, server, "POST", files+"/upload", foreign, "upload-transfer", 0, body, 404)
	requestJSON(t, server, "POST", files+"/upload", token, "stale-version", 1, body, 409)
	requestJSON(t, server, "POST", files+"/download", token, "", 0, map[string]any{"path": path, "max_bytes": 1}, 422)
	out := callMCP(t, ctx, client, "sandbox_download_file", export, "ok", "")
	if out["sha256"] != ref.SHA256 || out["content"] != nil || out["size_bytes"] != float64(ref.Size) {
		t.Fatal("download did not return a verified non-inline receipt")
	}
	repeat := requestJSON(t, server, "POST", files+"/download", token, "", 0, map[string]any{"path": path}, 200)
	if repeat["artifact_id"] != out["artifact_id"] || repeat["expires_at"] != out["expires_at"] {
		t.Fatal("retry extended the expiry or duplicated the file")
	}
	download := files + "/downloads/" + out["artifact_id"].(string)
	rawRequest(t, server, "GET", download, foreign, nil, 404).Body.Close()
	response := rawRequest(t, server, "GET", download, token, nil, 200)
	got, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || !bytes.Equal(data, got) || response.Header.Get("Content-Digest") == "" || response.Header.Get("Content-Type") != "application/octet-stream" ||
		!strings.Contains(response.Header.Get("Content-Disposition"), "attachment") || !strings.Contains(response.Header.Get("Cache-Control"), "no-store") {
		t.Fatal("attachment security headers or binary bytes failed validation")
	}
	if _, err := client.ReadResource(ctx, &mcp.ReadResourceParams{URI: out["download_uri"].(string)}); err == nil {
		t.Fatal("oversized MCP resource was inlined")
	}
	replacement := []byte("small replacement")
	next := verifiedFileUpload(t, server, token, project, "file-2", replacement)
	body["artifact_id"] = next
	body["expected_sha256"] = strings.Repeat("0", 64)
	requestJSON(t, server, "POST", files+"/upload", token, "stale-file", 0, body, 409)
	body["expected_sha256"] = ref.SHA256
	requestJSON(t, server, "POST", files+"/upload", token, "upload-transfer", 0, body, 409)
	requestJSON(t, server, "POST", files+"/upload", token, "replace-file", 0, body, 200)
	replaced := callMCP(t, ctx, client, "sandbox_download_file", export, "ok", "")
	small, err := client.ReadResource(ctx, &mcp.ReadResourceParams{URI: replaced["download_uri"].(string)})
	if err != nil || len(small.Contents) != 1 || !bytes.Equal(small.Contents[0].Blob, replacement) {
		t.Fatal("small MCP resource does not match the CAS replacement")
	}
	t.Logf("MCP + REST transfer verified bytes=%d sha256=%s, CAS, replay, bound download, size cap", ref.Size, ref.SHA256)
	return artifact
}

func TestPostgresGuestTransfer(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("transfers"), "Private transfer", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, foreign, err := server.Bootstrap(ctx, platform.NewID("outside"), "Other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	fixture := &protectedFileGuest{taskGuestFixture: &taskGuestFixture{instances: make(map[string]runtime.Instance)}, root: root}
	digest := "sha256:" + strings.Repeat("a", 64)
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "file-fixture",
		TemplateRevisionID: "file-template", BuildRef: digest, BuildMarkerSHA256: strings.Repeat("c", 64), Provider: fixture,
		CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: digest, RootFSDigest: digest,
			GuestAgentDigest: "sha256:" + taskGuestDigest, FirecrackerVersion: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "Transfers"}, 201)["project_id"].(string)
	op := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "seed", 0, map[string]any{"project_id": project, "template_id": "file-template"}, 202)
	requireRuntimeOperation(t, server, token, op)
	id := op["resource_id"].(string)
	files := "/api/v1/sandboxes/" + id + "/files"
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	artifact := exerciseGuestTransfers(t, ctx, server, client, token, foreign, project, id, false)
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	other := requestJSON(t, server, "POST", "/api/v1/users", token, "other", 0, map[string]any{"name": "Editor", "role": "member"}, 201)["user_id"].(string)
	if _, err := db.Exec(ctx, `INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,'editor')`, owner.TenantID, project, other); err != nil {
		t.Fatal(err)
	}
	const path = "transfer-保护.bin"
	body := map[string]any{"path": path, "artifact_id": artifact, "expected_sha256": nil}
	active := requestJSON(t, server, "POST", files+"/download", token, "", 0, map[string]any{"path": path}, 200)
	download := files + "/downloads/" + active["artifact_id"].(string)
	for _, user := range []string{owner.UserID, other} {
		alt := requestJSON(t, server, "POST", "/api/v1/api-keys", token, "another-"+user, 0, map[string]any{"user_id": user, "name": "Second", "expires_at": time.Now().Add(20 * time.Minute)}, 201)["token"].(string)
		rawRequest(t, server, "GET", download, alt, nil, 404).Body.Close()
		requestJSON(t, server, "POST", "/api/v1/uploads/"+artifact+"/complete", alt, "complete-retry", 0, map[string]any{}, 404)
		requestJSON(t, server, "POST", files+"/upload", alt, "upload-transfer", 0, body, 404)
		otherClient := connectMCP(t, ctx, mcpHTTP(server, alt), mcpapi.ModernProtocol)
		_, err := otherClient.ReadResource(ctx, &mcp.ReadResourceParams{URI: active["download_uri"].(string)})
		checkMCPDenied(t, err)
	}
	if err := root.Link(path, "alias"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink(path, "symbolic"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alias", "symbolic"} {
		requestJSON(t, server, "GET", files+"?path="+name, token, "", 0, nil, 422)
		requestJSON(t, server, "POST", files+"/download", token, "", 0, map[string]any{"path": name}, 422)
		requestJSON(t, server, "POST", files+"/upload", token, "no-link-"+name, 0, map[string]any{"path": name, "artifact_id": artifact, "expected_sha256": active["sha256"]}, 409)
	}
	requestJSON(t, server, "GET", files+"?path=.ssh/key", token, "", 0, nil, 400)
	requestJSON(t, server, "PUT", files, token, "no-git", 0, map[string]any{"path": ".git/config", "encoding": "utf8", "content": "no", "expected_sha256": nil}, 400)
	if err := root.Remove("alias"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE runtime_file_exports SET digest=$3 WHERE tenant_id=$1 AND id=$2`, owner.TenantID, active["artifact_id"], strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	rawRequest(t, server, "GET", download, token, nil, 409).Body.Close()
	if _, err := db.Exec(ctx, `UPDATE runtime_file_exports SET expires_at=clock_timestamp() WHERE tenant_id=$1`, owner.TenantID); err != nil {
		t.Fatal(err)
	}
	rawRequest(t, server, "GET", download, token, nil, 404).Body.Close()
	if _, err := db.Exec(ctx, `UPDATE uploads SET expires_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`, owner.TenantID, artifact); err != nil {
		t.Fatal(err)
	}
	requestJSON(t, server, "POST", files+"/upload", token, "upload-transfer", 0, body, 404)
	if _, err := db.Exec(ctx, `UPDATE tenants SET object_quota_bytes=0 WHERE id=$1`, owner.TenantID); err != nil {
		t.Fatal(err)
	}
	requestJSON(t, server, "POST", files+"/download", token, "", 0, map[string]any{"path": path}, 429)
	if found, err := root.ReadFile(path); err != nil || string(found) != "small replacement" {
		t.Fatal("a rejected request changed target contents")
	}
	var total int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM operations WHERE tenant_id=$1 AND kind='sandbox.file.upload'`, owner.TenantID).Scan(&total); err != nil || total != 2 {
		t.Fatalf("wrong completed operation count %d", total)
	}
	cleanup := runFixtureWorker(ctx, server.Service)
	defer cleanup()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if err := db.QueryRow(ctx, `SELECT count(*) FROM runtime_file_exports WHERE tenant_id=$1`, owner.TenantID).Scan(&total); err != nil {
			t.Fatal(err)
		}
		if total == 0 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if total != 0 {
		t.Fatal("expired Guest files remain charged to the tenant")
	}
	t.Log("negative transfer checks passed, expired records reclaimed, two durable operations")
}
