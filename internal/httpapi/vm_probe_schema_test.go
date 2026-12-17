package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func vmProbeContractFixture() map[string]any {
	digest := strings.Repeat("a", 64)
	return map[string]any{
		"status": "ok", "request_id": "req_1", "error": nil, "warnings": []any{},
		"data": map[string]any{
			"image_id": "cat_1", "name": "fixture", "tags": []any{}, "catalog_status": "enabled",
			"current_template_revision_id": "vmimg_1", "version": 1,
			"revisions": []any{map[string]any{
				"template_revision_id": "vmimg_1", "image_id": "cat_1", "revision_number": 1,
				"artifact": map[string]any{
					"kind": "firecracker", "kernel_digest": "sha256:" + digest, "rootfs_digest": "sha256:" + digest,
					"guest_agent_digest": "sha256:" + digest, "firecracker_version": "1.0",
				},
				"platform":                  map[string]any{"os": "linux", "architecture": "amd64"},
				"declared_capabilities":     []any{},
				"measured_tools":            []any{},
				"verification_state":        "verified",
				"verification_artifact_ids": []any{"probe_1"},
				"manifest_sha256":           digest,
				"created_at":                "2026-12-17T00:00:00Z",
				"verified_at":               "2026-12-17T00:00:00Z",
				"vm_metadata": map[string]any{
					"series_id": "vmseries_1", "template_revision_id": "vmimg_1", "revision_number": 1,
					"name": "fixture", "kind": "base", "state": "published", "is_current": true,
					"description": "", "purpose": "", "tags": []any{}, "preferences": []any{},
					"kernel_source": "platform", "rootfs_format": "raw_ext4", "measured_tools": []any{},
					"verification_state": "verified", "candidate_eligible": true,
					"desktop": map[string]any{
						"available": true, "environments": []any{"gnome"}, "display_servers": []any{"wayland"},
					},
					"browsers": map[string]any{
						"supported": true,
						"items": []any{map[string]any{
							"name": "chromium", "source": "playwright", "version": "141.0.7390.122", "bundle_revision": "1200",
						}},
					},
				},
			}},
		},
	}
}

func cloneProbeFixture(t *testing.T, value map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var copied map[string]any
	if err := json.Unmarshal(raw, &copied); err != nil {
		t.Fatal(err)
	}
	return copied
}

func TestVMMetadataContractSchema(t *testing.T) {
	registry := openAPIRegistry(t)
	value := vmProbeContractFixture()
	if err := registry.ValidateOutput("image_catalog_get", value); err != nil {
		t.Fatalf("valid VMMetadata rejected: %v", err)
	}
	meta := value["data"].(map[string]any)["revisions"].([]any)[0].(map[string]any)["vm_metadata"].(map[string]any)
	browsers := meta["browsers"].(map[string]any)
	items := browsers["items"].([]any)
	items[0].(map[string]any)["executable_path"] = "/usr/bin/chromium"
	if err := registry.ValidateOutput("image_catalog_get", value); err == nil {
		t.Fatal("shared VMMetadata browser accepted executable_path")
	}

	for name, mutate := range map[string]func(map[string]any){
		"desktop-enum": func(m map[string]any) { m["desktop"].(map[string]any)["environments"] = []any{"unknown"} },
		"display-enum": func(m map[string]any) { m["desktop"].(map[string]any)["display_servers"] = []any{"mir"} },
		"browser-text": func(m map[string]any) {
			m["browsers"].(map[string]any)["items"].([]any)[0].(map[string]any)["version"] = "private-sentinel"
		},
		"browser-name": func(m map[string]any) {
			m["browsers"].(map[string]any)["items"].([]any)[0].(map[string]any)["name"] = "safari"
		},
		"bundle-revision": func(m map[string]any) {
			m["browsers"].(map[string]any)["items"].([]any)[0].(map[string]any)["bundle_revision"] = "12a0"
		},
	} {
		variant := cloneProbeFixture(t, vmProbeContractFixture())
		variantMeta := variant["data"].(map[string]any)["revisions"].([]any)[0].(map[string]any)["vm_metadata"].(map[string]any)
		mutate(variantMeta)
		if err := registry.ValidateOutput("image_catalog_get", variant); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	legacy := cloneProbeFixture(t, vmProbeContractFixture())
	delete(legacy["data"].(map[string]any)["revisions"].([]any)[0].(map[string]any)["vm_metadata"].(map[string]any), "desktop")
	delete(legacy["data"].(map[string]any)["revisions"].([]any)[0].(map[string]any)["vm_metadata"].(map[string]any), "browsers")
	if err := registry.ValidateOutput("image_catalog_get", legacy); err != nil {
		t.Fatalf("optional probe fields broke legacy output: %v", err)
	}
}
