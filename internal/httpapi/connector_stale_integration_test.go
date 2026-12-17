//go:build linux

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"runisle/internal/platform"
)

func TestPostgresConnectorStaleComparison(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	exe := filepath.Join(t.TempDir(), "connector")
	if err := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", exe, "../../cmd/runisle-connector").Run(); err != nil {
		t.Fatal("build CLI")
	}
	server, _ := startMCPObjectTest(t, ctx, dsn, filepath.Join(t.TempDir(), "objects"))
	_, token, err := server.Bootstrap(ctx, platform.NewID("preview"), "Preview", "Owner")
	if err != nil {
		t.Fatal("bootstrap failed")
	}
	id := requestJSON(t, server, "POST", "/api/v1/projects", token, "create-directory", 0, map[string]string{"name": "Preview", "project_kind": "directory"}, 201)["project_id"].(string)
	api := "/api/v1/projects/" + id
	current := func() map[string]any { return requestJSON(t, server, "GET", api, token, "", 0, nil, 200) }
	var revoke atomic.Bool
	var removed atomic.Int32
	var identity string
	var version int
	metered := &transferMeter{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && strings.Contains(r.URL.Path, "/sources/") && revoke.CompareAndSwap(true, false) {
			request, err := http.NewRequestWithContext(ctx, "DELETE", server.URL+api+"/identities/"+identity, nil)
			if err != nil {
				w.WriteHeader(500)
				return
			}
			request.Header.Set("Authorization", "Bearer "+token)
			request.Header.Set("Idempotency-Key", "identity-revoke")
			request.Header.Set("If-Match", fmt.Sprintf(`"%d"`, version))
			response, err := server.Client().Do(request)
			if err != nil {
				w.WriteHeader(500)
				return
			}
			response.Body.Close()
			removed.Store(int32(response.StatusCode))
		}
		server.Config.Handler.ServeHTTP(w, r)
	})}
	proxy := httptest.NewServer(metered)
	defer proxy.Close()
	parent, state := t.TempDir(), t.TempDir()
	ours, theirs := filepath.Join(parent, "private-source"), filepath.Join(parent, "newer")
	if os.Mkdir(ours, 0700) != nil || os.Mkdir(theirs, 0700) != nil || os.Chmod(state, 0700) != nil {
		t.Fatal("create fixture directories")
	}
	const name = "private-file"
	write := func(root, file, value string) {
		if err := os.WriteFile(filepath.Join(root, file), []byte(value), 0600); err != nil {
			t.Fatal("write fixture")
		}
	}
	run := func(root, want string, args ...string) map[string]any {
		t.Helper()
		args = append(args, "--root", root)
		if args[0] != "sync" {
			args = append(args, "--authorized-root", parent, "--state-dir", state)
		}
		command := exec.CommandContext(ctx, exe, args...)
		command.Env = []string{"RUNISLE_CONNECTOR_API_KEY=" + token, "RUNISLE_CONNECTOR_API_URL=" + proxy.URL}
		var logs, out bytes.Buffer
		command.Stderr, command.Stdout = &logs, &out
		err := command.Run()
		for _, piece := range []string{token, parent, state, name, "secret-content", "workspace_token", "connector_proof"} {
			if bytes.Contains(logs.Bytes(), []byte(piece)) || bytes.Contains(out.Bytes(), []byte(piece)) {
				t.Fatal("CLI leaked credential, contents or non-public path")
			}
		}
		if want != "" {
			if err == nil || out.Len() != 0 || !strings.Contains(logs.String(), want) {
				t.Fatalf("expected %q", want)
			}
			if want == "STALE_VERSION" && bytes.Contains(logs.Bytes(), []byte("local_only=")) {
				t.Fatal("revoked binding exposed counts")
			}
			return nil
		}
		var payload map[string]any
		if err != nil || logs.Len() != 0 || json.Unmarshal(out.Bytes(), &payload) != nil {
			t.Fatalf("%s failed", args[0])
		}
		return payload
	}

	write(ours, name, "base")
	write(ours, "remove", "previous")
	original := run(ours, "", "sync", "--project", id, "--mount", "src")
	const rev = "project_revision_manifest_id"
	source, base := original["source_id"].(string), original[rev].(string)
	binding := run(ours, "", "register", "--project", id, "--source", source, "--base", base)
	identity = binding["identity_id"].(string)
	write(theirs, name, "incoming")
	write(theirs, "new", "additional")
	latest := run(theirs, "", "sync", "--project", id, "--source", source, "--base", base)
	version = int(current()["version"].(float64))
	beforeUploads, beforeWrites, beforeBytes := metered.uploads.Load(), metered.publications.Load(), metered.bytes.Load()
	write(ours, name, "secret-content")
	write(ours, "local", "unpublished")
	write(ours, ".env", "secret-content")
	if os.Remove(filepath.Join(ours, "remove")) != nil {
		t.Fatal("delete fixture")
	}
	const counts = "local_only=1 incoming_only=1 same_change=1 conflicts=1"
	run(ours, counts, "sync-local", "--base", base)
	run(ours, counts, "sync", "--project", id, "--source", source, "--base", base)
	run(ours, "same_change=1 conflicts=0", "sync-local", "--base", base, "--exclude", name)
	revoke.Store(true)
	run(ours, "STALE_VERSION", "sync-local", "--base", base)
	if removed.Load() != 200 {
		t.Fatal("revoke did not take effect during preview")
	}
	if metered.uploads.Load() != beforeUploads || metered.publications.Load() != beforeWrites || metered.bytes.Load() != beforeBytes || current()[rev] != latest[rev] {
		t.Fatal("preview uploaded content or advanced project")
	}
	if content, err := os.ReadFile(filepath.Join(ours, name)); err != nil || string(content) != "secret-content" {
		t.Fatal("unsaved local bytes changed")
	}
	for revID, expected := range map[string]string{base: "base", latest[rev].(string): "incoming"} {
		files := requestJSON(t, server, "GET", api+"/revisions/"+revID+"/sources/"+source, token, "", 0, nil, 200)["files"].([]any)
		found := false
		for _, item := range files {
			file := item.(map[string]any)
			if file["path"] == name && file["sha256"] == object([]byte(expected)).SHA256 {
				found = true
			}
		}
		if !found {
			t.Fatal("immutable base or incoming version lost")
		}
	}
	t.Log("CLI local_only=1 incoming_only=1 same_change=1 conflicts=1, exclusion and in-flight revocation checked, no transfer")
}
