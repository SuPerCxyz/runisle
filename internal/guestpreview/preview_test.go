package guestpreview

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPreviewBounds(t *testing.T) {
	for _, path := range []string{"/", "/main.css", "/dist/asset.93.png", "/pages/index.html"} {
		if !(Request{Execution: "exec_1", Port: 8000, Path: path}).Valid() {
			t.Fatal("rejected authorized resource", path)
		}
	}
	for _, path := range []string{"//elsewhere/main.html", "/../system.txt", "/%252e/foo.txt", "/code.js", "/test.txt?v=1", "/view.html#frag", "/app\\index.html", "/.git/config.txt", "/assets/./file.txt"} {
		if AllowedPath(path) {
			t.Fatal("accepted unsafe path", path)
		}
	}
	for _, p := range []int{0, 22, 1024, 2345, 5678, 9222, 49983, 65535} {
		if AllowedPort(p) {
			t.Fatal("accepted non-application port")
		}
	}
	for _, input := range []struct {
		status    int
		typ, body string
		ok        bool
	}{
		{200, "text/html; charset=utf-8", "page", true},
		{200, "text/plain", strings.Repeat("x", MaxPageBytes), true},
		{200, "text/plain", strings.Repeat("x", MaxPageBytes+1), false},
		{200, "text/html; charset=utf-7", "page", false},
		{200, "image/png", "<html>forged</html>", false},
		{200, "image/svg+xml", "<svg/>", false},
		{200, "application/javascript", "script", false},
		{200, "text/plain", "\xff", false},
		{302, "text/html", "moved", false},
	} {
		resp := &http.Response{StatusCode: input.status, Body: io.NopCloser(strings.NewReader(input.body)), Header: http.Header{"Content-Type": []string{input.typ}}}
		if _, err := ReadResponse(resp); (err == nil) != input.ok {
			t.Fatal("response safety mismatch", input.status, input.typ, len(input.body))
		}
	}
}
