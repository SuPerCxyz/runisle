package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"runisle/contracts"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

var observedMCPTransports sync.Map

// Check every invocation through the official clients. The unconfigured
// deployment must reject hidden tools before it reads invalid arguments.
func TestPostgresMCPContractMatrix(t *testing.T) {
	dsn, binary := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_TEST_BINARY")
	if dsn == "" || binary == "" {
		t.Skip("use the test-control-plane PostgreSQL and binary fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 110*time.Second)
	defer cancel()
	server, registry := startMCPTest(t, ctx, dsn)
	admin, token, err := server.Bootstrap(ctx, platform.NewID("tenant"), "Contract verification", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	command := func() platform.Command {
		return platform.Command{Actor: admin, Key: platform.NewID("test"), RequestID: platform.NewID("request")}
	}
	reader, err := server.CreateUser(ctx, command(), "Viewer", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	_, viewer, err := server.IssueKey(ctx, command(), reader.ID, "Reader", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../contracts/mcp-tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var catalogue struct {
		Tools []contracts.Definition `json:"tools"`
	}
	if err = json.Unmarshal(raw, &catalogue); err != nil || len(catalogue.Tools) != 171 {
		t.Fatal("missing V4 catalogue")
	}
	for _, version := range []string{mcpapi.ModernProtocol, mcpapi.LegacyProtocol} {
		for _, mode := range []string{"http", "stdio"} {
			for _, principal := range []struct{ role, credential string }{{"admin", token}, {"viewer", viewer}} {
				t.Run(version+"/"+mode+"/"+principal.role, func(t *testing.T) {
					transport := mcpHTTP(server, principal.credential)
					if mode == "stdio" {
						transport = mcpStdio(ctx, binary, dsn, principal.credential)
					}
					client := connectMCP(t, ctx, transport, version)
					list, err := client.ListTools(ctx, nil)
					if err != nil || list.NextCursor != "" {
						t.Fatalf("discover: %v", err)
					}
					listed := map[string]bool{}
					for _, tool := range list.Tools {
						if pendingV4Capability(tool.Name) {
							t.Fatalf("advertised pending V4 capability %s", tool.Name)
						}
						if listed[tool.Name] {
							t.Fatalf("duplicate %s", tool.Name)
						}
						listed[tool.Name] = true
					}
					checkMCPTools(t, ctx, client, registry, len(list.Tools))
					for _, tool := range catalogue.Tools {
						code := "INVALID_ARGUMENT"
						if !listed[tool.Name] {
							code = "UNSUPPORTED_CAPABILITY"
						}
						if principal.role == "viewer" && !pendingV4Capability(tool.Name) {
							readOnly := true
							for _, scope := range tool.Policy.Scopes {
								if !strings.HasSuffix(scope, ":read") {
									readOnly = false
								}
							}
							if !readOnly || tool.Name == "image_build_get" {
								if listed[tool.Name] {
									t.Fatalf("viewer discovered privileged action %s", tool.Name)
								}
								code = "FORBIDDEN"
							}
						}
						callMCP(t, ctx, client, tool.Name, map[string]any{"tenant_id": "forged-tenant", "confirmed": true}, "error", code)
					}
					t.Logf("catalogue=%d visible=%d guarded=%d", len(catalogue.Tools), len(listed), len(catalogue.Tools)-len(listed))
				})
			}
		}
	}
	page, err := server.ListProjects(ctx, admin, platform.ProjectFilter{})
	if err != nil || len(page.Items) != 0 {
		t.Fatal("invalid input created a project")
	}
}

// Tests keep the outstanding V4 tools explicit: unimplemented capabilities
// must not appear in discovery, and cannot return a role-dependent success.
func pendingV4Capability(name string) bool {
	switch name {
	case "artifact_get", "image_build_cancel", "image_build_list", "image_build_logs":
		return true
	case "image_build_start", "image_catalog_set_status", "image_recipe_create", "image_recipe_get":
		return true
	case "image_recipe_list", "image_recipe_update", "image_recipe_validate", "image_search":
		return true
	case "image_versions", "injection_profile_get", "injection_profile_list", "sandbox_console_read":
		return true
	case "sandbox_environment_bind", "sandbox_environment_list", "sandbox_environment_refresh", "sandbox_environment_unbind":
		return true
	case "sandbox_exec_read", "sandbox_exec_signal", "sandbox_exec_write_stdin", "sandbox_pty_read":
		return true

	}
	return false
}
