package webdriver

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestLiveGeckoDriver(t *testing.T) {
	driver, version := os.Getenv("RUNISLE_TEST_GECKODRIVER"), os.Getenv("RUNISLE_TEST_FIREFOX_VERSION")
	if driver == "" || version == "" {
		t.Skip("set RUNISLE_TEST_GECKODRIVER and RUNISLE_TEST_FIREFOX_VERSION for a local Firefox driver test")
	}
	ctx, limit := context.WithTimeout(t.Context(), 65*time.Second)
	defer limit()
	origin := startTestGeckoDriver(t, ctx, driver)
	proxy := &httputil.ReverseProxy{Rewrite: func(request *httputil.ProxyRequest) {
		request.SetURL(origin)
	}}
	gateway := httptest.NewTLSServer(proxy)
	t.Cleanup(gateway.Close)
	client, err := newClient(Config{ID: "linux-firefox", Revision: "linux-firefox-v1", Endpoint: gateway.URL}, nil, gateway.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><title>WebDriver fixture</title><button onclick="document.querySelector('output').textContent='saved'">Save</button><output>pending</output>`)
	}))
	t.Cleanup(target.Close)
	if err := client.Probe(ctx); err != nil {
		t.Fatal(err)
	}
	fixed := Request{Browser: "firefox", Version: version, Platform: "linux", AllowedOrigins: []string{target.URL}}
	got, err := client.Run(ctx, fixed, func(ctx context.Context, session *Session) error {
		if err := session.Navigate(ctx, target.URL); err != nil {
			return err
		}
		if err := session.Click(ctx, "button"); err != nil {
			return err
		}
		text, err := session.Text(ctx, "output")
		if err != nil || text != "saved" {
			return fmt.Errorf("fixture assertion was unsuccessful: %w", err)
		}
		return nil
	})
	if err != nil || !got.CleanupConfirmed || len(got.Screenshot) == 0 || got.Observed.Version != version || got.Observed.Platform != "linux" {
		t.Fatalf("Firefox did not return verifiable results: observed=%+v cleanup=%v screenshot_bytes=%d error=%v",
			got.Observed, got.CleanupConfirmed, len(got.Screenshot), err)
	}
	t.Logf("browser=%s version=%s platform=%s platform_version=%s driver=%s screenshot_bytes=%d sha256=%x cleanup=confirmed",
		got.Observed.Browser, got.Observed.Version, got.Observed.Platform, got.Observed.PlatformVersion, got.Observed.GeckoDriver,
		len(got.Screenshot), sha256.Sum256(got.Screenshot))

	cancelled, stop := context.WithCancel(ctx)
	defer stop()
	got, err = client.Run(cancelled, fixed, func(ctx context.Context, _ *Session) error {
		stop()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) || !got.CleanupConfirmed || got.SessionID == "" {
		t.Fatalf("Firefox cancellation did not confirm quit: cleanup=%v error=%v", got.CleanupConfirmed, err)
	}
	if err := client.Probe(ctx); err != nil {
		t.Fatalf("driver did not return to ready after cancellation: %v", err)
	}
	t.Log("cancellation and DELETE /session confirmed against live geckodriver")
}

func startTestGeckoDriver(t *testing.T, ctx context.Context, driver string) *url.URL {
	t.Helper()
	command := exec.CommandContext(ctx, driver, "--host", "127.0.0.1", "--port", "0")
	command.Env = append(os.Environ(), "MOZ_HEADLESS=1")
	out, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	waiting := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(out)
		for scanner.Scan() {
			if _, address, ok := strings.Cut(scanner.Text(), "Listening on "); ok {
				waiting <- strings.TrimSpace(address)
				_, _ = io.Copy(io.Discard, out)
				return
			}
		}
		close(waiting)
	}()
	select {
	case address := <-waiting:
		origin, err := url.Parse("http://" + address)
		if err != nil || origin.Hostname() != "127.0.0.1" || origin.Port() == "" {
			t.Fatal("geckodriver did not announce a private loopback listener")
		}
		return origin
	case <-ctx.Done():
		t.Fatalf("waiting for loopback geckodriver: %v", ctx.Err())
		return nil
	}
}
