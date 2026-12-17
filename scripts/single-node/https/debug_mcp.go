//go:build mcpdebug

// Optional workstation debug transport. The normal TLS binary excludes this file.
// Use the exact same reverse proxy and SSH peer check as the TLS transport.
package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const debugHost = "192.168.100.170:18897"

var debugLAN = netip.MustParsePrefix("192.168.100.0/24")

func debugEnabled() bool {
	flag, err := privateFile("enabled", 64)
	return err == nil && string(flag) == debugHost+"\n"
}

// Only an absent configuration inherits the legacy subnet. Reject malformed
// files and special entries, including dangling symlinks, without fallback.
func debugSource() (netip.Prefix, error) {
	const name = "source-cidr"
	fi, err := os.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return debugLAN, nil
	}
	if err != nil || fi.Mode() != 0600 || !owned(fi) {
		return netip.Prefix{}, errors.New("private source-cidr file required")
	}
	raw, err := privateFile(name, 32)
	if err != nil {
		return netip.Prefix{}, err
	}
	prefix, err := netip.ParsePrefix(strings.TrimSuffix(string(raw), "\n"))
	if err != nil || !prefix.Addr().Is4() || prefix.Masked().String()+"\n" != string(raw) {
		return netip.Prefix{}, errors.New("canonical IPv4 CIDR line required")
	}
	return prefix, nil
}

func debugAllowed(r *http.Request) bool {
	if r.Host != debugHost || r.RequestURI != "/mcp" || r.URL.Path != "/mcp" || !debugEnabled() {
		return false
	}
	network, err := debugSource()
	return err == nil && allowedFrom(r, network.Contains)
}

func debugHandler() http.Handler {
	// No browser credential or console routes are available to this service.
	relay := checkedHandler("", debugAllowed)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		relay.ServeHTTP(w, r)
	})
}

func runDebug() int {
	if !directory(".") || !debugEnabled() {
		return 2
	}
	if _, err := debugSource(); err != nil {
		return 2
	}
	hosts[debugHost] = true
	ln, err := net.Listen("tcp4", debugHost)
	if err != nil {
		return 3
	}
	srv := http.Server{Handler: debugHandler(), ReadHeaderTimeout: 8 * time.Second, ReadTimeout: 60 * time.Second, WriteTimeout: 3 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10, ErrorLog: discard}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		stop, finish := context.WithTimeout(context.Background(), 45*time.Second)
		defer finish()
		done <- srv.Shutdown(stop)
	}()
	if err = srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) || <-done != nil {
		return 4
	}
	return 0
}

// Only the separate mcpdebug build accepts this invocation. There is no
// cleartext fallback on TLS startup or certificate failure.
func init() {
	if len(os.Args) == 2 && os.Args[1] == "debug-source" {
		network, err := debugSource()
		if !directory(".") || err != nil {
			os.Exit(2)
		}
		if _, err := os.Stdout.WriteString(network.String() + "\n"); err != nil {
			os.Exit(3)
		}
		os.Exit(0)
	}
	if len(os.Args) == 2 && os.Args[1] == "debug-mcp" {
		os.Exit(runDebug())
	}
}
