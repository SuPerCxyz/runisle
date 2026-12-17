package httpapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func TestPostgresLiveE2BEmbed(t *testing.T) {
	apiOrigin := os.Getenv("RUNISLE_TEST_E2B_API_ORIGIN")
	if apiOrigin == "" {
		t.Skip("requires a dedicated E2B Embed and a pinned RunIsle test template")
	}
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("RUNISLE_TEST_DATABASE_URL must point to an isolated test database")
	}
	key := readLiveE2BTestKey(t, os.Getenv("RUNISLE_TEST_E2B_API_KEY_FILE"))
	config := runtime.E2BConfig{
		APIOrigin: apiOrigin, ProxyOrigin: os.Getenv("RUNISLE_TEST_E2B_PROXY_ORIGIN"),
		TeamID: os.Getenv("RUNISLE_TEST_E2B_TEAM_ID"), APIKey: key,
		GuestUser: os.Getenv("RUNISLE_TEST_E2B_GUEST_USER"),
	}
	terminals := os.Getenv("RUNISLE_TEST_E2B_PTY")
	if terminals != "" {
		config.WorkspaceHelperSHA256 = os.Getenv("RUNISLE_TEST_E2B_HELPER_SHA")
		if config.WorkspaceHelperSHA256 == "" || terminals != "1" && terminals != "legacy" {
			t.Fatal("Supply a pinned helper and choose 1 or legacy for the PTY test")
		}
	}
	provider, err := runtime.NewE2B(config)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	server, _ := startMCPTest(t, ctx, dsn)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("e2b-live"), "E2B acceptance", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("outside"), "Separate tenant", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	binding := platform.RuntimeBinding{
		TenantID: owner.TenantID, InstanceID: "e2b-embed-test", TemplateRevisionID: "e2b-test-build",
		BuildRef: os.Getenv("RUNISLE_TEST_E2B_BUILD_REF"), BuildMarkerSHA256: os.Getenv("RUNISLE_TEST_E2B_MARKER_SHA"),
		Provider: provider,
	}
	if err := server.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatalf("register E2B Embed: %v", err)
	}
	t.Cleanup(runFixtureWorker(ctx, server.Service))
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	project := callMCP(t, ctx, client, "project_create", map[string]any{
		"name": "E2B acceptance", "idempotency_key": "create-project",
	}, "ok", "")
	projectID := project["project_id"].(string)
	const sandboxes = "/api/v1/sandboxes"
	created := requestJSON(t, server, "POST", sandboxes, token, "start-guest", 0, map[string]any{
		"project_id": projectID, "template_id": binding.TemplateRevisionID,
		"lifecycle_policy": map[string]string{"hard_expires_at": time.Now().Add(3 * time.Minute).UTC().Format(time.RFC3339)},
	}, 202)
	boxID := created["resource_id"].(string)
	box := sandboxes + "/" + boxID
	creationKey := strings.ReplaceAll(created["operation_id"].(string), "_", "-")
	cleaned := false
	t.Cleanup(func() {
		if cleaned {
			return
		}
		cleanupContext, stop := context.WithTimeout(context.Background(), 12*time.Second)
		defer stop()
		instance, err := provider.FindCreation(cleanupContext, creationKey)
		var problem *runtime.Error
		if errors.As(err, &problem) && problem.Status == 404 {
			return
		}
		if err == nil {
			err = provider.Kill(cleanupContext, runtime.Ref{ID: instance.ID, CreationKey: creationKey})
		}
		if err != nil {
			t.Errorf("failed to clean up the test Sandbox: %v", err)
		}
	})
	waitLiveE2BOperation(t, ctx, server, token, created)
	requestJSON(t, server, "GET", box, outsider, "", 0, nil, 404)
	readiness := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	envdVersion, _ := readiness["envd_version"].(string)
	if readiness["guest_agent_ready"] != true || readiness["build_verified"] != true || envdVersion == "" {
		t.Fatalf("real Guest did not pass readiness and pinned image verification: %v", readiness)
	}
	view := callMCP(t, ctx, client, "sandbox_get", map[string]any{"sandbox_id": boxID}, "ok", "")
	if view["state"] != "RUNNING" || view["guest_agent_ready"] != true {
		t.Fatalf("MCP did not read the running Sandbox: %v", view)
	}
	t.Logf("real Guest ready, pinned build marker verified, envd=%v", readiness["envd_version"])

	run := func(executable string, args []string, key string) map[string]any {
		t.Helper()
		exec := callMCP(t, ctx, client, "sandbox_exec_start", map[string]any{
			"sandbox_id": boxID, "executable": executable, "args": args,
			"working_dir": ".", "timeout_seconds": 12, "idempotency_key": key,
		}, "accepted", "")
		waitLiveE2BOperation(t, ctx, server, token, exec)
		result := callMCP(t, ctx, client, "sandbox_exec_get", map[string]any{
			"sandbox_id": boxID, "execution_id": exec["execution_id"],
		}, "ok", "")
		if result["state"] != "exited" || result["exit_code"] != float64(0) || result["output_truncated"] != false {
			t.Fatalf("unexpected Guest command result: %v", result)
		}
		return result
	}
	const marker = "/opt/runisle/share/build"
	run("/usr/bin/cp", []string{marker, "/workspace/build-copy"}, "write-guest-file")
	result := run("/usr/bin/cat", []string{"/workspace/build-copy"}, "read-guest-file")
	if stdout, _ := result["stdout"].(string); fmt.Sprintf("%x", sha256.Sum256([]byte(stdout))) != binding.BuildMarkerSHA256 {
		t.Fatalf("Guest command did not read the expected bytes: %v", result)
	}
	if terminals != "" {
		verifyEnvdTerminal(t, ctx, server, binding, config, token, outsider, boxID, creationKey, readiness, terminals == "legacy")
	}
	waitLiveE2BOperation(t, ctx, server, token, requestJSON(t, server, "POST", box+"/kill", token, "stop-guest", 0, map[string]any{}, 202))
	terminated := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	if terminated["provider_termination_accepted_at"] == nil || terminated["guest_agent_ready"] != false {
		t.Fatalf("provider termination receipt did not clear readiness: %v", terminated)
	}
	waitLiveE2BOperation(t, ctx, server, token, requestJSON(t, server, "POST", box+"/reconcile", token, "confirm-stop", 0, map[string]any{}, 202))
	view = requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
	if view["state"] != "KILLED" || view["provider_state"] != nil {
		t.Fatalf("the Provider's subsequent observation did not settle platform termination: %v", view)
	}
	_, err = provider.FindCreation(ctx, creationKey)
	var problem *runtime.Error
	if !errors.As(err, &problem) || problem.Status != 404 {
		t.Fatalf("the test Sandbox remained visible to the Provider after termination: %v", err)
	}
	cleaned = true
	requestJSON(t, server, "GET", "/api/v1/projects/"+projectID, token, "", 0, nil, 200)
	t.Log("real E2B create and readiness, MCP argv execution, Guest file bytes, cross-tenant isolation and kill receipt passed")
}

func readLiveE2BTestKey(t *testing.T, name string) string {
	t.Helper()
	file, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal("cannot open the E2B test API key file")
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Mode().Perm()&0o077 != 0 || stat.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		t.Fatal("the E2B test API key must be a private regular file owned by the current user")
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	value := strings.TrimSpace(string(data))
	if err != nil || len(data) > 4096 || value == "" {
		t.Fatal("cannot read a valid E2B test API key")
	}
	return value
}

func waitLiveE2BOperation(t *testing.T, ctx context.Context, server *testServer, token string, operation map[string]any) {
	t.Helper()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		op := requestJSON(t, server, "GET", "/api/v1/operations/"+operation["operation_id"].(string), token, "", 0, nil, 200)
		switch op["state"] {
		case "succeeded":
			return
		case "failed", "cancelled":
			t.Fatalf("operation %s ended in %v: %v (%v)", op["operation_id"], op["state"], op["error_code"], op["error_message"])
		}
		select {
		case <-ctx.Done():
			t.Fatalf("operation %s did not complete: %v", op["operation_id"], ctx.Err())
		case <-ticker.C:
		}
	}
}
