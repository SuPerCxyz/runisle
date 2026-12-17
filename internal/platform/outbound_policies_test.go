package platform

import (
	"strings"
	"testing"

	"runisle/internal/runtime"
)

func TestOutboundPolicyPermissions(t *testing.T) {
	admin := Actor{TenantID: "tenant", UserID: "admin", Role: "admin"}
	member := Actor{TenantID: "tenant", UserID: "member", Role: "member"}
	viewer := Actor{TenantID: "tenant", UserID: "viewer", Role: "viewer"}
	shared := OutboundConfig{OutboundPolicyID: "outpol_shared", Scope: OutboundScopeShared}
	builtin := OutboundConfig{OutboundPolicyID: OutboundPolicyPublicID, Scope: OutboundScopeShared, BuiltIn: true}
	ownPersonal := OutboundConfig{OutboundPolicyID: "outpol_own", Scope: OutboundScopePersonal, OwnerID: "member"}
	adminPersonal := OutboundConfig{OutboundPolicyID: "outpol_admin", Scope: OutboundScopePersonal, OwnerID: "admin"}
	otherPersonal := OutboundConfig{OutboundPolicyID: "outpol_other", Scope: OutboundScopePersonal, OwnerID: "other"}

	for _, tc := range []struct {
		name   string
		actor  Actor
		config OutboundConfig
		want   bool
	}{
		{"admin shared", admin, shared, true},
		{"admin personal", admin, otherPersonal, true},
		{"member shared", member, shared, true},
		{"member builtin", member, builtin, true},
		{"member own personal", member, ownPersonal, true},
		{"member other personal", member, otherPersonal, false},
		{"viewer shared", viewer, shared, true},
		{"viewer builtin", viewer, builtin, true},
		{"viewer personal", viewer, ownPersonal, false},
	} {
		if outboundPolicyVisible(tc.actor, tc.config) != tc.want {
			t.Errorf("visible %s: want %t", tc.name, tc.want)
		}
	}

	check := func(name string, actor Actor, config OutboundConfig, wantCode string) {
		t.Helper()
		err := authorizeOutboundPolicyWrite(actor, config)
		if wantCode == "" {
			if err != nil {
				t.Fatalf("%s: unexpected %v", name, err)
			}
			return
		}
		problem, ok := err.(*Error)
		if !ok || problem.Code != wantCode {
			t.Fatalf("%s: want %s, got %v", name, wantCode, err)
		}
	}
	check("admin shared write", admin, shared, "")
	check("admin builtin write", admin, builtin, "")
	check("admin own personal write", admin, adminPersonal, "")
	check("admin other personal denied", admin, otherPersonal, "FORBIDDEN")
	check("member shared denied", member, shared, "FORBIDDEN")
	check("member builtin denied", member, builtin, "FORBIDDEN")
	check("member own personal write", member, ownPersonal, "")
	check("member other personal hidden", member, otherPersonal, "NOT_FOUND")
	check("viewer shared denied", viewer, shared, "FORBIDDEN")
	check("viewer own personal hidden", viewer, ownPersonal, "NOT_FOUND")
}

func TestOutboundPolicyInputValidation(t *testing.T) {
	valid := OutboundConfigInput{Name: "仅 HTTPS", Description: "测试",
		Outbound: runtime.OutboundPolicy{Mode: "allowlist", Allow: []runtime.OutboundRule{{Protocol: "tcp", Target: "0.0.0.0/0", Port: 443}}}}
	if err := validateOutboundConfigInput(&valid); err != nil || valid.Outbound.Deny == nil {
		t.Fatalf("valid policy rejected or not normalized: %v %+v", err, valid.Outbound)
	}
	for _, bad := range []OutboundConfigInput{
		{Name: "", Outbound: defaultOutboundPolicy()},
		{Name: "   ", Outbound: defaultOutboundPolicy()},
		{Name: strings.Repeat("a", 129), Outbound: defaultOutboundPolicy()},
		{Name: "bad", Description: strings.Repeat("a", 1025), Outbound: defaultOutboundPolicy()},
		{Name: "bad", Description: "a\x00b", Outbound: defaultOutboundPolicy()},
		{Name: "bad", Outbound: runtime.OutboundPolicy{Mode: "unknown"}},
	} {
		if err := validateOutboundConfigInput(&bad); err == nil {
			t.Fatalf("invalid policy accepted: %+v", bad)
		}
	}
}

func TestDecodeProjectOutboundPresence(t *testing.T) {
	fields := map[string]any{"enabled": true, "outbound_policy_id": "outpol_public"}
	in, err := DecodeProjectOutbound(fields)
	if err != nil || in.OutboundPolicyID != "outpol_public" || in.inlineOutboundProvided() {
		t.Fatalf("id-only decode changed: %+v %v", in, err)
	}
	fields = map[string]any{"enabled": true, "outbound": map[string]any{"mode": "disabled"}}
	in, err = DecodeProjectOutbound(fields)
	if err != nil || in.OutboundPolicyID != "" || !in.inlineOutboundProvided() || in.Outbound.Mode != "disabled" {
		t.Fatalf("inline decode changed: %+v %v", in, err)
	}
	fields = map[string]any{"enabled": true, "outbound_policy_id": "outpol_public", "outbound": map[string]any{"mode": "disabled"}}
	in, err = DecodeProjectOutbound(fields)
	if err != nil || !in.inlineOutboundProvided() || in.OutboundPolicyID == "" {
		t.Fatalf("ambiguous decode lost a field: %+v %v", in, err)
	}
}
