package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"runisle/internal/mcpapi"
)

func catalogVM(t *testing.T, item map[string]any) map[string]any {
	t.Helper()
	return item["revisions"].([]any)[0].(map[string]any)["vm_metadata"].(map[string]any)
}

func checkVMCatalog(t *testing.T, ctx context.Context, s *testServer, httpClient *mcp.ClientSession, key, viewer, member, other, base, private string, paired bool) {
	t.Helper()
	type row = map[string]any
	get := func(path, token string) row { return requestJSON(t, s, "GET", "/api/v1/"+path, token, "", 0, nil, 200) }
	detail := get("vm-images/"+base, key)
	meta := detail["vm_metadata"].(row)
	if meta["template_revision_id"] != base || meta["series_id"] != detail["image_id"] || meta["verification_state"] != "verified" || meta["candidate_eligible"] != true ||
		meta["rootfs_sha256"] != detail["rootfs_sha256"] || meta["guest_agent_sha256"] == nil || meta["platform"].(row)["distribution"] != "fixture" || meta["min_rootfs_bytes"] != float64(16<<20) || meta["size_bytes"] != float64(16<<20) {
		t.Fatal("invalid revision metadata")
	}
	if paired && (meta["declared_distribution"] != "different" || len(meta["declared_languages"].([]any)) != 2 || meta["release_notes"] != "release") {
		t.Fatal("missing distinct declarations")
	}
	if !paired && meta["kernel_size_bytes"] != nil {
		t.Fatal("invented platform kernel size")
	}
	if detail["desktop"] == nil || detail["browsers"] == nil || meta["desktop"] == nil || meta["browsers"] == nil {
		t.Fatal("missing desktop/browser probe content")
	}
	detailBrowsers := detail["browsers"].(row)["items"].([]any)
	if len(detailBrowsers) != 1 || detailBrowsers[0].(row)["executable_path"] != "/usr/bin/chromium" {
		t.Fatal("management browser path missing")
	}
	metaBrowsers := meta["browsers"].(row)["items"].([]any)
	if len(metaBrowsers) != 1 || metaBrowsers[0].(row)["executable_path"] != nil {
		t.Fatal("shared metadata browser path leaked or missing")
	}
	if meta["desktop"].(row)["available"] != true || detail["desktop"].(row)["available"] != true {
		t.Fatal("desktop projection mismatch")
	}
	encoded, _ := json.Marshal(meta)
	for _, k := range []string{"owner_id", "actor_id", "key_id", "runtime_instance_id", "actions", "packages", "source", "script", "executable_path", "chunk_sha256"} {
		if strings.Contains(string(encoded), `"`+k+`":`) {
			t.Fatal("private or operational metadata", k)
		}
	}
	catalog := get("image-catalog/"+base, key)
	if catalog["image_id"] == meta["series_id"] || !reflect.DeepEqual(catalogVM(t, catalog), meta) {
		t.Fatal("catalog identity or projection mismatch")
	}
	for _, token := range []string{viewer, member} {
		if !reflect.DeepEqual(catalogVM(t, get("image-catalog/"+base, token)), meta) {
			t.Fatal("published visibility")
		}
		requestJSON(t, s, "GET", "/api/v1/image-catalog/"+private, token, "", 0, nil, 404)
	}
	requestJSON(t, s, "GET", "/api/v1/image-catalog/"+base, other, "", 0, nil, 404)
	list := get("vm-images?image_id="+meta["series_id"].(string), viewer)
	if !reflect.DeepEqual(list["items"].([]any)[0].(row)["vm_metadata"], meta) {
		t.Fatal("VM list differs from detail")
	}
	clients := []*mcp.ClientSession{httpClient}
	if binary := os.Getenv("RUNISLE_TEST_BINARY"); binary != "" && paired {
		clients = append(clients, connectMCP(t, ctx, mcpStdio(ctx, binary, os.Getenv("RUNISLE_TEST_DATABASE_URL"), key), mcpapi.ModernProtocol))
	}
	for _, client := range clients {
		found := false
		args := row{"limit": 1, "catalog_status": "enabled", "runtime_instance_id": "vm-host"}
		for page := 0; page < 5; page++ {
			data := callMCP(t, ctx, client, "image_catalog_list", args, "ok", "")
			for _, it := range data["items"].([]any) {
				item := it.(row)
				if item["current_template_revision_id"] == base {
					if found || !reflect.DeepEqual(catalog, item) {
						t.Fatal("duplicate or partial catalog item")
					}
					found = true
				}
			}
			if data["next_cursor"] == nil {
				break
			}
			args["cursor"] = data["next_cursor"]
		}
		if !found {
			t.Fatal("missing visible VM revision")
		}
		for _, q := range []row{{"image_id": catalog["image_id"]}, {"template_revision_id": base}} {
			if !reflect.DeepEqual(callMCP(t, ctx, client, "image_catalog_get", q, "ok", ""), catalog) {
				t.Fatal("catalog transports disagree")
			}
		}
		data := callMCP(t, ctx, client, "image_catalog_list", row{"tag": "offline"}, "ok", "")
		if len(data["items"].([]any)) != 1 || catalogVM(t, data["items"].([]any)[0].(row))["parent_revision_id"] != base {
			t.Fatal("private filtered catalog")
		}
	}
	if paired {
		read := connectMCP(t, ctx, mcpHTTP(s, viewer), mcpapi.ModernProtocol)
		callMCP(t, ctx, read, "image_catalog_get", row{"template_revision_id": private}, "error", "NOT_FOUND")
		if len(callMCP(t, ctx, read, "image_catalog_list", row{"tag": "offline"}, "ok", "")["items"].([]any)) != 0 {
			t.Fatal("private revision leak")
		}
		callMCP(t, ctx, read, "vm_image_recommend", row{"project_id": "hidden", "task": "x", "idempotency_key": "deny"}, "error", "FORBIDDEN")
	}
}
