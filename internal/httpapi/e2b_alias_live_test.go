package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

// Opt-in. The separate operator creates two builds on a disposable, private
// Embed alias. The application never invokes the template builder.
func TestPostgresLiveE2BAliasChange(t *testing.T) {
	dir := os.Getenv("RUNISLE_TEST_E2B_ALIAS_CONTROL")
	if dir == "" {
		t.Skip("requires an isolated E2B alias verification directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	stat, err := root.Stat(".")
	if err != nil || stat.Mode().Perm() != 0700 || stat.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		t.Fatal("a private directory owned by the operator is required")
	}
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("requires a disposable PostgreSQL database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	type receipt struct {
		Alias  string `json:"alias"`
		Ref    string `json:"build_ref"`
		Marker string `json:"marker_sha256"`
		Helper string `json:"workspace_helper_sha256"`
		User   string `json:"guest_user"`
	}
	read := func(name string) receipt {
		t.Helper()
		var v receipt
		if stat, err := root.Lstat(name); err != nil || !stat.Mode().IsRegular() || stat.Size() > 4096 ||
			stat.Mode().Perm() != 0600 || stat.Sys().(*syscall.Stat_t).Nlink != 1 || stat.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			t.Fatal("missing or invalid build receipt")
		}
		data, err := root.ReadFile(name)
		if err != nil || json.Unmarshal(data, &v) != nil || !regexp.MustCompile("^runisle-test-[a-f0-9]{20}$").MatchString(v.Alias) ||
			!runtime.ValidBuildRef(v.Ref) || !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(v.Marker) || v.User != "runisle" || !regexp.MustCompile("^[0-9a-f]{64}$").MatchString(v.Helper) ||
			v.Helper != os.Getenv("RUNISLE_TEST_E2B_HELPER_SHA") {
			t.Fatal("invalid or untrusted alias receipt")
		}
		return v
	}
	a := read("a.json")
	providerFor := func() *runtime.E2B {
		t.Helper()
		config := runtime.E2BConfig{APIOrigin: os.Getenv("RUNISLE_TEST_E2B_API_ORIGIN"), ProxyOrigin: os.Getenv("RUNISLE_TEST_E2B_PROXY_ORIGIN"),
			APIKey: readLiveE2BTestKey(t, os.Getenv("RUNISLE_TEST_E2B_API_KEY_FILE")), TeamID: os.Getenv("RUNISLE_TEST_E2B_TEAM_ID"),
			GuestUser: a.User, WorkspaceHelperSHA256: a.Helper}
		provider, err := runtime.NewE2B(config)
		if err != nil {
			t.Fatal(err)
		}
		return provider
	}
	pg, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("unable to connect to disposable database")
	}
	defer pg.Close(context.Background())
	objects := t.TempDir()
	var owner platform.Actor
	var token, outside, project string
	binding := func(v receipt, revision string) platform.RuntimeBinding {
		return platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "e2b-alias-runtime", TemplateRevisionID: revision, BuildRef: v.Ref, BuildMarkerSHA256: v.Marker, Provider: providerFor()}
	}
	const boxes = "/api/v1/sandboxes"
	var initial, input schema
	queue := func(t *testing.T, s *testServer, v receipt, revision string) (schema, schema) {
		t.Helper()
		body := schema{"project_id": project, "template_id": revision, "lifecycle_policy": schema{"hard_expires_at": time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)}}
		op := requestJSON(t, s, "POST", boxes, token, "create-"+revision, 0, body, 202)
		t.Logf("accepted %s operation=%s sandbox=%s", revision, op["operation_id"], op["resource_id"])
		var valid bool
		err := pg.QueryRow(ctx, `SELECT EXISTS(SELECT FROM runtime_sandboxes b JOIN environment_images i ON i.tenant_id=b.tenant_id AND i.template_revision_id=b.template_revision_id
   WHERE b.tenant_id=$1 AND b.project_id=$2 AND b.id=$3 AND b.template_revision_id=$4 AND b.build_ref=$5 AND b.build_marker_sha256=$6
   AND i.build_ref=b.build_ref AND i.marker_sha256=b.build_marker_sha256)`, owner.TenantID, project, op["resource_id"], revision, v.Ref, v.Marker).Scan(&valid)
		if err != nil || !valid {
			t.Fatal("immutable sandbox and image bindings differ")
		}
		return op, body
	}
	if !t.Run("enqueue-before-move", func(t *testing.T) {
		s, _ := startMCPObjectTest(t, ctx, dsn, objects)
		owner, token, err = s.Bootstrap(ctx, platform.NewID("tenant"), "E2B alias pin", "Owner")
		if err != nil {
			t.Fatal(err)
		}
		_, outside, err = s.Bootstrap(ctx, platform.NewID("outside"), "Other tenant", "Owner")
		if err != nil {
			t.Fatal(err)
		}
		if err = s.ConfigureRuntime(ctx, binding(a, "pin-a")); err != nil {
			t.Fatal(err)
		}
		client := connectMCP(t, ctx, mcpHTTP(s, token), mcpapi.ModernProtocol)
		project = callMCP(t, ctx, client, "project_create", schema{"name": "Private alias test", "idempotency_key": "project"}, "ok", "")["project_id"].(string)
		initial, input = queue(t, s, a, "pin-a")
	}) {
		return
	}
	// The initial HTTP/MCP service and all of its database handles have closed.
	signal, err := root.OpenFile("queued", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err = signal.Close(); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err = root.Lstat("b.json"); err == nil {
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("alias controller did not finish")
		}
	}
	b := read("b.json")
	if b.Alias != a.Alias || b.Ref == a.Ref || b.Marker == a.Marker || strings.Split(b.Ref, ":")[0] != strings.Split(a.Ref, ":")[0] {
		t.Fatal("unconfirmed A to B alias change")
	}
	s, _ := startMCPObjectTest(t, ctx, dsn, objects)
	deny := func(v receipt, revision, code string) {
		t.Helper()
		var problem *platform.Error
		if err := s.ConfigureRuntime(ctx, binding(v, revision)); !errors.As(err, &problem) || problem.Code != code {
			t.Fatalf("expected %s for invalid binding", code)
		}
	}
	alias := a
	alias.Ref = alias.Alias
	deny(alias, "alias", "INVALID_ARGUMENT")
	deny(b, "pin-a", "ARTIFACT_DIFFERENT")
	if err = s.ConfigureRuntime(ctx, binding(b, "pin-b")); err != nil {
		t.Fatal(err)
	}
	replay := requestJSON(t, s, "POST", boxes, token, "create-pin-a", 0, input, 202)
	if replay["operation_id"] != initial["operation_id"] || replay["resource_id"] != initial["resource_id"] {
		t.Fatal("retry switched the queued build")
	}
	client := connectMCP(t, ctx, mcpHTTP(s, token), mcpapi.ModernProtocol)
	observer := providerFor()
	verify := func(v receipt, revision string, op schema, wrong bool) {
		t.Helper()
		id := op["resource_id"].(string)
		path := boxes + "/" + id
		key := strings.ReplaceAll(op["operation_id"].(string), "_", "-")
		cleaned := false
		defer func() {
			if cleaned {
				return
			}
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			instance, err := observer.FindCreation(cleanup, key)
			if err == nil {
				err = observer.Kill(cleanup, runtime.Ref{ID: instance.ID, CreationKey: key})
			}
			var problem *runtime.Error
			if err != nil && (!errors.As(err, &problem) || problem.Status != 404) {
				t.Error("could not confirm release of the owned sandbox")
			}
		}()
		if wrong {
			url := "/api/v1/operations/" + op["operation_id"].(string)
			for {
				o := requestJSON(t, s, "GET", url, token, "", 0, nil, 200)
				if o["state"] == "failed" && o["error_code"] == "GUEST_BUILD_MISMATCH" {
					break
				}
				if o["state"] != "pending" && o["state"] != "running" {
					t.Fatalf("unexpected mismatch operation state=%v code=%v", o["state"], o["error_code"])
				}
				select {
				case <-ticker.C:
				case <-ctx.Done():
					t.Fatal("mismatch operation timed out")
				}
			}
		} else {
			waitLiveE2BOperation(t, ctx, s, token, op)
		}
		requestJSON(t, s, "GET", path, outside, "", 0, nil, 404)
		ready := requestJSON(t, s, "GET", path+"/readiness", token, "", 0, nil, 200)
		view := callMCP(t, ctx, client, "sandbox_get", schema{"sandbox_id": id}, "ok", "")
		if view["template_revision_id"] != revision || ready["build_verified"] != !wrong {
			t.Fatal("revision or marker verification changed across alias move")
		}
		cmd := schema{"executable": "/usr/bin/cat", "args": []string{"/opt/runisle/share/build"}, "working_dir": "/workspace", "timeout_seconds": 8}
		if wrong {
			if ready["pty_supported"] != false {
				t.Fatal("wrong build advertised PTY support")
			}
			callMCP(t, ctx, client, "sandbox_pty_open", schema{"sandbox_id": id, "executable": "/bin/sh",
				"args": []string{"-i"}, "rows": 24, "cols": 80, "working_dir": ".", "idempotency_key": "deny-pty"}, "error", "UNSUPPORTED_CAPABILITY")
			// Neither verified build is live, so MCP cannot advertise a PTY.
			// REST still checks the actual sandbox's unverified build.
			pty := requestJSON(t, s, "POST", path+"/ptys", token, "deny-rest-pty", 0, schema{
				"executable": "/bin/sh", "args": []string{"-i"}, "working_dir": "/workspace", "rows": 24, "cols": 80,
			}, 409)
			if pty["code"] != "GUEST_NOT_READY" {
				t.Fatalf("unexpected terminal denial %v", pty["code"])
			}
			denied := requestJSON(t, s, "POST", path+"/exec", token, "deny-exec", 0, cmd, 409)
			if denied["code"] != "GUEST_NOT_READY" {
				t.Fatalf("unexpected execution denial %v", denied["code"])
			}
			var sideEffect bool
			if err := pg.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM runtime_executions WHERE tenant_id=$1 AND sandbox_id=$2)
				OR EXISTS(SELECT 1 FROM runtime_ptys WHERE tenant_id=$1 AND sandbox_id=$2)`, owner.TenantID, id).Scan(&sideEffect); err != nil || sideEffect {
				t.Fatal("an execution or terminal was recorded for the unverified Guest")
			}
			t.Log("MCP PTY unavailable, REST exec/PTY not ready, no scheduled execution or terminal")
		} else {
			if ready["guest_agent_ready"] != true || ready["envd_version"] == nil || view["state"] != "RUNNING" {
				t.Fatal("missing envd or running state")
			}
			cmd["working_dir"] = "." // MCP takes the workspace-relative root.
			cmd["sandbox_id"], cmd["idempotency_key"] = id, "exec-"+revision
			execution := callMCP(t, ctx, client, "sandbox_exec_start", cmd, "accepted", "")
			waitLiveE2BOperation(t, ctx, s, token, execution)
			result := callMCP(t, ctx, client, "sandbox_exec_get", schema{"sandbox_id": id, "execution_id": execution["execution_id"]}, "ok", "")
			stdout, _ := result["stdout"].(string)
			if result["state"] != "exited" || result["exit_code"] != float64(0) || result["output_truncated"] != false || fmt.Sprintf("%x", sha256.Sum256([]byte(stdout))) != v.Marker {
				t.Fatal("wrong marker in independently read guest bytes")
			}
		}
		for _, action := range []string{"kill", "reconcile"} {
			waitLiveE2BOperation(t, ctx, s, token, requestJSON(t, s, "POST", path+"/"+action, token, action+"-"+revision, 0, schema{}, 202))
		}
		settled := requestJSON(t, s, "GET", path, token, "", 0, nil, 200)
		_, err := observer.FindCreation(ctx, key)
		var problem *runtime.Error
		if settled["state"] != "KILLED" || settled["provider_state"] != nil || !errors.As(err, &problem) || problem.Status != 404 {
			t.Fatal("termination observation missing")
		}
		cleaned = true
		t.Logf("revision=%s build_verified=%t exec_allowed=%t provider_absent=true", revision, !wrong, !wrong)
	}
	t.Cleanup(runFixtureWorker(ctx, s.Service))
	verify(a, "pin-a", initial, false)
	next, _ := queue(t, s, b, "pin-b")
	verify(b, "pin-b", next, false)
	bad := b
	bad.Marker = a.Marker
	if err = s.ConfigureRuntime(ctx, binding(bad, "wrong-marker")); err != nil {
		t.Fatal(err)
	}
	mismatch, _ := queue(t, s, bad, "wrong-marker")
	verify(bad, "wrong-marker", mismatch, true)
	var count int
	if err := pg.QueryRow(ctx, `SELECT count(*) FROM runtime_sandboxes WHERE tenant_id=$1 AND project_id=$2 AND state='KILLED'`, owner.TenantID, project).Scan(&count); err != nil || count != 3 {
		t.Fatal("missing final sandbox records")
	}
	t.Log("restart, immutable A replay after B, B create, cross-tenant denial and wrong-marker refusal confirmed")
}
