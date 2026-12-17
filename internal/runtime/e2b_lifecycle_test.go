package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestE2BMemoryPauseResumeAndDeadline(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	state := "running"
	end := time.Now().Add(time.Minute)
	pausedUntil := end.Add(3 * time.Minute)
	var retention *int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("X-API-Key") != "fixture-team-key" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/sandboxes/box":
			data := map[string]any{"sandboxID": "box", "state": state, "endAt": end,
				"pausedRetentionSeconds": retention, "metadata": map[string]string{ownerMetadata: "owned-box"}}
			if state == "paused" {
				data["pauseMode"], data["expiresAt"] = "full", pausedUntil
			}
			_ = json.NewEncoder(w).Encode(data)
		case "/sandboxes/box/pause":
			if r.Method != http.MethodPost || state != "running" {
				t.Error("invalid pause dispatch")
			}
			var req map[string]bool
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req["memory"] || !req["requireHealthyGuest"] {
				t.Error("pause did not request a healthy Guest and full memory", err)
			}
			calls = append(calls, "pause")
			state = "paused"
			w.WriteHeader(http.StatusNoContent)
		case "/v2/sandboxes/box/connect":
			var req struct {
				Memory  bool
				Timeout int
			}
			if r.Method != http.MethodPost || state != "paused" {
				t.Error("invalid resume dispatch")
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !req.Memory || req.Timeout <= 0 || req.Timeout > 30 {
				t.Errorf("resume lost its bounded memory request: %+v %v", req, err)
			}
			calls = append(calls, "resume")
			state, end = "running", time.Now().Add(5*time.Minute)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"sandboxID":"box"}`)
		case "/sandboxes/box/timeout":
			var req struct{ Timeout int }
			if r.Method != http.MethodPost || state != "running" {
				t.Error("invalid timeout dispatch")
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Timeout <= 0 || req.Timeout > 30 {
				t.Errorf("deadline request exceeded the remaining budget: %+v %v", req, err)
			}
			calls = append(calls, "shorten")
			end = time.Now().Add(time.Duration(req.Timeout) * time.Second)
			w.WriteHeader(http.StatusNoContent)
		case "/sandboxes/box/paused-retention":
			var req struct{ PausedRetentionSeconds *int64 }
			if r.Method != http.MethodPut || json.NewDecoder(r.Body).Decode(&req) != nil || req.PausedRetentionSeconds == nil {
				t.Error("invalid paused retention request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			calls = append(calls, "retention")
			retention = req.PausedRetentionSeconds
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	provider, err := NewE2B(E2BConfig{APIOrigin: server.URL, ProxyOrigin: server.URL, APIKey: "fixture-team-key", GuestUser: "agent",
		TeamID: "a06f1de3-714a-4227-91da-411bf7303e4c"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ref := Ref{ID: "box", CreationKey: "owned-box"}
	if _, err := provider.HibernateMemory(ctx, Ref{ID: "box", CreationKey: "foreign"}); err == nil {
		t.Fatal("foreign sandbox paused")
	}
	paused, err := provider.HibernateMemory(ctx, ref)
	if err != nil || paused.State != "paused" || paused.PausedUntil == nil || !paused.PausedUntil.Equal(pausedUntil) {
		t.Fatalf("pause receipt: %+v %v", paused, err)
	}
	if _, err := provider.ResumeMemory(ctx, ref, time.Now()); err == nil {
		t.Fatal("elapsed hard deadline permitted resume")
	}
	hard := time.Now().Add(30 * time.Second)
	resumed, err := provider.ResumeMemory(ctx, ref, hard)
	if err != nil || resumed.State != "running" || resumed.EndAt.After(hard) {
		t.Fatalf("resume receipt: %+v %v", resumed, err)
	}
	if observed, err := provider.ShortenDeadline(ctx, ref, hard.Add(time.Minute)); err != nil || !observed.EndAt.Equal(resumed.EndAt) {
		t.Fatalf("shorten request extended an existing deadline: %+v %v", observed, err)
	}
	seconds := int64(3600)
	for range 2 {
		if observed, err := provider.SetPausedRetention(ctx, ref, &seconds); err != nil || observed.Retention == nil || *observed.Retention != seconds || !observed.EndAt.Equal(resumed.EndAt) {
			t.Fatalf("unexpected retention observation: %+v %v", observed, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if fmt.Sprint(calls) != "[pause resume shorten retention]" {
		t.Fatalf("unexpected lifecycle dispatch sequence: %v", calls)
	}
}
