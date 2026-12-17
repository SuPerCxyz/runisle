package webdriver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

var fixedSafari = Request{Browser: "safari", Version: "26.2", Platform: "macos", PlatformVersion: "26.2", AllowedOrigins: []string{"https://fixture.invalid"}}

func fixtureClient(t *testing.T, serve http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewTLSServer(serve)
	t.Cleanup(server.Close)
	client, err := newClient(Config{ID: "safari-fixture", Revision: "safari-fixture-v1", Endpoint: server.URL + "/wd/hub", CredentialRef: "fixture-access"},
		func(_ context.Context, ref string) (string, error) {
			if ref != "fixture-access" {
				t.Errorf("incorrect configured credential reference: %s", ref)
			}
			return "fixture-credential", nil
		}, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func wdReply(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"value": value})
}

func TestRemoteBrowserCommandsAndObservedCapabilities(t *testing.T) {
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	var clicked, closed atomic.Bool
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-credential" {
			t.Error("registered endpoint did not receive its own credential")
		}
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/wd/hub") {
		case "GET /status":
			wdReply(w, map[string]bool{"ready": true})
		case "POST /session":
			var request struct {
				Capabilities struct {
					Always struct {
						Browser  string `json:"browserName"`
						Platform string `json:"platformName"`
						Version  string `json:"browserVersion"`
					} `json:"alwaysMatch"`
				} `json:"capabilities"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Capabilities.Always.Browser != "safari" ||
				request.Capabilities.Always.Platform != "mac" || request.Capabilities.Always.Version != fixedSafari.Version {
				t.Errorf("session did not pin the request capabilities: %+v, %v", request, err)
			}
			wdReply(w, map[string]any{"sessionId": "real-fixture", "capabilities": Capabilities{Browser: "Safari", Version: "26.2", Platform: "mac", PlatformVersion: "26.2"}})
		case "POST /session/real-fixture/url":
			var input map[string]string
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input["url"] != "https://fixture.invalid/" {
				t.Errorf("unexpected target: %v %v", input, err)
			}
			wdReply(w, nil)
		case "GET /session/real-fixture/url":
			wdReply(w, "https://fixture.invalid/")
		case "POST /session/real-fixture/element":
			wdReply(w, map[string]string{"element-6066-11e4-a52e-4f735466cecf": "button-1"})
		case "POST /session/real-fixture/element/button-1/click":
			clicked.Store(true)
			wdReply(w, nil)
		case "GET /session/real-fixture/element/button-1/text":
			if !clicked.Load() {
				t.Error("text assertion observed no click")
			}
			wdReply(w, "saved")
		case "GET /session/real-fixture/screenshot":
			wdReply(w, base64.StdEncoding.EncodeToString(pngBytes.Bytes()))
		case "DELETE /session/real-fixture":
			closed.Store(true)
			wdReply(w, nil)
		default:
			t.Errorf("unexpected WebDriver command: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	})
	if err := client.Probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := client.Run(t.Context(), fixedSafari, func(ctx context.Context, session *Session) error {
		if err := session.Navigate(ctx, "https://unauthorized.invalid/"); err == nil {
			t.Fatal("disallowed navigation was submitted")
		}
		if err := session.Navigate(ctx, "https://fixture.invalid/"); err != nil {
			return err
		}
		if err := session.Click(ctx, "button"); err != nil {
			return err
		}
		if text, err := session.Text(ctx, "output"); text != "saved" || err != nil {
			return errors.New("WebDriver test assertion failed")
		}
		return nil
	})
	if err != nil || !closed.Load() || !got.CleanupConfirmed || got.SessionID != "real-fixture" ||
		got.Observed.Platform != "macos" || got.Observed.Version != fixedSafari.Version || !bytes.Equal(got.Screenshot, pngBytes.Bytes()) {
		t.Fatalf("incomplete remote browser observation: %+v %v", got, err)
	}
}

func TestRemoteBrowserCleanupOnMismatchOrCancellation(t *testing.T) {
	for _, scenario := range []string{"version-mismatch", "cancel", "cleanup-unconfirmed"} {
		t.Run(scenario, func(t *testing.T) {
			var quit atomic.Int32
			client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/wd/hub") {
				case "POST /session":
					version := fixedSafari.Version
					if scenario == "version-mismatch" {
						version = "26.1"
					}
					wdReply(w, map[string]any{"sessionId": "cleanup-target", "capabilities": Capabilities{
						Browser: "safari", Version: version, Platform: "mac", PlatformVersion: fixedSafari.PlatformVersion}})
				case "DELETE /session/cleanup-target":
					quit.Add(1)
					if scenario == "cleanup-unconfirmed" {
						w.WriteHeader(503)
						wdReply(w, map[string]string{"error": "unknown error", "message": "provider-sensitive text"})
						return
					}
					wdReply(w, nil)
				default:
					t.Errorf("unexpected WebDriver command: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(500)
				}
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result, err := client.Run(ctx, fixedSafari, func(context.Context, *Session) error {
				if scenario == "version-mismatch" {
					t.Fatal("executed a suite against a different observed version")
				}
				cancel()
				return ctx.Err()
			})
			if err == nil || quit.Load() != 1 || result.CleanupConfirmed != (scenario != "cleanup-unconfirmed") ||
				strings.Contains(err.Error(), "provider-sensitive text") {
				t.Fatalf("unexpected cancellation or cleanup evidence: %v %v", result.CleanupConfirmed, err)
			}
			if scenario == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("execution lost the cancellation result: %v", err)
			}
		})
	}
}

func TestRemoteBrowserEndpointRedirectNeverReplaysCredentials(t *testing.T) {
	redirected := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("WebDriver followed a redirected management endpoint")
	}))
	t.Cleanup(redirected.Close)
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirected.URL+"/not-allowed", http.StatusTemporaryRedirect)
	})
	if err := client.Probe(t.Context()); err == nil || !strings.Contains(err.Error(), "REDIRECT_REJECTED") {
		t.Fatalf("redirect was not explicitly rejected: %v", err)
	}
}

func TestOptionalBrowserLogs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kinds  []string
		value  string
		reason string
	}{
		{"unsupported", []string{"driver"}, "", "WEBDRIVER_LOGS_UNAVAILABLE"},
		{"empty", []string{"browser"}, "[]", ""},
		{"malformed", []string{"browser"}, "null", "WEBDRIVER_LOGS_UNAVAILABLE"},
		{"oversized", []string{"browser"}, `[{"level":"INFO","message":"` + strings.Repeat("z", 8193) + `"}]`, "ARTIFACT_SIZE_LIMIT"},
		{"reflected", []string{"browser"}, `[{"level":"INFO","message":"fixture-\u0063redential"}]`, "WEBDRIVER_LOGS_UNAVAILABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /wd/hub/session/log-test/se/log/types":
					wdReply(w, tc.kinds)
				case "POST /wd/hub/session/log-test/se/log":
					if tc.value == "" {
						t.Error("queried unsupported logs")
					}
					wdReply(w, json.RawMessage(tc.value))
				default:
					t.Error("unexpected endpoint")
				}
			})
			s := Session{id: "log-test", client: client}
			logs, reason := s.console(t.Context())
			if len(logs) != 0 || reason != tc.reason {
				t.Fatal("invalid driver output was accepted")
			}
		})
	}
}
