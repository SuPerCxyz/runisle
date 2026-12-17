// RunIsle management console on the workstation. One listener, one fixed SSH backend.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const upstream = "127.0.0.1:18898"
const listener = "0.0.0.0:18899"

var tunnel = "runisle-console-tunnel.service"

var (
	hosts        = map[string]bool{}
	id           = "[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}"
	api          = regexp.MustCompile("^/api/v1(/[A-Za-z0-9_@][-A-Za-z0-9_.:@]*)+$")
	asset        = regexp.MustCompile("^/assets/[0-9A-Za-z_-]+[.](css|js)$")
	page         = regexp.MustCompile("^/((login|overview|knowledge|tenants|users|api-keys|settings|audit|runtime-providers|volumes|snapshots|test-plans|browser-providers|mcp-console|lifecycle|network-policies)|(workspaces|sessions|agent-tasks|hosts|templates|image-catalog|environment-profiles|sandboxes|operations|test-runs)(/" + id + ")?|projects(/" + id + "(/(deletion|sessions|environments|environment-history|knowledge|test-targets|(test-plans|test-runs)(/" + id + ")?))?)?)/?$")
	discard      = log.New(io.Discard, "", 0)
	backendError = errors.New("local console unavailable")
)

// Recheck the accepted peer itself before sending any bytes, even if an unrelated
// process tried to reuse the local port while the SSH tunnel was reconnecting.
func tunnelOwns(port int) bool {
	owner := strconv.Itoa(os.Getuid())
	cg := "/user.slice/user-" + owner + ".slice/user@" + owner + ".service/app.slice/" + tunnel
	peers, e := os.ReadFile("/sys/fs/cgroup" + cg + "/cgroup.procs")
	if e != nil {
		return false
	}
	rows, e := os.ReadFile("/proc/net/tcp")
	if e != nil {
		return false
	}
	remote := fmt.Sprintf("0100007F:%04X", port)
	socket := ""
	for _, line := range strings.Split(string(rows), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 9 && fields[1] == "0100007F:49D2" && fields[2] == remote && fields[3] == "01" && fields[7] == owner && fields[9] != "0" {
			socket = "socket:[" + fields[9] + "]"
			break
		}
	}
	if socket == "" {
		return false
	}
	for _, pid := range strings.Fields(string(peers)) {
		base := "/proc/" + pid
		if exe, _ := os.Readlink(base + "/exe"); exe != "/usr/bin/ssh" {
			continue
		}
		fds, _ := os.ReadDir(base + "/fd")
		for _, fd := range fds {
			if link, _ := os.Readlink(base + "/fd/" + fd.Name()); link == socket {
				return true
			}
		}
	}
	return false
}

func dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if addr != upstream {
		return nil, backendError
	}
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, e := d.DialContext(ctx, "tcp4", upstream)
	if e != nil {
		return nil, backendError
	}
	port := conn.LocalAddr().(*net.TCPAddr).Port
	for i := 0; i < 10; i++ {
		if tunnelOwns(port) {
			return conn, nil
		}
		select {
		case <-ctx.Done():
			conn.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	conn.Close()
	return nil, backendError
}

func validPath(p, method string) bool {
	read := method == "GET" || method == "HEAD"
	if api.MatchString(p) {
		return read || method == "PATCH" || method == "POST" || method == "DELETE" || method == "PUT"
	}
	return read && (p == "/" || p == "/index.html" || p == "/readyz" || p == "/healthz" || asset.MatchString(p) || page.MatchString(p))
}

// MCP clients use a separate bearer identity on each request. The HTTP
// server supplies RemoteAddr; no forwarding header is an authority here.
func nativeMCP(r *http.Request, source func(netip.Addr) bool) bool {
	if r.TLS != nil && r.TLS.ServerName != "" {
		name, _, err := net.SplitHostPort(r.Host)
		if err != nil || !strings.EqualFold(r.TLS.ServerName, name) {
			return false
		}
	}
	addr, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !addr.Addr().Is4() || !source(addr.Addr()) {
		return false
	}
	if r.RequestURI != "/mcp" || r.URL.EscapedPath() != "/mcp" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		return false
	}
	for _, key := range []string{"Cookie", "Origin", "Sec-Fetch-Site", "X-RunIsle-Console", "X-CSRF-Token"} {
		if len(r.Header.Values(key)) != 0 {
			return false
		}
	}
	switch r.Method {
	case http.MethodPost, http.MethodGet, http.MethodDelete:
		return true
	}
	return false
}

func allowed(r *http.Request) bool {
	return allowedFrom(r, func(addr netip.Addr) bool {
		return addr.IsPrivate() || addr.IsLoopback()
	})
}

func allowedFrom(r *http.Request, source func(netip.Addr) bool) bool {
	host := strings.ToLower(r.Host)
	if !hosts[host] || r.URL.IsAbs() || r.URL.Host != "" || r.URL.Opaque != "" || r.Method == "CONNECT" || len(r.Header.Values("Upgrade")) != 0 {
		return false
	}
	if origins := r.Header.Values("Origin"); len(origins) > 0 && (len(origins) != 1 || !strings.EqualFold(origins[0], "https://"+host)) {
		return false
	}
	for _, value := range r.Header.Values("Connection") {
		for _, field := range strings.Split(value, ",") {
			switch strings.ToLower(strings.TrimSpace(field)) {
			case "keep-alive", "close":
			default:
				return false
			}
		}
	}
	if len(r.Header.Values("Authorization")) > 1 || strings.Contains(strings.ToLower(r.URL.EscapedPath()), "%2f") {
		return false
	}
	if r.URL.Path == "/mcp" {
		return nativeMCP(r, source)
	}
	_, ok := session(r)
	return ok && validPath(r.URL.Path, r.Method)
}

// Only the application session may enter the trusted channel.
func session(r *http.Request) (*http.Cookie, bool) {
	var result *http.Cookie
	if !strings.HasPrefix(r.URL.Path, "/api/v1/") {
		return nil, true
	}
	for _, raw := range r.Header.Values("Cookie") {
		cookies, err := http.ParseCookie(raw)
		if err != nil {
			return nil, false
		}
		for _, item := range cookies {
			if item.Name != sessionName {
				continue
			}
			if result != nil || item.Value == "" || item.Quoted || item.Valid() != nil {
				return nil, false
			}
			result = item
		}
	}
	return result, true
}

func proxy(secret string) *httputil.ReverseProxy {
	target := &url.URL{Scheme: "http", Host: upstream}
	return &httputil.ReverseProxy{
		Transport: &http.Transport{DialContext: dial, DisableKeepAlives: true, DisableCompression: true, ResponseHeaderTimeout: 55 * time.Second, MaxConnsPerHost: 128},
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(target)
			p.Out.URL.RawQuery = p.In.URL.RawQuery
			p.Out.Header.Del("Cookie")
			p.Out.Header.Del("Referer")
			p.Out.Header.Del("X-RunIsle-Proxy-Token")
			p.Out.Header.Del("X-RunIsle-Proxy-Origin")
			if strings.HasPrefix(p.In.URL.Path, "/api/v1/") {
				if cookie, valid := session(p.In); valid && cookie != nil {
					p.Out.AddCookie(cookie)
				}
				p.Out.Header.Set("X-RunIsle-Proxy-Token", secret)
				p.Out.Header.Set("X-RunIsle-Proxy-Origin", "https://"+strings.ToLower(p.In.Host))
			}
			for name := range p.Out.Header {
				if strings.HasPrefix(name, "X-Forwarded-") || name == "X-Real-Ip" || name == "X-Original-Url" || name == "X-Rewrite-Url" {
					p.Out.Header.Del(name)
				}
			}
		},
		ModifyResponse: func(res *http.Response) error {
			if res.Request != nil && res.Request.URL.Path == "/mcp" {
				if len(res.Header.Values("Set-Cookie")) != 0 || len(res.Header.Values("Location")) != 0 {
					return backendError
				}
				res.Header.Set("Cache-Control", "no-store")
			}
			if set := res.Header.Values("Set-Cookie"); len(set) > 0 {
				c, e := http.ParseSetCookie(set[0])
				if len(set) != 1 || e != nil || c.Name != sessionName || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Domain != "" || c.Path != "/" || len(c.Unparsed) != 0 {
					return backendError
				}
				res.Header.Set("Cache-Control", "no-store")
			}
			if res.StatusCode == http.StatusSwitchingProtocols {
				return backendError
			}
			// Match the control plane's relative Location URLs. Never expose a loopback URL to a browser.
			if loc := res.Header.Get("Location"); loc != "" {
				next, e := url.Parse(loc)
				if e != nil || next.User != nil || (next.Host != "" && next.Host != upstream) || (next.Scheme != "" && next.Scheme != "http") || strings.Contains(next.Path, "\\") || strings.HasPrefix(next.Path, "//") {
					return backendError
				}
				if next.Host == upstream {
					next.Host = ""
					next.Scheme = ""
					res.Header.Set("Location", next.String())
				}
			}
			return nil
		},
		ErrorLog: discard,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, e error) {
			http.Error(w, "Local console unavailable", http.StatusBadGateway)
		},
	}
}

// The MCP SDK sends subscription heartbeats every 30s. Keep a bounded
// sliding write deadline so a healthy subscription can outlive the console.
type streamWriter struct{ http.ResponseWriter }

func (w streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w streamWriter) Write(data []byte) (int, error) {
	if err := http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(45 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, err
	}
	return w.ResponseWriter.Write(data)
}

func handler(secret string) http.Handler {
	return checkedHandler(secret, allowed)
}

func checkedHandler(secret string, permit func(*http.Request) bool) http.Handler {
	p := proxy(secret)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !permit(r) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/mcp" && r.Method == http.MethodPost && r.Header.Get("Mcp-Method") == "subscriptions/listen" {
			w = streamWriter{w}
		}
		p.ServeHTTP(w, r)
	})
}

func main() {
	log.SetOutput(io.Discard)
	if len(os.Args) != 2 || !directory(".") {
		os.Exit(2)
	}
	origins, e := privateFile("origins", 2048)
	if e != nil {
		os.Exit(2)
	}
	names, e := parseHosts(string(origins))
	if e != nil {
		os.Exit(2)
	}
	if os.Args[1] == "issue" {
		issue(names)
		return
	}
	if os.Args[1] != "serve" {
		os.Exit(2)
	}
	secret, e := configuration(names)
	if e != nil {
		os.Exit(2)
	}
	srv := http.Server{Handler: handler(secret), ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 60 * time.Second, WriteTimeout: 3 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10, ErrorLog: discard, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	l, err := net.Listen("tcp4", listener)
	if err != nil {
		os.Exit(3)
	}
	stopped := make(chan struct{})
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() {
		<-ctx.Done()
		end, done := context.WithTimeout(context.Background(), 45*time.Second)
		defer done()
		_ = srv.Shutdown(end)
		close(stopped)
	}()
	err = srv.ServeTLS(l, "identity/server.crt", "identity/server-key.pem")
	if err != http.ErrServerClosed {
		os.Exit(4)
	}
	<-stopped
}
