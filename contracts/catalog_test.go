package contracts

import (
	"strings"
	"testing"
)

func TestCatalogueProjectWire(t *testing.T) {
	registry, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(registry.definitions) != 171 {
		t.Fatalf("compiled %d tools", len(registry.definitions))
	}
	for _, tc := range []struct {
		desc  string
		input map[string]any
		valid bool
	}{
		{"required", map[string]any{"name": "project"}, false},
		{"enum", map[string]any{"name": "project", "idempotency_key": "k", "project_kind": "other"}, false},
		{"closed properties", map[string]any{"name": "project", "idempotency_key": "k", "tenant_id": "other"}, false},
		{"ordinary create", map[string]any{"name": "project", "idempotency_key": "k", "project_kind": "empty"}, true},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			if err := registry.ValidateInput("project_create", tc.input); (err == nil) != tc.valid {
				t.Fatalf("schema validation returned %v", err)
			}
		})
	}
}

func TestCatalogueArtifactSchemas(t *testing.T) {
	registry, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		desc  string
		input map[string]any
		valid bool
	}{
		{"delete requires key", map[string]any{"artifact_id": "guest-export_example"}, false},
		{"delete", map[string]any{"artifact_id": "guest-export_example", "idempotency_key": "delete-1"}, true},
		{"read 10 GiB offset", map[string]any{"artifact_id": "guest-export_example", "offset": int64(10737418240), "max_bytes": 262144}, true},
		{"read over 10 GiB offset", map[string]any{"artifact_id": "guest-export_example", "offset": int64(10737418241)}, false},
	} {
		if err := registry.ValidateInput(map[string]string{"delete requires key": "sandbox_artifact_delete", "delete": "sandbox_artifact_delete",
			"read 10 GiB offset": "sandbox_artifact_read", "read over 10 GiB offset": "sandbox_artifact_read"}[tc.desc], tc.input); (err == nil) != tc.valid {
			t.Fatalf("%s: want valid=%t, got %v", tc.desc, tc.valid, err)
		}
	}
	output := map[string]any{"status": "ok", "request_id": "req-1", "error": nil,
		"data": map[string]any{"artifact_id": "artifact-1", "project_id": "project-1", "sandbox_id": "sandbox-1",
			"filename": "result.bin", "size_bytes": int64(10737418240), "sha256": strings.Repeat("a", 64),
			"created_at": "2026-12-17T00:00:00Z", "expires_at": nil}}
	if err := registry.ValidateOutput("sandbox_artifact_save", output); err != nil {
		t.Fatalf("permanent 10 GiB artifact output rejected: %v", err)
	}
}

func TestCatalogueTargetOriginPattern(t *testing.T) {
	registry, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"project_id": "prj-1", "name": "staging", "idempotency_key": "create-target"}
	spec := map[string]any{"kind": "external_url", "base_url": "https://example.test", "allowed_origins": []any{"https://example.test"},
		"credential_secret_refs": []any{}, "network_policy_id": "policy-1", "ownership_proof_ref": "proof-1"}
	input["spec"] = spec
	if err := registry.ValidateInput("test_target_create", input); err != nil {
		t.Fatal(err)
	}
	spec["base_url"] = "https://user@example.test"
	if err := registry.ValidateInput("test_target_create", input); err == nil {
		t.Fatal("URL userinfo passed the fixed target schema")
	}
}
