package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"runisle/contracts"
	"runisle/internal/httpapi"
	"runisle/internal/platform"
)

func TestRetiredPreviewFlags(t *testing.T) {
	for _, mode := range []string{"serve", "worker", "mcp-stdio"} {
		for _, key := range []string{"RUNISLE_PREVIEW_ORIGIN", "RUNISLE_PREVIEW_LISTEN"} {
			t.Run(mode+"-"+key, func(t *testing.T) {
				t.Setenv(key, "retired")
				t.Setenv("RUNISLE_DATABASE_URL", "")
				t.Setenv("RUNISLE_DATABASE_URL_FILE", "")
				err := run(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), []string{mode})
				var problem *platform.Error
				if !errors.As(err, &problem) || problem.Code != "FEATURE_DISABLED" {
					t.Fatalf("legacy flag was not rejected before connection: %v", err)
				}
			})
		}
	}
}

func TestRetiredConsoleIngress(t *testing.T) {
	schemas, err := contracts.Load()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = os.WriteFile(filepath.Join(root, "index.html"), []byte("console-index"), 0600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err = registerConsole(mux, httpapi.New(nil, schemas, slog.Default()), root); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/ports", "/preview", "/preview/old", "/api/v1/sandboxes/demo/port-mappings", "/api/v1/sandboxes/demo/port-mappings/item/tickets"} {
		r := httptest.NewRecorder()
		mux.ServeHTTP(r, httptest.NewRequest("GET", path, nil))
		if r.Code != 410 || !strings.Contains(r.Body.String(), "FEATURE_DISABLED") || r.Header().Get("Location") != "" || r.Header().Get("Set-Cookie") != "" {
			t.Fatalf("retired route %s returned %d", path, r.Code)
		}
	}
	for _, path := range []string{"/projects", "/workspaces", "/test-plans"} {
		r := httptest.NewRecorder()
		mux.ServeHTTP(r, httptest.NewRequest("GET", path, nil))
		if r.Code != 200 || r.Body.String() != "console-index" {
			t.Fatalf("console route %s was blocked", path)
		}
	}
}
