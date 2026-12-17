package httpapi

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"runisle/contracts"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func object(raw []byte) platform.ObjectRef {
	digest := sha256.Sum256(raw)
	return platform.ObjectRef{SHA256: hex.EncodeToString(digest[:]), Size: int64(len(raw))}
}

func TestPostgresStorageQuotaReservesBeforeReadingBody(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	registry, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "objects")
	server := startTestServer(t, ctx, dsn, registry, false, dir)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("quota"), "Storage quota", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	requestJSON(t, server, "PATCH", "/api/v1/tenants/"+owner.TenantID, token, "byte-limit", 1, map[string]int{"object_quota_bytes": 4}, 200)
	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "quota-project", 0, map[string]string{"name": "Quota"}, 201)
	data := []byte{0, 1, 2, 3}
	other := []byte{4, 5, 6, 7}
	upload := requestJSON(t, server, "POST", "/api/v1/uploads", token, "quota-upload", 0,
		map[string]any{"project_id": project["project_id"], "chunks": []platform.ObjectRef{object(data), object(other)}}, 201)
	path := "/api/v1/uploads/" + upload["upload_id"].(string) + "/chunks/"
	reader, writer := io.Pipe()
	defer writer.Close()
	req, err := http.NewRequestWithContext(ctx, "PUT", server.URL+path+"0", reader)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(data))
	req.Header.Set("Authorization", "Bearer "+token)
	result := make(chan int, 1)
	go func() {
		res, err := server.Client().Do(req)
		if err != nil {
			result <- 0
			return
		}
		res.Body.Close()
		result <- res.StatusCode
	}()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var reserved int64
	for attempt := 0; attempt < 60; attempt++ {
		if err := pool.QueryRow(ctx, `SELECT COALESCE(sum(size_bytes),0) FROM object_upload_reservations WHERE tenant_id=$1`, owner.TenantID).Scan(&reserved); err != nil {
			t.Fatal(err)
		}
		if reserved == 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if reserved != 4 {
		t.Fatal("quota budget was not reserved before server-side body processing")
	}
	rawRequest(t, server, "PUT", path+"1", token, other, 429).Body.Close()
	if _, err := writer.Write(other); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	if status := <-result; status != 400 {
		t.Fatalf("invalid first upload: status %d", status)
	}
	rawRequest(t, server, "PUT", path+"1", token, other, 204).Body.Close()
	rawRequest(t, server, "PUT", path+"0", token, data, 429).Body.Close()
	rawRequest(t, server, "PUT", path+"1", token, other, 204).Body.Close()
	if err := os.Remove(filepath.Join(dir, owner.TenantID, object(other).SHA256)); err != nil {
		t.Fatal(err)
	}
	rawRequest(t, server, "PUT", path+"1", token, other, 204).Body.Close()
}

func rawRequest(t *testing.T, server *testServer, method, path, token string, payload []byte, status int) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, server.URL+path, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != status {
		res.Body.Close()
		t.Fatalf("%s %s: want %d, got %d (request %s)", method, path, status, res.StatusCode, res.Header.Get("X-Request-ID"))
	}
	return res
}

func TestPostgresWorkspaceStorageHTTP(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	registry, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "objects")
	server := startTestServer(t, ctx, dsn, registry, false, dir)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("storage"), "Storage", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("storage"), "Other", "Other owner")
	if err != nil {
		t.Fatal(err)
	}
	projects := "/api/v1/projects"
	uploads := "/api/v1/uploads"
	workspaces := "/api/v1/workspaces"
	project := requestJSON(t, server, "POST", projects, token, "create", 0, map[string]string{"name": "Storage"}, 201)
	projectID := project["project_id"].(string)
	projectURL := projects + "/" + projectID
	base := project["project_revision_manifest_id"].(string)
	firstRaw, secondRaw := []byte{0, 1, 2, 3}, []byte("a script\n")
	first, second := object(firstRaw), object(secondRaw)
	begin := map[string]any{"project_id": projectID, "chunks": []platform.ObjectRef{first, second}}
	upload := requestJSON(t, server, "POST", uploads, token, "upload", 0, begin, 201)
	uploadURL := uploads + "/" + upload["upload_id"].(string)
	requestJSON(t, server, "GET", uploadURL, outsider, "", 0, nil, 404)
	rawRequest(t, server, "PUT", uploadURL+"/chunks/0", token, []byte{1, 2, 3, 4}, 400).Body.Close()
	rawRequest(t, server, "PUT", uploadURL+"/chunks/0", token, firstRaw, 204).Body.Close()
	firstBlob := filepath.Join(dir, owner.TenantID, first.SHA256)
	linkFixture := firstBlob + ".fixture"
	if err := os.Rename(firstBlob, linkFixture); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(linkFixture), firstBlob); err != nil {
		t.Fatal(err)
	}
	if failed := requestJSON(t, server, "GET", uploadURL, token, "", 0, nil, 200); failed["required_upload_bytes"] != float64(first.Size+second.Size) {
		t.Fatal("a symlink was treated as a verified content object")
	}
	if err := os.Remove(firstBlob); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(linkFixture, firstBlob); err != nil {
		t.Fatal(err)
	}
	beforeReplay, err := os.Stat(firstBlob)
	if err != nil {
		t.Fatal(err)
	}
	rawRequest(t, server, "PUT", uploadURL+"/chunks/0", token, firstRaw, 204).Body.Close()
	rawRequest(t, server, "PUT", uploadURL+"/chunks/0", token, []byte{1, 2, 3, 4}, 400).Body.Close()
	afterReplay, err := os.Stat(firstBlob)
	if err != nil || !os.SameFile(beforeReplay, afterReplay) {
		t.Fatal("successful replay replaced an already verified object")
	}
	remaining := requestJSON(t, server, "GET", uploadURL, token, "", 0, nil, 200)
	if remaining["required_upload_bytes"] != float64(second.Size) || len(remaining["missing_chunks"].([]any)) != 1 {
		t.Fatal("upload status did not retain only the missing content")
	}
	inputA := platform.SyncSource{SourceType: "directory", Name: "Application", MountPath: "app", BaseRevisionID: &base,
		Changes: []platform.FileChange{{Path: "数据.bin", File: &platform.File{SHA256: first.SHA256, Size: first.Size, Mode: 0644}}}}
	a := requestJSON(t, server, "POST", projectURL+"/sync", token, "source-a", 1, inputA, 201)
	baseA := a["project_revision_manifest_id"].(string)
	combined := append(append([]byte{}, firstRaw...), secondRaw...)
	full := object(combined)
	inputB := platform.SyncSource{SourceType: "test_suite", Name: "Tests", MountPath: "tests", BaseRevisionID: &baseA,
		Changes: []platform.FileChange{{Path: "test", File: &platform.File{SHA256: full.SHA256, Size: full.Size, Mode: 0755, Chunks: []platform.ObjectRef{first, second}}}}}
	missing := requestJSON(t, server, "POST", projectURL+"/sync", token, "source-b", 2, inputB, 409)
	if missing["code"] != "NEEDS_SYNC" {
		t.Fatalf("unexpected error: %v", missing["code"])
	}
	stillA := requestJSON(t, server, "GET", projectURL, token, "", 0, nil, 200)
	if stillA["project_revision_manifest_id"] != baseA {
		t.Fatal("failed sync replaced the prior revision")
	}
	rawRequest(t, server, "PUT", uploadURL+"/chunks/1", token, secondRaw, 204).Body.Close()
	if err := os.WriteFile(firstBlob, []byte{1, 2, 3, 4}, 0600); err != nil {
		t.Fatal(err)
	}
	replayed := requestJSON(t, server, "POST", uploads, token, "upload", 0, begin, 201)
	if replayed["upload_id"] != upload["upload_id"] || replayed["required_upload_bytes"] != float64(first.Size) {
		t.Fatal("idempotent upload plan did not report the corrupt object's current state")
	}
	// A new source that doesn't use the damaged chunk still cannot publish the aggregate.
	separate := inputB
	separate.Changes = []platform.FileChange{{Path: "test", File: &platform.File{SHA256: second.SHA256, Size: second.Size, Mode: 0755}}}
	if failed := requestJSON(t, server, "POST", projectURL+"/sync", token, "publish-damaged-base", 2, separate, 409); failed["code"] != "NEEDS_SYNC" {
		t.Fatal("aggregate commit accepted a corrupt source or returned the wrong error")
	}
	rawRequest(t, server, "PUT", uploadURL+"/chunks/0", token, firstRaw, 204).Body.Close()
	readyUpload := requestJSON(t, server, "POST", uploads, token, "resume-new", 0, begin, 201)
	if readyUpload["required_upload_bytes"] != float64(0) {
		t.Fatal("unchanged project chunks were requested again")
	}
	b := requestJSON(t, server, "POST", projectURL+"/sync", token, "source-b", 2, inputB, 201)
	baseB := b["project_revision_manifest_id"].(string)
	if len(b["items"].([]any)) != 2 {
		t.Fatal("second source lost the existing project inputs")
	}
	requestJSON(t, server, "POST", projectURL+"/sync", token, "stale", 3, inputB, 409)
	ws := requestJSON(t, server, "POST", workspaces, token, "workspace", 0,
		map[string]string{"name": "Editor", "project_id": projectID, "base_revision": baseB}, 201)
	wsURL := workspaces + "/" + ws["workspace_id"].(string)
	requestJSON(t, server, "GET", wsURL, outsider, "", 0, nil, 404)
	lease := requestJSON(t, server, "POST", wsURL+"/lease", token, "lease-one", 0, map[string]int{"ttl_seconds": 300}, 200)
	firstFence := platform.WriteFence{LeaseID: lease["lease_id"].(string), Epoch: int64(lease["fencing_epoch"].(float64))}
	requestJSON(t, server, "POST", wsURL+"/lease", token, "other-writer", 0, map[string]int{"ttl_seconds": 300}, 409)
	invalidLink := platform.WorkspaceEdit{WriteFence: firstFence, Changes: []platform.FileChange{{Path: "escape", File: &platform.File{LinkTarget: "../outside", Mode: 0777}}}}
	requestJSON(t, server, "PATCH", wsURL+"/files", token, "invalid-link", 0, invalidLink, 400)
	for _, edits := range [][]platform.FileChange{
		{
			{Path: "tests/deep/jump", File: &platform.File{LinkTarget: "../..", Mode: 0777}},
			{Path: "tests/unsafe", File: &platform.File{LinkTarget: "deep/jump/../../inert", Mode: 0777}},
		},
		{{Path: "tests/cycle", File: &platform.File{LinkTarget: "cycle", Mode: 0777}}},
		{{Path: "tests/not-directory", File: &platform.File{LinkTarget: "test/file", Mode: 0777}}},
	} {
		rejected := platform.WorkspaceEdit{WriteFence: firstFence, Changes: edits}
		requestJSON(t, server, "PATCH", wsURL+"/files", token, platform.NewID("bad-link"), 0, rejected, 400)
	}
	edit := platform.WorkspaceEdit{WriteFence: firstFence, Changes: []platform.FileChange{{Path: "app/数据.bin", Delete: true},
		{Path: "tests/link", File: &platform.File{LinkTarget: "test", Mode: 0777}}}}
	edited := requestJSON(t, server, "PATCH", wsURL+"/files", token, "edit", 0, edit, 200)
	version := int(edited["version"].(float64))
	diff := requestJSON(t, server, "GET", wsURL+"/diff", token, "", 0, nil, 200)
	if edited["dirty_state"] != "dirty" || len(diff["changed_files"].([]any)) != 1 || len(diff["deleted_files"].([]any)) != 1 {
		t.Fatal("manifest diff did not preserve both new link and deletion")
	}
	requestJSON(t, server, "POST", wsURL+"/checkpoints", token, "requires-verified-replication", version, map[string]string{"target_durability": "replicated"}, 422)
	checkpointInput := map[string]any{"target_durability": "host_local", "writer": firstFence}
	checkpoint := requestJSON(t, server, "POST", wsURL+"/checkpoints", token, "save", version, checkpointInput, 201)
	cpID := checkpoint["checkpoint_id"].(string)
	checkURL := wsURL + "/storage?checkpoint_id=" + cpID
	meta := requestJSON(t, server, "GET", wsURL+"/storage", token, "", 0, nil, 200)
	if meta["attachment_state"] != "writer_lease" || meta["recovery_state"] != "unchecked" || meta["storage_ref"] == nil ||
		meta["durability_scope"] != "host_local" || meta["verified_bytes"] != nil || meta["checked_at"] != nil {
		t.Fatal("storage metadata fabricated a checkpoint verification or attachment")
	}
	requestJSON(t, server, "GET", checkURL, outsider, "", 0, nil, 404)
	requestJSON(t, server, "GET", wsURL+"/storage?checkpoint_id=absent", token, "", 0, nil, 404)
	requestJSON(t, server, "GET", checkURL+"&checkpoint_id="+cpID, token, "", 0, nil, 400)
	requestJSON(t, server, "GET", wsURL+"/storage?checkpoint_id=", token, "", 0, nil, 400)
	inspect := func(want string) {
		t.Helper()
		data := requestJSON(t, server, "GET", checkURL, token, "", 0, nil, 200)
		if data["storage_ref"] != meta["storage_ref"] || data["recovery_state"] != want {
			t.Fatalf("checkpoint recovery: wanted %s, got %v", want, data["recovery_state"])
		}
		if want == "verified" {
			if data["verified_bytes"] != float64(full.Size) || data["verified_manifest_digest"] != checkpoint["manifest_digest"] || data["checked_at"] == nil {
				t.Fatal("missing verification evidence")
			}
		} else if data["verified_bytes"] != nil || data["verified_manifest_digest"] != nil {
			t.Fatal("a damaged checkpoint reported proof")
		}
	}
	inspect("verified")
	if err := os.Link(firstBlob, firstBlob+".other"); err != nil {
		t.Fatal(err)
	}
	inspect("damaged")
	if err := os.Remove(firstBlob + ".other"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(firstBlob, 0644); err != nil {
		t.Fatal(err)
	}
	inspect("damaged")
	if err := os.Chmod(firstBlob, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(firstBlob, []byte{3, 2, 1, 0}, 0600); err != nil {
		t.Fatal(err)
	}
	inspect("damaged")
	if err := os.WriteFile(firstBlob, firstRaw, 0600); err != nil {
		t.Fatal(err)
	}
	inspect("verified")
	if checkpoint["durability"] != "saved_local" || checkpoint["checkpoint_generation"] != float64(1) {
		t.Fatal("checkpoint durability and generation mismatch")
	}
	released := requestJSON(t, server, "DELETE", wsURL+"/lease", token, "release", 0, firstFence, 200)
	nextLease := requestJSON(t, server, "POST", wsURL+"/lease", token, "lease-two", 0, map[string]int{"ttl_seconds": 300}, 200)
	if nextLease["fencing_epoch"].(float64) <= released["fencing_epoch"].(float64) {
		t.Fatal("writer epoch did not increase")
	}
	secondFence := platform.WriteFence{LeaseID: nextLease["lease_id"].(string), Epoch: int64(nextLease["fencing_epoch"].(float64))}
	edit.ExpectedGeneration = 1
	requestJSON(t, server, "PATCH", wsURL+"/files", token, "late-write", 0, edit, 409)
	current := requestJSON(t, server, "GET", wsURL+"/status", token, "", 0, nil, 200)
	if current["last_checkpoint_id"] != cpID || current["current_generation"] != float64(1) {
		t.Fatal("late write changed the existing checkpoint or workspace")
	}
	// Verify a failed save and restore cannot supersede the last known snapshot.
	blob := filepath.Join(dir, owner.TenantID, second.SHA256)
	if err := os.Rename(blob, blob+".missing"); err != nil {
		t.Fatal(err)
	}
	inspect("damaged")
	endpoint, err := mcpapi.HTTP(server.Service, registry, slog.New(slog.NewTextHandler(io.Discard, nil)), testMCPOrigin)
	if err != nil {
		t.Fatal(err)
	}
	wire := httptest.NewServer(endpoint)
	defer wire.Close()
	client := connectMCP(t, ctx, mcpHTTP(&testServer{wire, server.Service}, token), mcpapi.ModernProtocol)
	status := callMCP(t, ctx, client, "workspace_status", map[string]any{"workspace_id": ws["workspace_id"]}, "ok", "")
	if status["last_checkpoint_id"] != cpID || status["state"] != "recovery_damaged" || status["durability"] != "none" {
		t.Fatal("missing objects were reported as recoverable")
	}
	version = int(current["version"].(float64))
	archiveRequest := []byte(fmt.Sprintf(`{"checkpoint_id":%q,"format":"tar"}`, cpID))
	exportFailure := rawRequest(t, server, "POST", wsURL+"/exports", token, archiveRequest, 500)
	if exportFailure.Header.Get("Content-Digest") != "" || exportFailure.Header.Get("Content-Type") == "application/x-tar" {
		t.Fatal("failed staging already committed an archive response")
	}
	exportFailure.Body.Close()
	requestJSON(t, server, "POST", wsURL+"/checkpoints", token, "failed-save", version,
		map[string]any{"target_durability": "host_local", "writer": secondFence}, 500)
	restoreInput := map[string]string{"checkpoint_id": cpID, "name": "Recovered"}
	requestJSON(t, server, "POST", wsURL+"/restore", token, "restore", version, restoreInput, 500)
	failed := requestJSON(t, server, "GET", wsURL, token, "", 0, nil, 200)
	if failed["last_checkpoint_id"] != cpID {
		t.Fatal("failed restore changed the saved checkpoint")
	}
	if err := os.Rename(blob+".missing", blob); err != nil {
		t.Fatal(err)
	}
	server.Server.Close()
	restarted := startTestServer(t, ctx, dsn, registry, false, dir)
	recovery := requestJSON(t, restarted, "GET", checkURL, token, "", 0, nil, 200)
	if recovery["recovery_state"] != "verified" || recovery["storage_ref"] != meta["storage_ref"] {
		t.Fatal("a service restart lost local recovery evidence")
	}
	restored := requestJSON(t, restarted, "POST", wsURL+"/restore", token, "restore", version, restoreInput, 201)
	if restored["workspace_id"] == ws["workspace_id"] || restored["dirty_state"] != "dirty" || restored["durability"] != "saved_local" {
		t.Fatal("restore did not produce a separate saved workspace")
	}
	archiveBody := []byte(fmt.Sprintf(`{"checkpoint_id":%q,"format":"tar"}`, restored["last_checkpoint_id"]))
	res := rawRequest(t, restarted, "POST", workspaces+"/"+restored["workspace_id"].(string)+"/exports", token, archiveBody, 200)
	defer res.Body.Close()
	sent, err := io.ReadAll(res.Body)
	archiveDigest := sha256.Sum256(sent)
	if err != nil || res.ContentLength != int64(len(sent)) || res.Header.Get("Content-Digest") != "sha-256=:"+base64.StdEncoding.EncodeToString(archiveDigest[:])+":" ||
		res.Header.Get("X-Workspace-Manifest-Digest") != checkpoint["manifest_digest"] {
		t.Fatalf("prepared archive is invalid: %v", err)
	}
	archive := tar.NewReader(bytes.NewReader(sent))
	link, err := archive.Next()
	if err != nil || link.Name != "tests/link" || link.Linkname != "test" || link.Typeflag != tar.TypeSymlink {
		t.Fatalf("archive lost link metadata: %v", err)
	}
	entry, err := archive.Next()
	if err != nil || entry.Name != "tests/test" || entry.Mode != 0755 {
		t.Fatalf("archive lost executable metadata: %v", err)
	}
	got, err := io.ReadAll(archive)
	if err != nil || !bytes.Equal(got, combined) {
		t.Fatalf("restored file differs from stored bytes: %v", err)
	}
	if _, err := archive.Next(); err != io.EOF {
		t.Fatalf("the deleted file reappeared in archive: %v", err)
	}
}
