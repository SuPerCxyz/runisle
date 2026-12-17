package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func TestPostgresImageBuildRESTMCP(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 26*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("builder"), "Builder", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := server.Bootstrap(ctx, platform.NewID("foreign"), "Other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	admin := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	legacy := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.LegacyProtocol)
	prefix := "/api/v1/image-builds"
	requestJSON(t, server, "GET", "/api/v1/image-build-recipes", token, "", 0, nil, 200)
	args := map[string]any{"name": "Minimal", "runtime_instance_id": "native-build", "recipe_artifact_id": "minimal", "recipe_sha256": strings.Repeat("a", 64)}
	requestJSON(t, server, "POST", prefix, token, "unconfigured", 0, args, 422)
	dir := t.TempDir()
	slot := platform.ImageBuilder{Socket: filepath.Join(dir, "rpc"), HostSocket: filepath.Join(dir, "host"), Recipe: platform.ImageRecipe{
		Kind: runtime.NativeKind, ID: "minimal", Tenant: owner.TenantID, Runtime: "native-build", License: "MIT", Guest: strings.Repeat("a", 64),
		Builder: strings.Repeat("b", 64), Kernel: strings.Repeat("c", 64), Busybox: strings.Repeat("d", 64), Host: strings.Repeat("e", 64),
	}}
	listener, err := net.Listen("unix", slot.Socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
			var input map[string]string
			if json.NewDecoder(conn).Decode(&input) == nil {
				reply := "ready"
				if input["action"] == "cancel" {
					reply = "cancelled"
				}
				if input["action"] == "build" {
					reply = "failed"
				}
				_ = json.NewEncoder(conn).Encode(map[string]string{"state": reply, "image_build_id": input["image_build_id"], "recipe_sha256": input["recipe_sha256"]})
			}
			conn.Close()
		}
	}()
	defer func() { listener.Close(); <-done }()
	if err := server.ConfigureImageBuilders(ctx, []platform.ImageBuilder{slot}); err != nil {
		t.Fatal(err)
	}
	requestJSON(t, server, "POST", prefix, token, "wrong-hash", 0, args, 409)
	list := requestJSON(t, server, "GET", "/api/v1/image-build-recipes", token, "", 0, nil, 200)
	entry := list["items"].([]any)[0].(map[string]any)
	args["recipe_sha256"] = entry["recipe_sha256"]
	if entry["builder_socket"] != nil || entry["native_socket"] != nil {
		t.Fatal("private deployment path disclosed")
	}
	args["credential_secret_refs"] = []string{"unapproved"}
	requestJSON(t, server, "POST", prefix, token, "unapproved", 0, args, 422)
	delete(args, "credential_secret_refs")
	args["command"] = "unauthorized"
	requestJSON(t, server, "POST", prefix, token, "bad", 0, args, 400)
	delete(args, "command")
	b := requestJSON(t, server, "POST", prefix, token, "once", 0, args, 202)
	id := b["image_build_id"].(string)
	query := map[string]any{"image_build_id": id}
	args["idempotency_key"] = "once"
	callMCP(t, ctx, admin, "image_build_start", args, "error", "UNSUPPORTED_CAPABILITY")
	delete(args, "idempotency_key")
	replay := requestJSON(t, server, "POST", prefix, token, "once", 0, args, 202)
	if replay["operation_id"] != b["operation_id"] || replay["image_build_id"] != id {
		t.Fatal("duplicate build")
	}
	args["name"] = "changed"
	callMCP(t, ctx, legacy, "image_build_start", args, "error", "UNSUPPORTED_CAPABILITY")
	if conflict := requestJSON(t, server, "POST", prefix, token, "once", 0, args, 409); conflict["code"] != "IDEMPOTENCY_CONFLICT" {
		t.Fatal("admin payload mismatch not rejected")
	}
	get := callMCP(t, ctx, legacy, "image_build_get", query, "ok", "")
	if get["state"] != "queued" {
		t.Fatal("wrong initial state")
	}
	log := prefix + "/" + id + "/artifacts/" + b["log_artifact_ids"].([]any)[0].(string)
	requestJSON(t, server, "GET", prefix+"/"+id, other, "", 0, nil, 404)
	requestJSON(t, server, "GET", log, other, "", 0, nil, 404)
	member := requestJSON(t, server, "POST", "/api/v1/users", token, "add-member", 0, map[string]any{"name": "Member", "role": "member"}, 201)
	key := requestJSON(t, server, "POST", "/api/v1/api-keys", token, "member-key", 0, map[string]any{"name": "test", "user_id": member["user_id"], "expires_at": time.Now().UTC().Add(time.Hour)}, 201)["token"].(string)
	requestJSON(t, server, "GET", prefix+"/"+id, key, "", 0, nil, 403)
	requestJSON(t, server, "GET", log, key, "", 0, nil, 403)
	requestJSON(t, server, "GET", prefix, key, "", 0, nil, 403)
	requestJSON(t, server, "GET", "/api/v1/image-build-recipes", key, "", 0, nil, 403)
	callMCP(t, ctx, admin, "operation_cancel", map[string]any{"operation_id": b["operation_id"], "idempotency_key": "cancel"}, "ok", "")
	if end := callMCP(t, ctx, admin, "image_build_get", query, "ok", ""); end["state"] != "cancelled" {
		t.Fatal("queued cancellation did not settle")
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	retry := requestJSON(t, server, "POST", prefix, token, "retry", 0, args, 202)
	if retry["image_build_id"] == id {
		t.Fatal("retry lost the original history")
	}
	waitMatrixCondition(t, ctx, func() bool {
		return requestJSON(t, server, "GET", prefix+"/"+retry["image_build_id"].(string), token, "", 0, nil, 200)["state"] == "failed"
	})
	rows := requestJSON(t, server, "GET", prefix+"?limit=1", token, "", 0, nil, 200)
	page := requestJSON(t, server, "GET", prefix+"?limit=1&cursor="+rows["next_cursor"].(string), token, "", 0, nil, 200)
	if page["items"].([]any)[0].(map[string]any)["image_build_id"] != id {
		t.Fatal("inconsistent build pagination")
	}
	if events := requestJSON(t, server, "GET", log, token, "", 0, nil, 200)["events"].([]any); len(events) != 2 {
		t.Fatal("missing cancellation receipt")
	}
}
