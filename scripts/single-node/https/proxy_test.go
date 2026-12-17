package main

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoutes(t *testing.T) {
	hosts["192.0.2.1:18899"] = true
	req := func(m, p string) *http.Request {
		r := httptest.NewRequest(m, p, nil)
		r.Host = "192.0.2.1:18899"
		return r
	}
	for _, p := range []string{"/", "/index.html", "/assets/index-B5Bq9w_b.js", "/mcp-console", "/api-keys", "/api/v1/mcp/tools", "/api/v1/me", "/projects/prj_1/test-plans/plan_2", "/projects/prj_1/sessions", "/workspaces/ws_d", "/sandboxes/sandbox_a", "/operations/op1", "/lifecycle", "/network-policies", "/api/v1/events?x=2%2F4"} {
		if !allowed(req("GET", p)) {
			t.Errorf("route %q", p)
		}
	}
	for _, p := range []string{"/mcp", "/mcp/", "/mcp?foo=1", "/%6dcp", "/MCP", "//mcp", "/api/v1/../../mcp", "/assets/../mcp", "/api/v1/%2e%2e/mcp", "/api/v1/%252e%252e/mcp", "/api/v1/me%2f../mcp", "/preview", "/ports", "/metrics", "/debug", "/random", "/assets/", "/assets/x.go", "http://127.0.0.1:18898/api/v1/me"} {
		if allowed(req("GET", p)) {
			t.Error("unexpected route")
		}
	}
	r := req("POST", "/api/v1/sessions/open")
	r.Header.Set("Origin", "https://"+r.Host)
	if !allowed(r) {
		t.Error("same-origin request denied")
	}
	r.Header.Set("Origin", "http://"+r.Host)
	if allowed(r) {
		t.Error("origin accepted")
	}
	r.Header.Del("Origin")
	r.Host = "other:18899"
	if allowed(r) {
		t.Error("unexpected host")
	}
	for _, name := range []string{"Connection", "Upgrade"} {
		r := req("GET", "/api/v1/me")
		r.Header.Set(name, "upgrade")
		if allowed(r) {
			t.Error("upgrade denied")
		}
	}
	if allowed(req("DELETE", "/readyz")) || allowed(req("TRACE", "/api/v1/me")) {
		t.Error("unexpected verb")
	}
}

func TestConsoleDocuments(t *testing.T) {
	const host = "192.0.2.2:18899"
	hosts[host] = true
	t.Cleanup(func() { delete(hosts, host) })
	check := func(method, path string, want bool) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Host = host
		if allowed(r) != want {
			t.Errorf("allowed(%s %s) want %t", method, path, want)
		}
	}
	// Keep the rendered routes in frontend/src/app.tsx reachable on reload.
	documents := []string{
		"/login", "/overview", "/projects", "/projects/prj_1", "/projects/prj_1/deletion",
		"/projects/prj_1/environments", "/projects/prj_1/environment-history",
		"/tenants", "/users", "/api-keys", "/settings", "/audit", "/runtime-providers",
		"/hosts", "/volumes", "/hosts/host_1", "/snapshots", "/browser-providers", "/mcp-console",
		"/templates", "/templates/build_1", "/image-catalog", "/image-catalog/image_1",
		"/environment-profiles", "/environment-profiles/profile_1", "/sandboxes",
		"/lifecycle", "/network-policies", "/sandboxes/sbx_1", "/operations", "/operations/op_1",
	}
	for _, method := range []string{"GET", "HEAD"} {
		for _, path := range documents {
			check(method, path, true)
		}
		check(method, "/environment-profiles/"+strings.Repeat("a", 128), true)
		check(method, "/environment-profiles/profile_1/?tab=details", true)
		for _, suffix := range []string{"/profile_1", "..", "_invalid", "profile_1/archive", "profile_1%2farchive", strings.Repeat("a", 129)} {
			check(method, "/environment-profiles/"+suffix, false)
		}
		check(method, "/mcp", false)
	}
	for _, method := range []string{"POST", "PATCH", "PUT", "DELETE", "OPTIONS"} {
		check(method, "/environment-profiles/profile_1", false)
	}
}

func TestRelay(t *testing.T) {
	hosts["localhost:18899"] = true
	raw := make([]byte, 32)
	if _, e := rand.Read(raw); e != nil {
		t.Fatal(e)
	}
	secret := hex.EncodeToString(raw)
	proxy := proxy(secret)
	r := httptest.NewRequest("GET", "/api/v1/auth/session", nil)
	r.Host = "localhost:18899"
	r.Header.Set("X-RunIsle-Proxy-Token", rand.Text())
	r.Header.Add("X-RunIsle-Proxy-Token", rand.Text())
	r.Header.Add("X-RunIsle-Proxy-Origin", "invalid")
	r.Header.Set("X-CSRF-Token", rand.Text())
	r.Header.Set("X-RunIsle-Console", "1")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(&http.Cookie{Name: "other", Value: rand.Text()})
	value := rand.Text()
	r.AddCookie(&http.Cookie{Name: sessionName, Value: value})
	if !allowed(r) {
		t.Fatal("expected permitted")
	}
	out := r.Clone(r.Context())
	proxy.Rewrite(&httputil.ProxyRequest{In: r, Out: out})
	if out.URL.Host != upstream || len(out.Header.Values("X-RunIsle-Proxy-Token")) != 1 || out.Header.Get("X-RunIsle-Proxy-Token") != secret || out.Header.Get("X-RunIsle-Proxy-Origin") != "https://localhost:18899" || out.Header.Get("Cookie") != sessionName+"="+value || out.Header.Get("X-CSRF-Token") != r.Header.Get("X-CSRF-Token") || out.Header.Get("X-RunIsle-Console") != "1" || out.Header.Get("Sec-Fetch-Site") != "same-origin" {
		t.Fatal("relay header mismatch")
	}
	r.Header.Add("Cookie", sessionName+"="+rand.Text())
	if allowed(r) {
		t.Fatal("duplicate cookies permitted")
	}
	r.URL.Path = "/login"
	out = r.Clone(r.Context())
	proxy.Rewrite(&httputil.ProxyRequest{In: r, Out: out})
	if out.Header.Get("Cookie") != "" || out.Header.Get("X-RunIsle-Proxy-Token") != "" || out.Header.Get("X-RunIsle-Proxy-Origin") != "" {
		t.Fatal("credential propagated to a static resource")
	}
	c := &http.Cookie{Name: sessionName, Value: value, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode}
	response := &http.Response{Header: make(http.Header)}
	response.Header.Set("Set-Cookie", c.String())
	if proxy.ModifyResponse(response) != nil || response.Header.Get("Set-Cookie") != c.String() {
		t.Fatal("invalid cookie handling")
	}
	c.Secure = false
	response.Header.Set("Set-Cookie", c.String())
	if proxy.ModifyResponse(response) == nil {
		t.Fatal("unprotected cookie")
	}
}
func TestHosts(t *testing.T) {
	const loop = "https://127.0.0.1:18899,https://localhost:18899"
	if _, e := parseHosts(loop + ",https://192.168.1.3:18899"); e != nil {
		t.Fatal(e)
	}
	for _, origin := range []string{"http://localhost:18899", "https://localhost:18899", "https://127.0.0.1:18899/", "https://0.0.0.0:18899", "https://192.168.1.3:18900", "https://example.org:18899", "*", "https://[::1]:18899"} {
		if _, e := parseHosts(loop + "," + origin); e == nil {
			t.Error("unexpected origin")
		}
	}
}
func TestSecretFile(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "test")
	if e := os.WriteFile(f, []byte(strings.Repeat("a", 65)), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := privateFile(f, 65); e != nil {
		t.Fatal(e)
	}
	if _, e := privateFile(f, 64); e == nil {
		t.Error("size")
	}
	if e := os.Symlink(f, f+".link"); e != nil {
		t.Fatal(e)
	}
	if _, e := privateFile(f+".link", 65); e == nil {
		t.Error("symlink")
	}
	if e := os.Link(f, f+".copy"); e != nil {
		t.Fatal(e)
	}
	if _, e := privateFile(f, 65); e == nil {
		t.Error("hardlink")
	}
}

func TestNativeMCP(t *testing.T) {
	const name = "192.168.100.170:18899"
	hosts[name] = true
	t.Cleanup(func() { delete(hosts, name) })
	req := func(method, path string) *http.Request {
		r := httptest.NewRequest(method, path, nil)
		r.Host = name
		r.RemoteAddr = "192.168.8.8:34567"
		return r
	}
	for _, ip := range []string{"127.0.0.1", "10.0.0.1", "172.16.0.2", "172.31.255.254", "192.168.1.10"} {
		for _, method := range []string{"GET", "POST", "DELETE"} {
			r := req(method, "/mcp")
			r.RemoteAddr = ip + ":34567"
			if !allowed(r) {
				t.Errorf("%s from %s", method, ip)
			}
		}
	}
	for _, ip := range []string{"", "172.32.0.1:1", "203.0.113.2:2", "169.254.1.1:2", "[::1]:2", "[::ffff:10.0.0.1]:2", "10.0.0.1"} {
		r := req("POST", "/mcp")
		r.RemoteAddr = ip
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
		if allowed(r) {
			t.Errorf("unexpected peer %q", ip)
		}
	}
	for _, path := range []string{"/mcp/", "/mcp?", "/mcp?key=a", "/%6dcp", "/m%63p", "/mcp%2f", "//mcp", "/MCP", "/mcp/..", "/api/v1/../mcp"} {
		if allowed(req("POST", path)) {
			t.Errorf("alias %q", path)
		}
	}
	for _, method := range []string{"OPTIONS", "HEAD", "CONNECT", "PUT", "PATCH", "TRACE"} {
		if allowed(req(method, "/mcp")) {
			t.Errorf("unexpected %s", method)
		}
	}
	for _, key := range []string{"Cookie", "Origin", "Sec-Fetch-Site", "X-RunIsle-Console", "X-CSRF-Token", "Upgrade"} {
		r := req("POST", "/mcp")
		r.Header.Set(key, "")
		if allowed(r) {
			t.Errorf("accepted browser header %s", key)
		}
	}
	r := req("POST", "/mcp")
	r.TLS = &tls.ConnectionState{ServerName: "localhost"}
	if allowed(r) {
		t.Fatal("mismatched SNI")
	}
	r.TLS.ServerName = ""
	r.Header.Set("Sec-Fetch-Mode", "cors") // Native fetch clients may set this too.
	r.Header.Set("Authorization", "Bearer "+rand.Text())
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	r.Header.Set("Mcp-Method", "subscriptions/listen")
	r.Header.Set("X-RunIsle-Proxy-Token", rand.Text())
	r.Header.Set("X-RunIsle-Proxy-Origin", "https://"+name)
	if !allowed(r) {
		t.Fatal("native request rejected")
	}
	out := r.Clone(r.Context())
	p := proxy(rand.Text())
	p.Rewrite(&httputil.ProxyRequest{In: r, Out: out})
	for _, k := range []string{"Authorization", "Accept", "Mcp-Protocol-Version", "Mcp-Method"} {
		if out.Header.Get(k) != r.Header.Get(k) {
			t.Fatalf("lost %s", k)
		}
	}
	if out.URL.Host != upstream || out.URL.Path != "/mcp" || out.Header.Get("X-RunIsle-Proxy-Token") != "" || out.Header.Get("X-RunIsle-Proxy-Origin") != "" {
		t.Fatal("MCP binding violated")
	}
	r.Header.Add("Authorization", "Bearer "+rand.Text())
	if allowed(r) {
		t.Fatal("duplicate bearer accepted")
	}
	res := &http.Response{Request: out, Header: make(http.Header)}
	res.Header.Set("Content-Type", "text/event-stream")
	if p.ModifyResponse(res) != nil || res.Header.Get("Content-Type") != "text/event-stream" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("stream response")
	}
	res.Header.Set("Location", "/login")
	if p.ModifyResponse(res) == nil {
		t.Fatal("redirect")
	}
	res.Header.Del("Location")
	res.Header.Set("Set-Cookie", "test=1")
	if p.ModifyResponse(res) == nil {
		t.Fatal("cookie")
	}
}
