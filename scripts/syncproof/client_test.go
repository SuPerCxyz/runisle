//go:build linux

package syncproof_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"runisle/contracts"
	"runisle/internal/connector"
	"runisle/internal/httpapi"
	"runisle/internal/platform"
)

type row = map[string]any
type harness struct {
	*testing.T
	ctx    context.Context
	server *httptest.Server
	client *connector.Client
	token  string
}

func setup(t *testing.T) (*harness, *harness) {
	t.Helper()
	dsn := os.Getenv("RUNISLE_MIXED_PROOF_DSN")
	if dsn == "" {
		t.Skip("requires scripts/test-mixed-sync.sh --loopback")
	}
	if !regexp.MustCompile(`^postgres://postgres:[a-f0-9]{48}@127\.0\.0\.1:[0-9]{1,5}/mixed_proof\?sslmode=disable$`).MatchString(dsn) {
		t.Fatal("dedicated loopback PG required")
	}
	ctx := t.Context()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := platform.Open(ctx, dsn, log)
	if err != nil {
		t.Fatal("local database unavailable")
	}
	t.Cleanup(db.Close)
	if err := db.Migrate(ctx); err != nil {
		t.Fatal("migration failed")
	}
	if err := db.ConfigureObjects(filepath.Join(t.TempDir(), "objects")); err != nil {
		t.Fatal(err)
	}
	registry, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(httpapi.New(db, registry, log))
	t.Cleanup(server.Close)
	newUser := func() *harness {
		_, token, err := db.Bootstrap(ctx, platform.NewID("tenant"), "Sync proof", "Owner")
		if err != nil {
			t.Fatal(err)
		}
		client, err := connector.NewClient(server.URL, token)
		if err != nil {
			t.Fatal(err)
		}
		return &harness{t, ctx, server, client, token}
	}
	return newUser(), newUser()
}
func (h *harness) request(method, path string, version int, reader io.Reader, status int) *http.Response {
	h.Helper()
	r, err := http.NewRequestWithContext(h.ctx, method, h.server.URL+"/api/v1"+path, reader)
	if err != nil {
		h.Fatal(err)
	}
	if method != "GET" {
		r.Header.Set("Idempotency-Key", platform.NewID("request"))
		r.Header.Set("Content-Type", "application/json")
		if method == "PUT" {
			r.Header.Set("Content-Type", "application/octet-stream")
		}
	}
	if version > 0 {
		r.Header.Set("If-Match", strconv.Quote(strconv.Itoa(version)))
	}
	r.Header.Set("Authorization", "Bearer "+h.token)
	response, err := h.server.Client().Do(r)
	if err != nil {
		h.Fatal("failed local request")
	}
	if response.StatusCode != status {
		defer response.Body.Close()
		var details row
		_ = json.NewDecoder(response.Body).Decode(&details)
		h.Fatalf("%s %s expected %d got %d %v", method, path, status, response.StatusCode, details["code"])
	}
	return response
}
func (h *harness) call(method, path string, version int, body any, status int) row {
	h.Helper()
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			h.Fatal(err)
		}
	}
	resp := h.request(method, path, version, bytes.NewReader(data), status)
	defer resp.Body.Close()
	var out row
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		h.Fatal(err)
	}
	return out
}
func (h *harness) get(path string) row { h.Helper(); return h.call("GET", path, 0, nil, 200) }
func (h *harness) readArchive(workspace, cp string) map[string]string {
	h.Helper()
	body, _ := json.Marshal(row{"checkpoint_id": cp, "format": "tar"})
	response := h.request("POST", workspace+"/exports", 0, bytes.NewReader(body), 200)
	defer response.Body.Close()
	reader := tar.NewReader(response.Body)
	files := map[string]string{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			h.Fatal(err)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
			content, err := io.ReadAll(io.LimitReader(reader, 5<<20))
			if err != nil || int64(len(content)) != header.Size {
				h.Fatal("short archive")
			}
			files[header.Name] = string(content)
		case tar.TypeSymlink:
			files[header.Name] = "symlink:" + header.Linkname
		default:
			h.Fatal("unexpected export type")
		}
	}
	return files
}
