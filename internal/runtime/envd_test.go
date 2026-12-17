package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func frame(flag byte, payload string) []byte {
	var out [5]byte
	out[0] = flag
	binary.BigEndian.PutUint32(out[1:], uint32(len(payload)))
	return append(out[:], []byte(payload)...)
}

func TestEnvdCompletionFrames(t *testing.T) {
	start := frame(0, `{"event":{"start":{"pid":123}}}`)
	output := frame(0, `{"event":{"data":{"stdout":"aGVsbG8K"}}}`)
	terminal := frame(0, `{"event":{"end":{"exited":true}}}`)
	ok := frame(2, `{}`)
	var oversized [5]byte
	binary.BigEndian.PutUint32(oversized[1:], maxConnectMessage+1)
	for _, test := range []struct {
		name   string
		frames [][]byte
		code   string
	}{
		{"success", [][]byte{start, output, terminal, ok}, ""},
		{"missing exit", [][]byte{start, output, ok}, "PROVIDER_PROTOCOL"},
		{"missing trailers", [][]byte{start, output, terminal}, "PROVIDER_PROTOCOL"},
		{"oversized", [][]byte{oversized[:]}, "PROVIDER_PROTOCOL"},
		{"failure trailer", [][]byte{start, frame(2, `{"error":{"code":"deadline_exceeded","message":"sensitive"}}`)}, "EXECUTION_DEADLINE_UNKNOWN"},
		{"invalid extra frame", [][]byte{start, output, terminal, ok, output}, "PROVIDER_PROTOCOL"},
		{"guest SIGKILL", [][]byte{start, frame(0, `{"event":{"end":{"exitCode":-1}}}`), ok}, "EXECUTION_NO_NORMAL_EXIT"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := readExit(bytes.NewReader(bytes.Join(test.frames, nil)))
			if test.code != "" {
				failure, ok := err.(*Error)
				if !ok || failure.Code != test.code {
					t.Fatalf("expected %s, got %v", test.code, err)
				}
			} else if err != nil || result.Code != 0 || result.PID != 123 || result.Stdout != "hello\n" {
				t.Fatalf("unexpected exit: %+v, %v", result, err)
			}
		})
	}
}

func TestE2BOwnershipProofAndProviderTransport(t *testing.T) {
	const marker = "fixed-guest-marker\n"
	const build = "studio/guest:f47ac10b-58cc-4372-a567-0e02b2c3d479"
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/sandboxes":
			if r.Header.Get("X-API-Key") != "fixture-api" || r.Header.Get("Idempotency-Key") != "op-one" {
				t.Error("create request did not select the service credential and stable key")
			}
			var input struct {
				Template string            `json:"templateID"`
				Timeout  int               `json:"timeout"`
				Metadata map[string]string `json:"metadata"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Template != build || input.Timeout != 13 || input.Metadata[ownerMetadata] != "op-one" {
				t.Errorf("unexpected create request: %v, %v", input, err)
			}
			w.WriteHeader(409)
			fmt.Fprint(w, `{"error_code":"idempotency_in_progress"}`)
		case "/sandboxes/prov-1":
			fmt.Fprint(w, `{"sandboxID":"prov-1","metadata":{"runisle-creation":"op-one"},"state":"running","envdVersion":"0.10.0","envdAccessToken":"fixture-envd"}`)
		case "/health", "/files", "/process.Process/Start":
			name, _, _ := r.BasicAuth()
			if name != "agent" || r.Header.Get("X-Access-Token") != "fixture-envd" ||
				r.Header.Get("E2b-Sandbox-Id") != "prov-1" || r.Header.Get("E2b-Sandbox-Port") != "49983" ||
				r.Header.Get("X-API-Key") != "" {
				t.Error("envd request had the wrong auth scope or destination")
			}
			switch r.URL.Path {
			case "/health":
				w.WriteHeader(204)
			case "/files":
				if r.URL.Query().Get("path") != guestBuildPath || r.URL.Query().Get("username") != "agent" {
					t.Error("invalid build probe")
				}
				fmt.Fprint(w, marker)
			case "/process.Process/Start":
				if r.Header.Get("Content-Type") != "application/connect+json" || r.Header.Get("Connect-Timeout-Ms") != "3000" {
					t.Error("invalid connect headers")
				}
				payload, err := io.ReadAll(r.Body)
				stdout := "MTAwMAo="
				if bytes.Contains(payload, []byte(`"cmd":"/usr/bin/stat"`)) {
					permissions := "0:8124\n" + "0:41ed\n0:41ed\n0:41ed\n0:41ed\n"
					stdout = base64.StdEncoding.EncodeToString([]byte(permissions))
				} else if err != nil || !bytes.Equal(payload, frame(0, `{"process":{"cmd":"/usr/bin/id","args":["-u"],"cwd":"/"},"stdin":false}`)) {
					t.Error("invalid connect argv frame")
				}
				w.Header().Set("Content-Type", "application/connect+json")
				w.Write(bytes.Join([][]byte{frame(0, `{"event":{"start":{"pid":13}}}`), frame(0, fmt.Sprintf(`{"event":{"data":{"stdout":%q}}}`, stdout)),
					frame(0, `{"event":{"end":{"exited":true}}}`), frame(2, `{}`)}, nil))
			}
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer testServer.Close()
	provider, err := NewE2B(E2BConfig{APIOrigin: testServer.URL, ProxyOrigin: testServer.URL, APIKey: "fixture-api", GuestUser: "agent",
		TeamID: "73b410aa-d03f-4490-9c68-a194843abfc8"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	_, err = provider.Create(ctx, CreateRequest{BuildRef: build, CreationKey: "op-one", Timeout: 13 * time.Second})
	if !IsUncertain(err) {
		t.Fatalf("in-progress create was misclassified: %v", err)
	}
	if _, err := provider.Get(ctx, Ref{ID: "prov-1", CreationKey: "op-other"}); !IsUncertain(err) {
		t.Fatalf("mismatched ownership was accepted: %v", err)
	}
	ref := Ref{ID: "prov-1", CreationKey: "op-one"}
	ready, err := provider.Probe(ctx, ref, fmt.Sprintf("%x", sha256.Sum256([]byte(marker))))
	if err != nil || !ready.BuildVerified || !ready.GuestAgentReady {
		t.Fatalf("probe did not verify both prerequisites: %+v, %v", ready, err)
	}
	ready, err = provider.Probe(ctx, ref, "different")
	if err == nil || ready.BuildVerified || !ready.GuestAgentReady {
		t.Fatalf("marker mismatch was not retained: %+v, %v", ready, err)
	}
}

func TestE2BCreateRetryNeedsUnambiguousEvidence(t *testing.T) {
	const build = "studio/guest:f47ac10b-58cc-4372-a567-0e02b2c3d479"
	for _, tc := range []struct {
		name     string
		code     int
		body     string
		mayRetry bool
	}{
		{"safe refusal", 503, `{"message":"no capacity"}`, true},
		{"pending response", 409, `{"error_code":"idempotency_in_progress"}`, false},
		{"unknown response", 422, `{"error_code":"idempotency_outcome_unknown"}`, false},
		{"unrecognized response", 503, "gateway unavailable", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Should-Retry", "true")
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			provider, err := NewE2B(E2BConfig{APIOrigin: server.URL, ProxyOrigin: server.URL, APIKey: "fixture",
				GuestUser: "agent", TeamID: "73b410aa-d03f-4490-9c68-a194843abfc8"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = provider.Create(t.Context(), CreateRequest{BuildRef: build, CreationKey: "test-key", Timeout: time.Minute})
			if err == nil || WasNotDispatched(err) != tc.mayRetry {
				t.Fatalf("unexpected retry evidence: %v", err)
			}
		})
	}
}
