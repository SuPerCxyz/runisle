package httpapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type savedFileFixture struct{ *protectedFileGuest }

func (f *savedFileFixture) Kill(ctx context.Context, ref runtime.Ref) error {
	instance, err := f.Get(ctx, ref)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	instance.State = "stopped"
	f.instances[ref.ID] = instance
	return nil
}

func TestPostgresSavedArtifact(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, admin, err := server.Bootstrap(ctx, platform.NewID("save"), "Artifacts", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, foreign, err := server.Bootstrap(ctx, platform.NewID("outside"), "Outside", "Other")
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
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "artifact-host", TemplateRevisionID: "artifact-template", BuildRef: digest, BuildMarkerSHA256: strings.Repeat("c", 64), Provider: &savedFileFixture{fixture}, CatalogArtifact: platform.PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: digest, RootFSDigest: digest, GuestAgentDigest: "sha256:" + taskGuestDigest, FirecrackerVersion: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	sql := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", admin, "project", 0, map[string]any{"name": "Files"}, 201)["project_id"].(string)
	member := requestJSON(t, server, "POST", "/api/v1/users", admin, "member", 0, map[string]any{"name": "Editor", "role": "member"}, 201)["user_id"].(string)
	sql("INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,'editor')", owner.TenantID, project, member)
	issue := func(key string) string {
		return requestJSON(t, server, "POST", "/api/v1/api-keys", admin, key, 0, map[string]any{"user_id": member, "name": key, "expires_at": time.Now().Add(time.Hour)}, 201)["token"].(string)
	}
	token, alt := issue("first"), issue("second")
	op := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "seed", 0, map[string]any{"project_id": project, "template_id": "artifact-template"}, 202)
	requireRuntimeOperation(t, server, token, op)
	box := op["resource_id"].(string)
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	second := connectMCP(t, ctx, mcpHTTP(server, alt), mcpapi.LegacyProtocol)
	write := func(name string, b []byte) {
		t.Helper()
		if err := root.WriteFile(name, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	blob := bytes.Repeat([]byte{0xff, 0, 32, 3}, 2<<20)
	write("out.bin", blob)
	write("empty.bin", nil)
	base := "/api/v1/sandboxes/" + box + "/artifacts"
	list := "/api/v1/sandbox-artifacts"
	body := func(p string) map[string]any { return map[string]any{"path": p} }
	out := callMCP(t, ctx, client, "sandbox_artifact_save", map[string]any{"sandbox_id": box, "path": "out.bin", "idempotency_key": "save"}, "ok", "")
	id := out["artifact_id"].(string)
	if out["sha256"] != object(blob).SHA256 || out["size_bytes"] != float64(len(blob)) {
		t.Fatal("incorrect manifest")
	}
	if _, present := out["expires_at"]; !present || out["expires_at"] != nil {
		t.Fatal("completed artifact was not permanent")
	}
	write("out.bin", []byte("new"))
	if again := requestJSON(t, server, "POST", base, alt, "save", 0, body("out.bin"), 201); again["artifact_id"] != id {
		t.Fatal("replay changed object")
	}
	requestJSON(t, server, "POST", base, token, "save", 0, body("empty.bin"), 409)
	requestJSON(t, server, "POST", base, token, "escape", 0, body("../bad"), 400)
	write("big", append(blob, 0))
	requestJSON(t, server, "POST", base, token, "large", 0, body("big"), 422)
	sql("UPDATE tenants SET object_quota_bytes=1 WHERE id=$1", owner.TenantID)
	if independent := requestJSON(t, server, "POST", base, token, "object-quota", 0, body("out.bin"), 201); independent["expires_at"] != nil {
		t.Fatal("artifact was charged to tenant object quota")
	}
	sql("UPDATE tenants SET object_quota_bytes=8589934592 WHERE id=$1", owner.TenantID)
	sql("UPDATE tenant_memberships SET artifact_quota_bytes=1 WHERE tenant_id=$1 AND user_id=$2", owner.TenantID, member)
	quotaError := requestJSON(t, server, "POST", base, token, "quota", 0, body("out.bin"), 429)
	if quotaError["code"] != "ARTIFACT_QUOTA_EXCEEDED" {
		t.Fatal("artifact quota error code", quotaError)
	}
	sql("UPDATE tenant_memberships SET artifact_quota_bytes=10737418240 WHERE tenant_id=$1 AND user_id=$2", owner.TenantID, member)
	usage := requestJSON(t, server, "GET", list+"/usage", token, "", 0, nil, 200)
	if usage["quota_bytes"] != float64(platform.DefaultArtifactQuotaBytes) || usage["used_bytes"].(float64) < float64(len(blob)) || usage["reserved_bytes"] != float64(0) {
		t.Fatal("artifact usage mismatch", usage)
	}
	empty := requestJSON(t, server, "POST", base, token, "empty", 0, body("empty.bin"), 201)
	eof := callMCP(t, ctx, second, "sandbox_artifact_read", map[string]any{"artifact_id": empty["artifact_id"]}, "ok", "")
	if eof["content"] != "" || eof["next_offset"] != nil {
		t.Fatal("empty file")
	}
	first := callMCP(t, ctx, second, "sandbox_artifact_list", map[string]any{"limit": 1, "project_id": project}, "ok", "")
	last := requestJSON(t, server, "GET", list+"?limit=1&project_id="+project+"&cursor="+first["next_cursor"].(string), alt, "", 0, nil, 200)
	if last["next_cursor"] != nil || last["items"].([]any)[0].(map[string]any)["artifact_id"] == first["items"].([]any)[0].(map[string]any)["artifact_id"] {
		t.Fatal("pagination")
	}
	download := list + "/" + id + "/download"
	for _, key := range []string{foreign, admin} {
		rawRequest(t, server, "GET", download, key, nil, 404).Body.Close()
		if len(requestJSON(t, server, "GET", list, key, "", 0, nil, 200)["items"].([]any)) != 0 {
			t.Fatal("unauthorized list")
		}
	}
	actor, err := server.Authenticate(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	type response struct {
		id  string
		err error
	}
	ch := make(chan response, 4)
	for range 4 {
		go func() {
			v, err := server.SaveSandboxArtifact(ctx, platform.Command{Actor: actor, Key: "concurrent", RequestID: platform.NewID("req")}, box, "out.bin")
			ch <- response{v.ID, err}
		}()
	}
	var unique string
	for range 4 {
		r := <-ch
		if r.err != nil {
			if e, ok := r.err.(*platform.Error); ok && e.Code == "SANDBOX_BUSY" {
				continue
			}
			t.Fatal(r.err)
		}
		if unique != "" && unique != r.id {
			t.Fatal("duplicate")
		}
		unique = r.id
	}
	if unique == "" {
		t.Fatal("nothing committed")
	}
	op = requestJSON(t, server, "DELETE", "/api/v1/sandboxes/"+box, admin, "destroy", 0, map[string]any{}, 202)
	requireRuntimeOperation(t, server, admin, op)
	target := requestJSON(t, server, "POST", "/api/v1/sandboxes", alt, "target", 0, map[string]any{"project_id": project, "template_id": "artifact-template"}, 202)
	requireRuntimeOperation(t, server, alt, target)
	up := map[string]any{"sandbox_id": target["resource_id"], "artifact_id": id, "path": "received.bin", "expected_sha256": nil, "idempotency_key": "from-saved"}
	imported := callMCP(t, ctx, second, "sandbox_upload_file", up, "ok", "")
	replay := callMCP(t, ctx, client, "sandbox_upload_file", up, "ok", "")
	content, readErr := root.ReadFile("received.bin")
	if imported["operation_id"] != replay["operation_id"] || readErr != nil || !bytes.Equal(content, blob) {
		t.Fatal("saved artifact did not survive source destruction and transfer")
	}
	up["idempotency_key"] = "conflict"
	callMCP(t, ctx, client, "sandbox_upload_file", up, "error", "SYNC_CONFLICT")
	secondProject := requestJSON(t, server, "POST", "/api/v1/projects", token, "other-project", 0, map[string]any{"name": "Elsewhere"}, 201)["project_id"]
	elsewhere := requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "other-box", 0, map[string]any{"project_id": secondProject, "template_id": "artifact-template"}, 202)
	requireRuntimeOperation(t, server, token, elsewhere)
	up["idempotency_key"], up["sandbox_id"], up["path"] = "cross-project", elsewhere["resource_id"], "denied.bin"
	callMCP(t, ctx, client, "sandbox_upload_file", up, "error", "NOT_FOUND")
	up["idempotency_key"], up["sandbox_id"], up["artifact_id"] = "expired", target["resource_id"], empty["artifact_id"]
	sql("UPDATE sandbox_artifacts SET expires_at=now()-interval '1 minute' WHERE tenant_id=$1 AND id=$2", owner.TenantID, empty["artifact_id"])
	callMCP(t, ctx, client, "sandbox_upload_file", up, "error", "NOT_FOUND")
	if _, err := root.Stat("denied.bin"); !os.IsNotExist(err) {
		t.Fatal("unauthorized file created")
	}
	res := rawRequest(t, server, "GET", download, alt, nil, 200)
	saved, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || !bytes.Equal(blob, saved) || res.Header.Get("Content-Digest") == "" || res.Header.Get("Content-Disposition") != `attachment; filename="out.bin"` {
		t.Fatal("bad attachment", err)
	}
	for _, offset := range []int{0, len(blob) - platform.ArtifactChunkSize} {
		chunk := callMCP(t, ctx, second, "sandbox_artifact_read", map[string]any{"artifact_id": id, "offset": offset}, "ok", "")
		b, err := base64.StdEncoding.DecodeString(chunk["content"].(string))
		if err != nil || !bytes.Equal(b, blob[offset:offset+platform.ArtifactChunkSize]) || (offset == 0) != (chunk["next_offset"] != nil) {
			t.Fatal("bad chunk", err)
		}
	}
	usedBefore := requestJSON(t, server, "GET", list+"/usage", alt, "", 0, nil, 200)["used_bytes"].(float64)
	for _, key := range []string{foreign, admin} {
		requestJSON(t, server, "DELETE", list+"/"+id, key, "delete-other-"+key, 0, nil, 404)
	}
	deleted := requestJSON(t, server, "DELETE", list+"/"+id, alt, "delete-artifact", 0, nil, 200)
	replayDelete := requestJSON(t, server, "DELETE", list+"/"+id, alt, "delete-artifact", 0, nil, 200)
	if deleted["artifact_id"] != id || deleted["deleted"] != true || replayDelete["artifact_id"] != id || replayDelete["deleted"] != true {
		t.Fatal("bad delete receipt", deleted, replayDelete)
	}
	rawRequest(t, server, "GET", download, alt, nil, 404).Body.Close()
	usedAfter := requestJSON(t, server, "GET", list+"/usage", alt, "", 0, nil, 200)["used_bytes"].(float64)
	if usedAfter != usedBefore-float64(len(blob)) {
		t.Fatal("delete did not release quota", usedBefore, usedAfter)
	}
	sql("DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3", owner.TenantID, project, member)
	rawRequest(t, server, "GET", download, alt, nil, 404).Body.Close()
	if len(requestJSON(t, server, "GET", list, alt, "", 0, nil, 200)["items"].([]any)) != 0 {
		t.Fatal("revocation")
	}
	var n int
	if err = db.QueryRow(ctx, "SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND action='sandbox.artifact.save'", owner.TenantID).Scan(&n); err != nil || n != 4 {
		t.Fatal("save audit", n, err)
	}
	if err = db.QueryRow(ctx, "SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND action='sandbox.artifact.delete' AND outcome='deleted'", owner.TenantID).Scan(&n); err != nil || n != 1 {
		t.Fatal("delete audit", n, err)
	}
}
