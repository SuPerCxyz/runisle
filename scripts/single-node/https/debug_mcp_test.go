//go:build mcpdebug

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestDebugMCPRestricted(t *testing.T) {
	t.Chdir(t.TempDir())
	hosts[debugHost] = true
	t.Cleanup(func() { delete(hosts, debugHost) })
	check := func(addr, host, method, path, header string) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Host = host
		r.RemoteAddr = addr
		r.Header.Set("X-Forwarded-For", "192.168.100.123")
		if header != "" {
			r.Header.Set(header, "demo")
		}
		w := httptest.NewRecorder()
		debugHandler().ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatal("debug restrictions failed")
		}
	}
	const peer = "192.168.100.22:41000"
	check(peer, debugHost, "POST", "/mcp", "")
	if err := os.WriteFile("enabled", []byte(debugHost+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if !debugEnabled() {
		t.Fatal("flag")
	}
	for _, a := range []string{"192.168.99.1:80", "192.168.101.1:900", "127.0.0.1:2", "[::1]:80", "198.51.100.1:22", "bad"} {
		check(a, debugHost, "POST", "/mcp", "")
	}
	for _, p := range []string{"/", "/readyz", "/api/v1/me", "/mcp/", "/%6dcp", "/mcp?x=1"} {
		check(peer, debugHost, "GET", p, "")
	}
	for _, h := range []string{"Cookie", "Origin", "Sec-Fetch-Site", "X-CSRF-Token", "Upgrade"} {
		check(peer, debugHost, "POST", "/mcp", h)
	}
	check(peer, "localhost:18897", "GET", "/mcp", "")
	check(peer, debugHost, "OPTIONS", "/mcp", "")
	if err := os.Chmod("enabled", 0644); err != nil {
		t.Fatal(err)
	}
	check(peer, debugHost, "POST", "/mcp", "")
}

func TestDebugSourceConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	hosts[debugHost] = true
	t.Cleanup(func() { delete(hosts, debugHost) })
	if err := os.WriteFile("enabled", []byte(debugHost+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const file = "source-cidr"
	check := func(want string) {
		t.Helper()
		got, err := debugSource()
		if want != "" {
			if err != nil || got.String() != want {
				t.Fatalf("source = %v, %v; want %s", got, err, want)
			}
			return
		}
		if err == nil || debugAllowed(debugRequest("192.168.100.40:8000")) {
			t.Fatal("invalid configuration must fail closed even on default LAN")
		}
	}
	check("192.168.100.0/24")
	for _, raw := range []string{"", "0.0.0.0/0", "0.0.0.0/0\r\n", " 0.0.0.0/0\n", "0.0.0.0/0\n\n", "0.0.0.0/0\n10.0.0.0/8\n", "10.0.0.1/8\n", "10.0.0.0/08\n", "0.0.0.0/33\n", "::/0\n", "::ffff:0.0.0.0/96\n", "*\n"} {
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		check("")
	}
	if err := os.WriteFile(file, []byte("0.0.0.0/0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check("0.0.0.0/0")
	if err := os.Chmod(file, 0644); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := os.Chmod(file, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file, "other"); err != nil {
		t.Fatal(err)
	}
	if err := os.Link("other", file); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", file); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := os.Remove("other"); err != nil {
		t.Fatal(err)
	}
	check("")
}

func debugRequest(peer string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	r.Host = debugHost
	r.RemoteAddr = peer
	return r
}

func TestDebugSourceScope(t *testing.T) {
	t.Chdir(t.TempDir())
	const tlsHost = "192.168.100.170:18899"
	for _, name := range []string{debugHost, tlsHost} {
		previous, exists := hosts[name]
		hosts[name] = true
		t.Cleanup(func() {
			if exists {
				hosts[name] = previous
			} else {
				delete(hosts, name)
			}
		})
	}
	if err := os.WriteFile("enabled", []byte(debugHost+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const external = "203.0.113.10:41000"
	r := debugRequest(external)
	r.Header.Set("Forwarded", "for=192.168.100.88")
	r.Header.Set("X-Forwarded-For", "192.168.100.88")
	r.Header.Set("X-Real-IP", "192.168.100.88")
	if debugAllowed(r) || !debugAllowed(debugRequest("192.168.100.10:1234")) {
		t.Fatal("default source policy")
	}
	for _, cidr := range []string{"203.0.113.10/32", "0.0.0.0/0"} {
		if err := os.WriteFile("source-cidr", []byte(cidr+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if !debugAllowed(r) || debugAllowed(debugRequest("203.0.113.11:80")) != (cidr == "0.0.0.0/0") {
			t.Fatalf("source %s", cidr)
		}
	}
	for _, peer := range []string{"127.0.0.1:80", "192.168.100.40:2", "10.0.0.1:443", "172.20.0.1:10", external} {
		for _, method := range []string{"POST", "GET", "DELETE"} {
			req := debugRequest(peer)
			req.Method = method
			req.Header.Set("Mcp-Method", "subscriptions/listen")
			req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Authorization", "Bearer synthetic")
			if !debugAllowed(req) {
				t.Fatalf("valid native %s from %s", method, peer)
			}
		}
	}
	for _, peer := range []string{"[::1]:80", "[::ffff:192.168.100.88]:80", "", "203.0.113.1", "bad"} {
		if debugAllowed(debugRequest(peer)) {
			t.Fatalf("invalid peer %q", peer)
		}
	}
	r.Host = tlsHost
	if allowed(r) || debugAllowed(r) {
		t.Fatal("debug scope must not extend to HTTPS")
	}
	r.Host = debugHost
	for _, key := range []string{"Cookie", "Origin", "Sec-Fetch-Site", "X-RunIsle-Console", "X-CSRF-Token", "Upgrade"} {
		r.Header.Set(key, "")
		if debugAllowed(r) {
			t.Fatalf("accepted %s", key)
		}
		r.Header.Del(key)
	}
	r.Header.Add("Authorization", "Bearer synthetic")
	r.Header.Add("Authorization", "Bearer duplicate")
	if debugAllowed(r) {
		t.Fatal("accepted multiple authorizations")
	}
	if err := os.Remove("enabled"); err != nil {
		t.Fatal(err)
	}
	if debugAllowed(debugRequest(external)) {
		t.Fatal("CIDR enabled a disabled service")
	}
}
