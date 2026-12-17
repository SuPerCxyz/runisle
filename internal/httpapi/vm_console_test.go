package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"runisle/contracts"
	"runisle/internal/platform"
)

// Exercise both console authentication methods against a real custom upload
// and failed build created via the independent REST client.
func vmConsoleChecker(t *testing.T, ctx context.Context, s *testServer, registry *contracts.Registry, a platform.Actor, key string) func(map[string]any, string) {
	t.Helper()
	const origin = "https://studio.test:18899"
	proxy := fmt.Sprintf("%x", sha256.Sum256([]byte(rand.Text())))
	var first string
	if err := s.InitializeWebAdmin(ctx, a.TenantID, a.UserID, func(p string) error { first = p; return nil }); err != nil {
		t.Fatal(err)
	}
	sess, _, err := s.WebLogin(ctx, a.TenantID, origin, "admin", first, platform.NewID("req"))
	if err != nil {
		t.Fatal(err)
	}
	pw := rand.Text()
	if err = s.ChangeWebPassword(ctx, platform.Command{Actor: sess.Actor, RequestID: platform.NewID("req")}, first, pw); err != nil {
		t.Fatal(err)
	}
	sess, cookie, err := s.WebLogin(ctx, a.TenantID, origin, "admin", pw, platform.NewID("req"))
	if err != nil {
		t.Fatal(err)
	}
	web, err := NewWeb(s.Service, registry, slog.New(slog.NewTextHandler(io.Discard, nil)), a.TenantID, origin, proxy)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(web)
	t.Cleanup(srv.Close)
	return func(v map[string]any, action string) {
		t.Helper()
		path := srv.URL + "/api/v1/vm-images/" + v["template_revision_id"].(string)
		for _, useCookie := range []bool{true, false} {
			method, url, payload, content, want := "POST", path+"/"+action, []byte("{}"), "application/json", 403
			switch action {
			case "read":
				method, url, want = "GET", path, 200
			case "upload":
				method, url, payload, content = "PUT", path+"/chunks/0?part=0", []byte("x"), "application/octet-stream"
			}
			req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("X-RunIsle-Console", "1")
			req.Header.Set("Content-Type", content)
			if method == "POST" {
				req.Header.Set("Idempotency-Key", platform.NewID("cmd"))
				req.Header.Set("If-Match", fmt.Sprintf(`"%d"`, int(v["version"].(float64))))
			}
			if method == "PUT" {
				req.Header.Set("X-Chunk-SHA256", fmt.Sprintf("%x", sha256.Sum256(payload)))
			}
			if useCookie {
				req.AddCookie(&http.Cookie{Name: webCookie, Value: cookie})
				req.Header.Set("Origin", origin)
				req.Header.Set("X-RunIsle-Proxy-Origin", origin)
				req.Header.Set("X-RunIsle-Proxy-Token", proxy)
				req.Header.Set("X-CSRF-Token", sess.CSRF)
			} else {
				req.Header.Set("Authorization", "Bearer "+key)
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var result map[string]any
			err = json.NewDecoder(resp.Body).Decode(&result)
			resp.Body.Close()
			if err != nil || resp.StatusCode != want {
				t.Fatalf("console %s cookie=%v got %d", action, useCookie, resp.StatusCode)
			}
			if action == "read" {
				actions := result["actions"].([]any)
				if slices.Contains(actions, "build") || v["kind"] == "custom" && (slices.Contains(actions, "retry") || slices.Contains(actions, "complete") || len(result["packages"].([]any)) != 0) {
					t.Fatal("console advertised build")
				}
			}
		}
	}
}
