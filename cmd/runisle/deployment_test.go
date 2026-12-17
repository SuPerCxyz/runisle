package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestNativeLegacyAgentEnvironment(t *testing.T) {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	t.Setenv("RUNISLE_NATIVE_LEGACY_AGENT_SHA256", " "+first+" , "+second+", "+first+" ")
	t.Setenv("RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256", second)
	guest, output, err := nativeLegacyAgents()
	if err != nil || !slices.Equal(guest, []string{first, second}) || !slices.Equal(output, []string{second}) {
		t.Fatalf("legacy environment mismatch: %v %v %v", guest, output, err)
	}
	t.Setenv("RUNISLE_NATIVE_LEGACY_AGENT_SHA256", "")
	t.Setenv("RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256", "")
	guest, output, err = nativeLegacyAgents()
	if err != nil || guest != nil || output != nil {
		t.Fatalf("unset legacy environment mismatch: %v %v %v", guest, output, err)
	}
}

func TestConfigureNativeRejectsInvalidLegacyAgents(t *testing.T) {
	for _, tc := range []struct{ guest, output string }{
		{strings.Repeat("A", 64), ""},
		{"sha256:" + strings.Repeat("a", 64), ""},
		{"", "*"},
		{strings.Repeat("a", 64) + ",", ""},
	} {
		t.Run(tc.guest+tc.output, func(t *testing.T) {
			t.Setenv("RUNISLE_E2B_API_ORIGIN", "")
			t.Setenv("RUNISLE_NATIVE_CATALOG_FILE", "")
			t.Setenv("RUNISLE_NATIVE_SOCKET", "/run/runisle-native/missing.sock")
			t.Setenv("RUNISLE_NATIVE_LEGACY_AGENT_SHA256", tc.guest)
			t.Setenv("RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256", tc.output)
			err := configureRuntime(context.Background(), nil)
			if err == nil || !strings.Contains(err.Error(), "RUNISLE_NATIVE_LEGACY_") {
				t.Fatalf("invalid legacy environment was not rejected: %v", err)
			}
		})
	}
}

func TestE2BRejectsUnsafeCredentialFiles(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	const fixture = "fixture-e2b-key"
	if err := os.WriteFile(key, []byte(fixture+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if value, err := readSecretFile("RUNISLE_E2B_API_KEY", key, 4096); err != nil || value != fixture {
		t.Fatalf("private key file was not read correctly: %v", err)
	}
	link, fifo, public, oversized := filepath.Join(dir, "link"), filepath.Join(dir, "fifo"),
		filepath.Join(dir, "public"), filepath.Join(dir, "oversized")
	if err := os.Symlink(key, link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(public, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(public, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oversized, []byte(strings.Repeat("A", 4097)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUNISLE_NATIVE_SOCKET", "")
	t.Setenv("RUNISLE_E2B_API_ORIGIN", "http://127.0.0.1:3000")
	t.Setenv("RUNISLE_E2B_PROXY_ORIGIN", "http://127.0.0.1:3002")
	t.Setenv("RUNISLE_E2B_TEAM_ID", "a06f1de3-714a-4227-91da-411bf7303e4c")
	t.Setenv("RUNISLE_E2B_GUEST_USER", "runisle")
	for _, path := range []string{link, fifo, public, oversized, filepath.Join(dir, "missing")} {
		t.Run(filepath.Base(path), func(t *testing.T) {
			t.Setenv("RUNISLE_E2B_API_KEY_FILE", path)
			err := configureRuntime(context.Background(), nil)
			if err == nil || !strings.Contains(err.Error(), "RUNISLE_E2B_API_KEY_FILE") || strings.Contains(err.Error(), fixture) {
				t.Fatalf("unsafe E2B credential was accepted or leaked: %v", err)
			}
		})
	}
}
