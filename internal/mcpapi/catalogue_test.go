package mcpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"

	"runisle/contracts"
	"runisle/internal/platform"
)

func TestRegisteredToolCoverage(t *testing.T) {
	registry, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	api, err := loadTools(&platform.Service{}, registry, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../contracts/mcp-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalogue struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &catalogue); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != "607115dcb044f6d29d58cc639a127d4301585ade4343c2d40c93f65543f68a62" {
		t.Fatal("v4 MCP catalogue digest changed")
	}
	var missing []string
	for _, entry := range catalogue.Tools {
		tool, registered := api.tools[entry.Name]
		if !registered {
			missing = append(missing, entry.Name)
		} else if tool.invoke == nil {
			t.Errorf("%s is advertised without an implementation", entry.Name)
		}
		definition, ok := registry.Definition(entry.Name)
		if !ok {
			t.Fatalf("missing schema: %s", entry.Name)
		}
		for _, scope := range definition.Policy.Scopes {
			if !strings.HasSuffix(scope, ":read") && registered && !tool.write {
				t.Errorf("missing write guard for %s", entry.Name)
			}
		}
		if registry.ValidateInput(entry.Name, map[string]any{"tenant_id": "unauthorized"}) == nil || registry.ValidateOutput(entry.Name, map[string]any{"status": "ok", "invented": true}) == nil {
			t.Errorf("invalid payload accepted for %s", entry.Name)
		}
	}
	if len(catalogue.Tools) != 171 || len(api.tools)+len(missing) != len(catalogue.Tools) {
		t.Fatal("V4 handler accounting differs from the fixed catalogue")
	}
	for _, retired := range []string{"sandbox_port_list", "sandbox_port_expose", "sandbox_port_revoke", "image_catalog_register"} {
		if _, listed := api.tools[retired]; listed {
			t.Fatalf("retired %s was registered", retired)
		}
		if _, listed := registry.Definition(retired); listed {
			t.Fatalf("retired %s is in the current catalogue", retired)
		}
	}
	t.Logf("registered=%d catalogue=%d unregistered=%d %v", len(api.tools), len(catalogue.Tools), len(missing), missing)
}
