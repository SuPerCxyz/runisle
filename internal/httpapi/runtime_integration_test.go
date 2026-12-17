package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"runisle/contracts"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type providerFixture struct {
	mu                 sync.Mutex
	sandboxes          map[string]string
	createCalls        int
	execCalls          int
	reconnect          int
	deleteCalls        int
	deleteKey          string
	connectCalls       int
	timeoutCalls       int
	timeoutDeadline    map[string]time.Time
	loseTimeoutReceipt bool
	transientLost      bool
	createEntered      chan struct{}
	createRelease      chan struct{}
	probeGoVersion     string
	probeVersions      map[string]string
	computeCPU         int
	computeMemory      int
	fixedCompute       bool
}

const testBuildRef = "studio/guest:f47ac10b-58cc-4372-a567-0e02b2c3d479"
const testBuildMarker = "verified-e2b-fixture-build\n"
const testE2BTeamID = "73b410aa-d03f-4490-9c68-a194843abfc8"
const testTeamOrigin = "/teams/" + testE2BTeamID + "/metrics"

func runFixtureWorker(ctx context.Context, service *platform.Service) func() {
	workCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunWorker(workCtx)
	}()
	return func() { cancel(); <-done }
}

func configureFixtureE2B(ctx context.Context, service *platform.Service, tenantID, origin, key string) error {
	provider, err := runtime.NewE2B(runtime.E2BConfig{APIOrigin: origin, ProxyOrigin: origin, APIKey: key, GuestUser: "agent", TeamID: testE2BTeamID})
	if err != nil {
		return err
	}
	return service.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: tenantID, InstanceID: "fixture-" + tenantID, Provider: provider,
		TemplateRevisionID: "template-1", BuildRef: testBuildRef, BuildMarkerSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(testBuildMarker)))})
}

func TestPostgresRuntimeHTTP(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	registry, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	service, err := platform.Open(ctx, dsn, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureObjects(filepath.Join(t.TempDir(), "objects")); err != nil {
		t.Fatal(err)
	}
	tenant, token, err := service.Bootstrap(ctx, platform.NewID("runtime"), "Runtime", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := service.Bootstrap(ctx, platform.NewID("runtime"), "Another tenant", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	fixture := &providerFixture{sandboxes: make(map[string]string), transientLost: true}
	providerServer := httptest.NewServer(http.HandlerFunc(fixture.serve))
	defer providerServer.Close()
	if err := configureFixtureE2B(ctx, service, tenant.TenantID, providerServer.URL, "fixture-api"); err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(New(service, registry, logger))
	defer httpServer.Close()
	server := &testServer{httpServer, service}
	stopWorker := func() {}
	defer func() { stopWorker() }()

	project := requestJSON(t, server, "POST", "/api/v1/projects", token, "project", 0, map[string]any{"name": "Sandbox test"}, 201)
	projectID := project["project_id"].(string)
	sandboxes := "/api/v1/sandboxes"
	workspace := requestJSON(t, server, "POST", "/api/v1/workspaces", token, "workspace", 0,
		map[string]any{"project_id": projectID, "base_revision": project["project_revision_manifest_id"], "name": "Workspace"}, 201)
	workspaceBound := requestJSON(t, server, "POST", sandboxes, token, "workspace-bound", 0,
		map[string]any{"project_id": projectID, "template_id": "template-1", "workspace_ids": []any{workspace["workspace_id"]}}, 422)
	if workspaceBound["code"] != "UNSUPPORTED_CAPABILITY" {
		t.Fatalf("workspace creation was not gated on materialization: %v", workspaceBound)
	}
	bad := requestJSON(t, server, "POST", sandboxes, token, "arbitrary", 0,
		map[string]any{"project_id": projectID, "template_id": "template-1", "api_origin": providerServer.URL}, 400)
	if bad["code"] != "INVALID_ARGUMENT" {
		t.Fatalf("caller-supplied provider was not rejected: %v", bad)
	}
	create := map[string]any{"name": "Runtime", "project_id": projectID, "template_id": "template-1"}
	unstarted := requestJSON(t, server, "POST", sandboxes, token, "unstarted-create", 0, create, 202)
	requestJSON(t, server, "POST", "/api/v1/operations/"+unstarted["operation_id"].(string)+"/cancel", token, "cancel-unstarted", 0, map[string]any{}, 200)
	stopWorker = runFixtureWorker(ctx, service)
	waitRuntimeOperation(t, server, token, unstarted, "cancelled")
	unstartedBox := requestJSON(t, server, "GET", sandboxes+"/"+unstarted["resource_id"].(string), token, "", 0, nil, 200)
	if unstartedBox["state"] != "FAILED" || unstartedBox["provider_sandbox_id"] != nil {
		t.Fatalf("undispatched cancellation left a pending sandbox: %+v", unstartedBox)
	}
	op := requestJSON(t, server, "POST", sandboxes, token, "create", 0, create, 202)
	boxID := op["resource_id"].(string)
	box := sandboxes + "/" + boxID
	replayed := requestJSON(t, server, "POST", sandboxes, token, "create", 0, create, 202)
	if op["operation_id"] != replayed["operation_id"] {
		t.Fatalf("create replay produced a second operation")
	}
	requestJSON(t, server, "GET", box, outsider, "", 0, nil, 404)
	requireRuntimeOperation(t, server, token, op)
	if denied := requestJSON(t, server, "POST", box+"/fork", token, "unsupported-clone", 0, map[string]any{}, 422); denied["code"] != "UNSUPPORTED_CAPABILITY" {
		t.Fatal("E2B did not explicitly reject an unsupported cold disk clone")
	}
	observation := requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
	if observation["state"] != "RUNNING" || observation["provider_sandbox_id"] != "fixture-sandbox-1" ||
		observation["template_revision_id"] != "template-1" || observation["guest_agent_ready"] != true {
		t.Fatalf("unexpected Sandbox state: %v", observation)
	}
	for _, field := range []string{"envdAccessToken", "trafficAccessToken", "api_key", "creation_key"} {
		if _, exists := observation[field]; exists {
			t.Fatalf("private provider data was returned: %s", field)
		}
	}
	ready := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	if ready["build_verified"] != true || ready["envd_version"] != "0.10.0" || ready["workspace_ready"] != false {
		t.Fatalf("readiness was not verified independently: %v", ready)
	}
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "POST", box+"/connect", token, "connect", 0, map[string]any{}, 202))
	command := map[string]any{"executable": "/usr/bin/printf", "args": []any{"hello"}, "working_dir": "/workspace", "timeout_seconds": 4}
	run := requestJSON(t, server, "POST", box+"/exec", token, "run", 0, command, 202)
	requireRuntimeOperation(t, server, token, run)
	result := requestJSON(t, server, "GET", "/api/v1/executions/"+run["resource_id"].(string), token, "", 0, nil, 200)
	if result["exit_code"] != float64(7) || result["state"] != "exited" || result["stdout"] != "hello\n" {
		t.Fatalf("execution result was not durable: %v", result)
	}
	lost := requestJSON(t, server, "POST", box+"/exec", token, "lost-stream", 0,
		map[string]any{"executable": "/usr/bin/true", "args": []any{}, "working_dir": "/workspace", "timeout_seconds": 4}, 202)
	requireRuntimeOperation(t, server, token, lost)
	recovered := requestJSON(t, server, "GET", "/api/v1/executions/"+lost["resource_id"].(string), token, "", 0, nil, 200)
	if recovered["exit_code"] != float64(0) || recovered["state"] != "exited" || recovered["output_truncated"] != true {
		t.Fatalf("recovered exit did not preserve uncertainty about output: %v", recovered)
	}
	requestJSON(t, server, "GET", "/api/v1/executions/"+lost["resource_id"].(string), outsider, "", 0, nil, 404)
	stopWorker()
	if err := configureFixtureE2B(ctx, service, tenant.TenantID, providerServer.URL, "fixture-other-team"); err == nil {
		t.Fatal("credential from another team was accepted")
	}
	if err := configureFixtureE2B(ctx, service, tenant.TenantID, providerServer.URL, "fixture-api-rotated"); err != nil {
		t.Fatal(err)
	}
	stopWorker = runFixtureWorker(ctx, service)
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "POST", box+"/kill", token, "kill", 0, map[string]any{}, 202))
	final := requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
	if final["state"] != "KILLING" || final["guest_agent_ready"] != false {
		t.Fatalf("sandbox did not retain the accepted and unverified termination: %v", final)
	}
	termination := requestJSON(t, server, "GET", box+"/readiness", token, "", 0, nil, 200)
	if termination["provider_termination_accepted_at"] == nil {
		t.Fatalf("termination receipt was not persisted: %+v", termination)
	}
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "POST", box+"/reconcile", token, "reconcile", 0, map[string]any{}, 202))
	observation = requestJSON(t, server, "GET", box, token, "", 0, nil, 200)
	if observation["state"] != "KILLED" || observation["provider_state"] != nil {
		t.Fatalf("the authenticated Provider no longer reports the terminated Sandbox: %+v", observation)
	}
	requestJSON(t, server, "GET", "/api/v1/projects/"+projectID, token, "", 0, nil, 200)
	member, err := service.CreateUser(ctx, platform.Command{Actor: tenant, Key: "member", RequestID: "req-member"}, "Member", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, memberToken, err := service.IssueKey(ctx, platform.Command{Actor: tenant, Key: "member-key", RequestID: "req-member-key"}, member.ID, "Fixture", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	memberProject := requestJSON(t, server, "POST", "/api/v1/projects", memberToken, "member-project", 0, map[string]any{"name": "Member project"}, 201)
	memberCreate := map[string]any{"project_id": memberProject["project_id"], "template_id": "template-1"}
	memberOperation := requestJSON(t, server, "POST", sandboxes, memberToken, "member-create", 0, memberCreate, 202)
	requireRuntimeOperation(t, server, memberToken, memberOperation)
	memberBox := sandboxes + "/" + memberOperation["resource_id"].(string)
	requestJSON(t, server, "POST", memberBox+"/kill", memberToken, "member-kill", 0, map[string]any{}, 403)
	requestJSON(t, server, "DELETE", memberBox, memberToken, "member-delete", 0, map[string]any{}, 403)
	requireRuntimeOperation(t, server, token, requestJSON(t, server, "DELETE", memberBox, token, "admin-delete", 0, map[string]any{}, 202))

	entered := make(chan struct{})
	release := make(chan struct{})
	fixture.mu.Lock()
	fixture.createEntered, fixture.createRelease = entered, release
	fixture.mu.Unlock()
	late := requestJSON(t, server, "POST", sandboxes, memberToken, "late-cancel-create", 0, memberCreate, 202)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("provider did not receive the create")
	}
	func() {
		defer close(release)
		requestJSON(t, server, "POST", "/api/v1/operations/"+late["operation_id"].(string)+"/cancel", memberToken, "late-cancel", 0, map[string]any{}, 200)
	}()
	waitRuntimeOperation(t, server, memberToken, late, "cancelled")
	lateBox := requestJSON(t, server, "GET", sandboxes+"/"+late["resource_id"].(string), memberToken, "", 0, nil, 200)
	if lateBox["state"] != "KILLING" || lateBox["guest_agent_ready"] != false || lateBox["provider_sandbox_id"] == nil {
		t.Fatalf("dispatched cancellation did not retain provider ownership and cleanup state: %+v", lateBox)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if fixture.createCalls != 3 || fixture.execCalls != 2 || fixture.reconnect != 1 || fixture.connectCalls != 1 ||
		fixture.deleteCalls != 3 || fixture.deleteKey != "fixture-api-rotated" || len(fixture.sandboxes) != 0 {
		t.Fatalf("unexpected dispatch counts: create=%d exec=%d reconnect=%d connect=%d delete=%d remaining=%d",
			fixture.createCalls, fixture.execCalls, fixture.reconnect, fixture.connectCalls, fixture.deleteCalls, len(fixture.sandboxes))
	}
}

func requireRuntimeOperation(t *testing.T, server *testServer, token string, operation map[string]any) {
	t.Helper()
	waitRuntimeOperation(t, server, token, operation, "succeeded")
}

func waitRuntimeOperation(t *testing.T, server *testServer, token string, operation map[string]any, state string) {
	t.Helper()
	url := "/api/v1/operations/" + operation["operation_id"].(string)
	deadline := time.After(8 * time.Second)
	for {
		op := requestJSON(t, server, "GET", url, token, "", 0, nil, 200)
		if op["state"] == state {
			return
		}
		switch op["state"] {
		case "failed", "cancelled", "succeeded":
			t.Fatalf("operation ended in %v: %v (%v)", op["state"], op["error_code"], op["error_message"])
		}
		select {
		case <-deadline:
			t.Fatalf("operation timed out: %v", op)
		case <-time.After(80 * time.Millisecond):
		}
	}
}

func (fixture *providerFixture) serve(w http.ResponseWriter, r *http.Request) {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	key := r.Header.Get("X-API-Key")
	teamKey := key == "fixture-api" || key == "fixture-api-rotated"
	switch {
	case r.URL.Path == testTeamOrigin:
		if !teamKey {
			w.WriteHeader(403)
			return
		}
		fmt.Fprint(w, "[]")
	case r.URL.Path == "/v2/sandboxes":
		if !teamKey {
			w.WriteHeader(401)
			return
		}
		method := r.Method
		if method == "POST" {
			var input struct {
				Build    string            `json:"templateID"`
				Metadata map[string]string `json:"metadata"`
				CPUCount *int              `json:"cpuCount"`
				MemoryMB *int              `json:"memoryMB"`
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.Build != testBuildRef ||
				input.Metadata["runisle-creation"] != r.Header.Get("Idempotency-Key") {
				w.WriteHeader(422)
				return
			}
			if fixture.fixedCompute && (input.CPUCount != nil || input.MemoryMB != nil) {
				w.WriteHeader(400)
				return
			}
			fixture.createCalls++
			id := fmt.Sprintf("fixture-sandbox-%d", fixture.createCalls)
			fixture.sandboxes[id] = input.Metadata["runisle-creation"]
			if fixture.createEntered != nil {
				close(fixture.createEntered)
				select {
				case <-fixture.createRelease:
				case <-r.Context().Done():
					return
				}
				fixture.createEntered, fixture.createRelease = nil, nil
			}
			if fixture.transientLost {
				fixture.transientLost = false
				hijacked, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					hijacked.Close()
				}
				return
			}
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]any{"sandboxID": id})
			return
		}
		found := make([]map[string]any, 0)
		for id, owner := range fixture.sandboxes {
			if r.URL.Query().Get("metadata") == "runisle-creation="+owner {
				found = append(found, map[string]any{"sandboxID": id, "metadata": map[string]string{"runisle-creation": owner}})
			}
		}
		json.NewEncoder(w).Encode(found)
	case strings.HasPrefix(r.URL.Path, "/sandboxes/"), strings.HasPrefix(r.URL.Path, "/v2/sandboxes/"):
		if !teamKey {
			w.WriteHeader(401)
			return
		}
		relative := r.URL.Path[strings.LastIndex(r.URL.Path, "sandboxes/")+len("sandboxes/"):]
		id, action, _ := strings.Cut(relative, "/")
		owner, ok := fixture.sandboxes[id]
		if !ok {
			w.WriteHeader(404)
			return
		}
		if r.Method == http.MethodDelete {
			fixture.deleteCalls++
			fixture.deleteKey = key
			delete(fixture.sandboxes, id)
			w.WriteHeader(204)
			return
		}
		if action == "timeout" && r.Method == http.MethodPost {
			var input struct {
				Timeout int `json:"timeout"`
			}
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.Timeout < 1 {
				w.WriteHeader(400)
				return
			}
			if fixture.timeoutDeadline == nil {
				fixture.timeoutDeadline = map[string]time.Time{}
			}
			fixture.timeoutCalls++
			fixture.timeoutDeadline[id] = time.Now().Add(time.Duration(input.Timeout) * time.Second)
			if fixture.loseTimeoutReceipt {
				fixture.loseTimeoutReceipt = false
				if connection, _, err := w.(http.Hijacker).Hijack(); err == nil {
					_ = connection.Close()
					return
				}
			}
			w.WriteHeader(204)
			return
		}
		if action == "connect" {
			fixture.connectCalls++
		}
		end := fixture.timeoutDeadline[id]
		if end.IsZero() {
			end = time.Now().Add(120 * time.Second)
		}
		json.NewEncoder(w).Encode(map[string]any{"sandboxID": id, "state": "running", "envdVersion": "0.10.0", "envdAccessToken": "fixture-envd",
			"cpuCount": max(1, fixture.computeCPU), "memoryMB": max(512, fixture.computeMemory),
			"endAt": end, "metadata": map[string]string{"runisle-creation": owner}})
	case r.URL.Path == "/health", r.URL.Path == "/files", strings.HasPrefix(r.URL.Path, "/process.Process/"):
		id := r.Header.Get("E2b-Sandbox-Id")
		u, _, _ := r.BasicAuth()
		if _, ok := fixture.sandboxes[id]; !ok || key != "" || r.Header.Get("X-Access-Token") != "fixture-envd" || u != "agent" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(204)
		case "/files":
			fmt.Fprint(w, testBuildMarker)
		case "/process.Process/Start":
			var header [5]byte
			if _, err := io.ReadFull(r.Body, header[:]); err != nil {
				w.WriteHeader(400)
				return
			}
			var input struct {
				Process struct {
					Command string   `json:"cmd"`
					Args    []string `json:"args"`
				} `json:"process"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, int64(binary.BigEndian.Uint32(header[1:])))).Decode(&input); err != nil {
				w.WriteHeader(400)
				return
			}
			if fixture.probeVersions != nil {
				key := strings.TrimSpace(input.Process.Command + " " + strings.Join(input.Process.Args, " "))
				if output, ok := fixture.probeVersions[key]; ok {
					fixtureStream(w, fmt.Sprintf(`{"event":{"data":{"stdout":%q}}}`, base64.StdEncoding.EncodeToString([]byte(output))), `{"event":{"end":{"exited":true,"exitCode":0}}}`)
					return
				}
			}
			switch input.Process.Command {
			case "/usr/bin/id":
				fixtureStream(w, `{"event":{"data":{"stdout":"MTAwMAo="}}}`, `{"event":{"end":{"exited":true}}}`)
			case "/usr/bin/stat":
				permissions := "0:8124\n" + strings.Repeat("0:41ed\n", 4)
				fixtureStream(w, fmt.Sprintf(`{"event":{"data":{"stdout":%q}}}`, base64.StdEncoding.EncodeToString([]byte(permissions))),
					`{"event":{"end":{"exited":true}}}`)
			case "/usr/bin/uname", "/usr/local/go/bin/go", "/usr/bin/go":
				if fixture.probeGoVersion == "" {
					w.WriteHeader(422)
					return
				}
				output := "x86_64\n"
				if input.Process.Command != "/usr/bin/uname" {
					output = "go version go" + fixture.probeGoVersion + " linux/amd64\n"
				}
				fixtureStream(w, fmt.Sprintf(`{"event":{"data":{"stdout":%q}}}`, base64.StdEncoding.EncodeToString([]byte(output))),
					`{"event":{"end":{"exited":true,"exitCode":0}}}`)
			case "/usr/bin/printf":
				fixture.execCalls++
				fixtureStream(w, `{"event":{"data":{"stdout":"aGVsbG8K"}}}`, `{"event":{"end":{"exited":true,"exitCode":7}}}`)
			case "/usr/bin/true":
				fixture.execCalls++
				w.Header().Set("Content-Type", "application/connect+json")
				fixtureWriteFrame(w, 0, `{"event":{"start":{"pid":4}}}`)
			default:
				w.WriteHeader(422)
			}
		case "/process.Process/Connect":
			fixture.reconnect++
			fixtureStream(w, "", `{"event":{"end":{"exited":true}}}`)
		default:
			w.WriteHeader(404)
		}
	default:
		w.WriteHeader(404)
	}
}

func fixtureStream(w http.ResponseWriter, output, end string) {
	w.Header().Set("Content-Type", "application/connect+json")
	var body bytes.Buffer
	fixtureWriteFrame(&body, 0, `{"event":{"start":{"pid":4}}}`)
	if output != "" {
		fixtureWriteFrame(&body, 0, output)
	}
	fixtureWriteFrame(&body, 0, end)
	fixtureWriteFrame(&body, 2, `{}`)
	w.Write(body.Bytes())
}

func fixtureWriteFrame(w io.Writer, flag byte, message string) {
	var header [5]byte
	header[0] = flag
	binary.BigEndian.PutUint32(header[1:], uint32(len(message)))
	w.Write(header[:])
	io.WriteString(w, message)
}
