package httpapi

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"runisle/contracts"
	"runisle/internal/connector"
	"runisle/internal/platform"
)

func TestPostgresDirectoryConnectorRecovery(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh to run PostgreSQL tests")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	registry, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	objects := filepath.Join(t.TempDir(), "objects")
	server := startTestServer(t, ctx, dsn, registry, false, objects)
	owner, token, err := server.Bootstrap(ctx, platform.NewID("connector"), "Directory test", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	_, outsider, err := server.Bootstrap(ctx, platform.NewID("connector"), "Other tenant", "Other owner")
	if err != nil {
		t.Fatal(err)
	}
	proj := requestJSON(t, server, "POST", "/api/v1/projects", token, "connector-project", 0,
		map[string]string{"name": "Client files", "project_kind": "directory"}, 201)
	project := proj["project_id"].(string)
	api := "/api/v1/projects/" + project

	root := t.TempDir()
	write := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), data, mode); err != nil {
			t.Fatal(err)
		}
	}
	data := append(bytes.Repeat([]byte{0x13}, platform.MaxObjectSize), []byte("old")...)
	write("binary", data, 0600)
	write("delete-me", []byte("remove later"), 0600)
	write("keep-with-new-policy", []byte("kept"), 0600)
	write("run\n文件", []byte("#!/bin/sh\n"), 0700)
	write(".env", []byte("fixture-private-data"), 0600)
	if err := os.Symlink("run\n文件", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if outside, err := connector.NewClient(server.URL, outsider); err != nil {
		t.Fatal(err)
	} else if _, err := outside.SyncDirectory(ctx, connector.DirectorySync{Root: root, ProjectID: project}); err == nil {
		t.Fatal("cross-tenant directory publication was accepted")
	}

	var lostChunk, lostPublish, resumeCount atomic.Int32
	var syncKey atomic.Value
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream, err := http.NewRequestWithContext(r.Context(), r.Method, server.URL+r.URL.RequestURI(), r.Body)
		if err != nil {
			http.Error(w, "proxy could not prepare request", 502)
			return
		}
		upstream.ContentLength = r.ContentLength
		upstream.Header = r.Header.Clone()
		res, err := server.Client().Do(upstream)
		if err != nil {
			http.Error(w, "proxy could not forward request", 502)
			return
		}
		defer res.Body.Close()
		switch {
		case r.Method == http.MethodPut && res.StatusCode == 204 && lostChunk.CompareAndSwap(0, 1):
			http.Error(w, "lost response after object write", 503)
			return
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/uploads/"):
			resumeCount.Add(1)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sync") && res.StatusCode == 201:
			key := r.Header.Get("Idempotency-Key")
			if lostPublish.CompareAndSwap(0, 1) {
				syncKey.Store(key)
				http.Error(w, "lost response after publication", 503)
				return
			}
			if lostPublish.CompareAndSwap(1, 2) && syncKey.Load() != key {
				http.Error(w, "publication retry changed its idempotency key", 502)
				return
			}
		}
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	}))
	defer proxy.Close()
	client, err := connector.NewClient(proxy.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	input := connector.DirectorySync{Root: root, ProjectID: project, MountPath: "local"}
	initial, err := client.SyncDirectory(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	expected := int64(len(data) + len("remove later") + len("kept") + len("#!/bin/sh\n"))
	if initial.SourceID == "" || initial.SourceRevisionID == "" || initial.ID == "" || initial.ProjectVersion != 2 ||
		initial.UploadedBytes != expected || initial.ChangedFiles != 5 || initial.Unchanged || resumeCount.Load() != 1 || lostPublish.Load() != 2 {
		t.Fatalf("initial result or resume counts wrong: %+v", initial)
	}
	if _, err := os.Stat(filepath.Join(objects, owner.TenantID, object([]byte("fixture-private-data")).SHA256)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("secret was persisted as a content object")
	}
	input.SourceID, input.BaseRevisionID = initial.SourceID, initial.ID
	next, err := client.SyncDirectory(ctx, input)
	if err != nil || next.UploadedBytes != 0 || next.ChangedFiles != 0 || !next.Unchanged ||
		next.ID != initial.ID || next.SourceRevisionID != initial.SourceRevisionID || next.ProjectVersion != initial.ProjectVersion {
		t.Fatalf("an unchanged client created a new revision or uploaded bytes: %+v %v", next, err)
	}

	stale := input
	stale.BaseRevisionID = platform.NewID("stale")
	_, err = client.SyncDirectory(ctx, stale)
	var problem *platform.Error
	if !errors.As(err, &problem) || problem.Code != "STALE_VERSION" {
		t.Fatalf("stale local base should be rejected, got %v", err)
	}
	copy(data[len(data)-3:], "new")
	write("binary", data, 0600)
	if err := os.Remove(filepath.Join(root, "delete-me")); err != nil {
		t.Fatal(err)
	}
	input.Policy, err = connector.NewPolicy(nil, []string{"keep-with-new-policy"})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := client.SyncDirectory(ctx, input)
	if err != nil || updated.UploadedBytes != 3 || updated.ChangedFiles != 2 || updated.Unchanged ||
		updated.ID == initial.ID || updated.ProjectVersion != 3 ||
		len(updated.Tombstones) != 1 || updated.Tombstones[0] != "delete-me" ||
		len(updated.Retained) != 1 || updated.Retained[0] != (connector.Exclusion{Path: "keep-with-new-policy", Reason: "explicit_exclusion"}) {
		t.Fatalf("expected 3 new bytes and one explicit tombstone: %+v %v", updated, err)
	}

	requestJSON(t, server, "POST", "/api/v1/session-clients", token, "connector-register", 0,
		map[string]string{"client_namespace": "connector"}, 201)
	session := requestJSON(t, server, "POST", "/api/v1/sessions/open", token, "connector-session", 0, map[string]any{
		"client_namespace": "connector", "external_session_ref": "directory-session", "explicit_project_id": project,
		"resume_mode": "new_from_saved_revision", "baseline": map[string]any{"project_revision_manifest_id": updated.ID},
	}, 200)
	workspace := "/api/v1/workspaces/" + session["workspace_ids"].([]any)[0].(string)
	checkpoint := requestJSON(t, server, "POST", workspace+"/checkpoints", token, "connector-checkpoint", 1,
		map[string]string{"target_durability": "host_local"}, 201)
	openArchive := rawRequest(t, server, "POST", workspace+"/exports", token,
		[]byte(`{"checkpoint_id":"`+checkpoint["checkpoint_id"].(string)+`","format":"tar"}`), 200)
	defer openArchive.Body.Close()
	reader := tar.NewReader(openArchive.Body)
	restored := map[string]string{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		raw, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		restored[header.Name] = string(raw)
		if header.Name == "local/link" && header.Linkname != "run\n文件" {
			t.Fatalf("wrong link target: %q", header.Linkname)
		}
		if header.Name == "local/run\n文件" && header.Mode != 0700 {
			t.Fatalf("wrong executable mode: %o", header.Mode)
		}
	}
	if len(restored) != 4 || restored["local/binary"] != string(data) ||
		restored["local/keep-with-new-policy"] != "kept" || restored["local/run\n文件"] != "#!/bin/sh\n" {
		t.Fatal("restored worktree contents, exclusions, or tombstones did not match")
	}
	latest := requestJSON(t, server, "GET", api, token, "", 0, nil, 200)
	if latest["project_revision_manifest_id"] != updated.ID {
		t.Fatal("unexpected durable project revision")
	}
}
