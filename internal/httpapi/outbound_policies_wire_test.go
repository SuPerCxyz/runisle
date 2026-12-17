package httpapi

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"runisle/contracts"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func validateOutput(t *testing.T, registry *contracts.Registry, tool string, data any) {
	t.Helper()
	raw, err := json.Marshal(contracts.Result{Status: "ok", RequestID: "req_wire_test", Data: data})
	if err != nil {
		t.Fatal(err)
	}
	normalized, err := contracts.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.ValidateOutput(tool, normalized); err != nil {
		t.Fatalf("%s rejected output %s: %v", tool, raw, err)
	}
}

func TestOutboundPolicyContractWire(t *testing.T) {
	registry, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	policy := runtime.OutboundPolicy{Mode: "allowlist", Allow: []runtime.OutboundRule{{Protocol: "tcp", Target: "0.0.0.0/0", Port: 443}}, Deny: []runtime.OutboundRule{}}
	now := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	cfg := platform.OutboundConfig{
		OutboundPolicyID: "outpol_custom", Name: "仅 HTTPS", Description: "demo", Outbound: policy,
		Scope: "personal", BuiltIn: false, OwnerID: "user_1", Version: 1, ReferenceCount: 0, CreatedAt: now, UpdatedAt: now,
	}
	validateOutput(t, registry, "outbound_policy_get", cfg)
	validateOutput(t, registry, "outbound_policy_create", cfg)
	validateOutput(t, registry, "outbound_policy_update", cfg)
	validateOutput(t, registry, "outbound_policy_list", platform.OutboundPolicyPage{Items: []platform.OutboundConfig{cfg}, NextCursor: nil})
	validateOutput(t, registry, "outbound_policy_delete", platform.OutboundPolicyDeletion{OutboundPolicyID: cfg.OutboundPolicyID, Deleted: true})
	project := platform.ProjectOutbound{
		ProjectOutboundInput: platform.ProjectOutboundInput{Enabled: true, Outbound: policy, OutboundPolicyID: platform.OutboundPolicyPublicID},
		Version:              0, CanManage: true,
	}
	validateOutput(t, registry, "project_outbound_get", project)
	validateOutput(t, registry, "project_outbound_set", project)
	settings := platform.SandboxSettings{
		Variables: []platform.VariableInfo{}, SkipFiles: []string{}, SkipVariables: []string{}, Files: []platform.HomeFileInfo{},
		Version: 1, Supported: true, Enabled: true, CanManage: true, CanEditNetwork: true, NIC: true, Applied: "applied",
		Outbound: policy, OutboundPolicyID: cfg.OutboundPolicyID,
		ProjectPolicy: policy, ProjectOutboundPolicyID: platform.OutboundPolicyPublicID,
	}
	validateOutput(t, registry, "sandbox_settings_get", settings)
	validateOutput(t, registry, "sandbox_settings_set", settings)

	outbound := map[string]any{"mode": "allowlist", "allow": []any{map[string]any{"protocol": "tcp", "target": "0.0.0.0/0", "port": 443}}, "deny": []any{}}
	for _, tc := range []struct {
		tool string
		data any
		ok   bool
	}{
		{"outbound_policy_list", map[string]any{}, true},
		{"outbound_policy_get", map[string]any{"outbound_policy_id": "outpol_public"}, true},
		{"outbound_policy_create", map[string]any{"idempotency_key": "k", "name": "n", "outbound": outbound}, true},
		{"outbound_policy_create", map[string]any{"idempotency_key": "k", "name": "", "outbound": outbound}, false},
		{"outbound_policy_create", map[string]any{"idempotency_key": "k", "name": "n", "outbound": outbound, "scope": "shared"}, false},
		{"outbound_policy_update", map[string]any{"outbound_policy_id": "outpol_public", "expected_version": 1, "idempotency_key": "k", "name": "n", "outbound": outbound}, true},
		{"outbound_policy_delete", map[string]any{"outbound_policy_id": "outpol_public", "expected_version": 1, "idempotency_key": "k"}, true},
		{"project_outbound_set", map[string]any{"project_id": "prj_1", "enabled": true, "outbound_policy_id": "outpol_public", "expected_version": 0, "idempotency_key": "k"}, true},
		{"project_outbound_set", map[string]any{"project_id": "prj_1", "enabled": true, "outbound": outbound, "expected_version": 0, "idempotency_key": "k"}, true},
		{"project_outbound_set", map[string]any{"project_id": "prj_1", "enabled": true, "outbound": outbound, "outbound_policy_id": "outpol_public", "expected_version": 0, "idempotency_key": "k"}, false},
		{"project_outbound_set", map[string]any{"project_id": "prj_1", "enabled": true, "expected_version": 0, "idempotency_key": "k"}, false},
		{"sandbox_create", map[string]any{"project_id": "prj_1", "template_id": "template_1", "outbound_policy_id": "outpol_public", "idempotency_key": "k"}, true},
		{"sandbox_create", map[string]any{"project_id": "prj_1", "template_id": "template_1", "outbound": outbound, "outbound_policy_id": "outpol_public", "idempotency_key": "k"}, false},
		{"sandbox_settings_set", map[string]any{"sandbox_id": "sandbox_1", "expected_version": 1, "idempotency_key": "k", "outbound_policy_id": "outpol_public"}, true},
		{"sandbox_settings_set", map[string]any{"sandbox_id": "sandbox_1", "expected_version": 1, "idempotency_key": "k", "outbound": outbound, "outbound_policy_id": "outpol_public"}, false},
	} {
		if err := registry.ValidateInput(tc.tool, tc.data); (err == nil) != tc.ok {
			t.Errorf("%s input valid=%t, got %v (%v)", tc.tool, tc.ok, err, tc.data)
		}
	}
}
