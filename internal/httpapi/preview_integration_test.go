package httpapi

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

func assertRetiredIngress(t *testing.T, server *testServer, id, token string) {
	t.Helper()
	ports := "/api/v1/sandboxes/" + id + "/port-mappings"
	for _, old := range []struct{ method, path string }{
		{"GET", ports}, {"POST", ports}, {"DELETE", ports + "/mapping-v3"},
		{"POST", ports + "/mapping-v3/tickets"}, {"POST", "/preview/mapping-v3"},
		{"GET", "/preview"}, {"GET", "/ports"},
	} {
		reply := requestJSON(t, server, old.method, old.path, token, "replay-v3", 0, map[string]any{"guest_port": 8000}, http.StatusGone)
		if reply["code"] != "FEATURE_DISABLED" || reply["retryable"] != false || reply["request_id"] == "" || reply["ticket"] != nil || reply["preview_uri"] != nil {
			t.Errorf("retired request %s %s did not fail closed", old.method, old.path)
		}
	}
}

func TestPostgresPreviewRetirement(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	actor, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "V4 migration", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	assertRetiredIngress(t, server, "sbx-v3", token)
	for path := range requestJSON(t, server, "GET", "/api/v1/openapi.json", token, "", 0, nil, 200)["paths"].(map[string]any) {
		if strings.Contains(path, "/port-mappings") || strings.HasPrefix(path, "/preview") || path == "/ports" {
			t.Fatalf("OpenAPI still exposes %s", path)
		}
	}
	for _, role := range []string{"admin", "member", "viewer"} {
		key := token
		if role != "admin" {
			who := requestJSON(t, server, "POST", "/api/v1/users", token, "add-"+role, 0, map[string]any{"name": role, "role": role}, 201)
			key = requestJSON(t, server, "POST", "/api/v1/api-keys", token, "issue-"+role, 0, map[string]any{"name": role, "user_id": who["user_id"], "expires_at": time.Now().UTC().Add(time.Hour)}, 201)["token"].(string)
			requestJSON(t, server, "POST", "/api/v1/image-catalog", key, "register", 0, map[string]any{"name": "unauthorized"}, 403)
			requestJSON(t, server, "PATCH", "/api/v1/image-catalog/existing/status", key, "publish", 1, map[string]any{"catalog_status": "enabled"}, 403)
			requestJSON(t, server, "POST", "/api/v1/image-builds", key, "forged", 0, map[string]any{"recipe_artifact_id": "old"}, 403)
		}
		for _, version := range []string{mcpapi.ModernProtocol, mcpapi.LegacyProtocol} {
			client := connectMCP(t, ctx, mcpHTTP(server, key), version)
			list, err := client.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, old := range []string{"sandbox_port_expose", "sandbox_port_revoke", "sandbox_port_list", "image_catalog_register"} {
				for _, tool := range list.Tools {
					if tool.Name == old {
						t.Fatalf("retired %s advertised to %s", old, role)
					}
				}
				callMCP(t, ctx, client, old, map[string]any{"sandbox_id": "sbx-v3", "idempotency_key": "replay-v3"}, "error", "FEATURE_DISABLED")
			}
		}
	}
	result, err := server.EnvironmentAction(ctx, platform.Command{Actor: actor}, "image_catalog_list", map[string]any{})
	if err != nil || result == nil {
		t.Fatal("image catalogue no longer readable", err)
	}
	images := requestJSON(t, server, "GET", "/api/v1/image-catalog", token, "", 0, nil, 200)
	if len(images["items"].([]any)) != 0 {
		t.Fatal("unauthorized request registered an image")
	}
}
