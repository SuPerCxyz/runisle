package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestImageFactoryPolicyLegacyAgents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image-factory.json")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	first, second, output := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	t.Setenv("RUNISLE_OUTPUT_AGENT_SHA256", output)
	t.Setenv("RUNISLE_NATIVE_LEGACY_AGENT_SHA256", " "+first+" , "+second+", "+first+" ")
	t.Setenv("RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256", second)
	policy, err := imageFactoryPolicy(path)
	if err != nil {
		t.Fatalf("valid policy rejected: %v", err)
	}
	if policy.OutputAgentSHA256 != output || !slices.Equal(policy.LegacyGuestAgentSHA256, []string{first, second}) ||
		!slices.Equal(policy.LegacyOutputAgentSHA256, []string{second}) {
		t.Fatalf("policy environment mismatch: %+v", policy)
	}
	t.Setenv("RUNISLE_NATIVE_LEGACY_AGENT_SHA256", "")
	t.Setenv("RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256", "")
	policy, err = imageFactoryPolicy(path)
	if err != nil || policy.OutputAgentSHA256 != output || policy.LegacyGuestAgentSHA256 != nil || policy.LegacyOutputAgentSHA256 != nil {
		t.Fatalf("unset legacy environment changed policy: %+v %v", policy, err)
	}
}

func TestImageFactoryPolicyRejectsInvalidLegacyAgents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image-factory.json")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	valid := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, guest, output string
	}{
		{"upper", strings.Repeat("A", 64), ""},
		{"prefixed", "sha256:" + valid, ""},
		{"empty-item", valid + ",,", ""},
		{"wildcard", "*", ""},
		{"legacy-output", "", "sha256:" + valid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RUNISLE_OUTPUT_AGENT_SHA256", valid)
			t.Setenv("RUNISLE_NATIVE_LEGACY_AGENT_SHA256", tc.guest)
			t.Setenv("RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256", tc.output)
			if _, err := imageFactoryPolicy(path); err == nil {
				t.Fatal("invalid legacy environment accepted")
			}
		})
	}
}
