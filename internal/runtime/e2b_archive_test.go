package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"runisle/internal/guestarchive"
)

func TestE2BWorkspaceArchiveUpload(t *testing.T) {
	data := bytes.Repeat([]byte("archive\n\x00"), 512)
	receipt := guestarchive.Receipt{Binding: guestarchive.Binding{WorkspaceID: "workspace", IncarnationID: "incarnation", Generation: 3, LeaseEpoch: 7},
		Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	var uploads atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sandboxes/owned":
			if r.Method != http.MethodGet || r.Header.Get("X-API-Key") != "fixture-team" {
				t.Error("ownership proof used the wrong credential")
			}
			fmt.Fprint(w, `{"sandboxID":"owned","metadata":{"runisle-creation":"our-create"},"state":"running","envdAccessToken":"fixture-guest"}`)
		case "/files":
			uploads.Add(1)
			name, user := r.URL.Query().Get("path"), r.URL.Query().Get("username")
			if r.Method != http.MethodPost || !strings.HasPrefix(name, "/tmp/runisle-checkpoint-") || user != "agent" ||
				r.Header.Get("X-API-Key") != "" || r.Header.Get("X-Access-Token") != "fixture-guest" ||
				r.Header.Get("E2b-Sandbox-Id") != "owned" || r.Header.Get("E2b-Sandbox-Port") != "49983" {
				t.Error("incorrect upload scope")
			}
			body, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			part, err := body.NextPart()
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			content, err := io.ReadAll(part)
			if err != nil || !bytes.Equal(content, data) || part.FormName() != "file" || part.FileName() != path.Base(name) {
				t.Error("upload payload differs from the declared checkpoint")
			}
			if _, err := body.NextPart(); err != io.EOF {
				t.Error("expected exactly one file", err)
			}
			json.NewEncoder(w).Encode([]map[string]string{{"path": name, "type": "file"}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	provider, err := NewE2B(E2BConfig{APIOrigin: server.URL, ProxyOrigin: server.URL, APIKey: "fixture-team", GuestUser: "agent", TeamID: "a06f1de3-714a-4227-91da-411bf7303e4c"})
	if err != nil {
		t.Fatal(err)
	}
	ref := Ref{ID: "owned", CreationKey: "our-create"}
	if _, err := provider.UploadWorkspaceArchive(context.Background(), ref, receipt, bytes.NewReader(append(bytes.Clone(data), []byte("short tail")...))); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UploadWorkspaceArchive(context.Background(), Ref{ID: "owned", CreationKey: "different"}, receipt, bytes.NewReader(data)); err == nil {
		t.Fatal("foreign workspace transfer was accepted")
	}
	receipt.Size = guestarchive.MaxSize + 512
	var rejected *Error
	if _, err := provider.UploadWorkspaceArchive(context.Background(), ref, receipt, bytes.NewReader(data)); !errors.As(err, &rejected) || !rejected.NotDispatched {
		t.Fatal("oversized transfer did not fail before dispatch", err)
	}
	if uploads.Load() != 1 {
		t.Fatalf("received %d uploads", uploads.Load())
	}
}

func TestE2BWorkspaceCheckpointTransfer(t *testing.T) {
	binding := guestarchive.Binding{WorkspaceID: "workspace", IncarnationID: "incarnation", Generation: 4, LeaseEpoch: 9}
	selection := guestarchive.CheckpointSelection{KnownPaths: []string{"lib/file"}}
	data := make([]byte, 1024)
	receipt := guestarchive.Receipt{Binding: binding, Size: int64(len(data)), SHA256: guestTransferDigest(data)}
	metadata, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	var requests, exports, cleanups atomic.Int64
	var corrupt atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sandboxes/owned" {
			fmt.Fprint(w, `{"sandboxID":"owned","metadata":{"runisle-creation":"create"},"state":"running","envdAccessToken":"guest"}`)
			return
		}
		if r.Header.Get("X-Access-Token") != "guest" || r.Header.Get("X-API-Key") != "" || r.Header.Get("E2b-Sandbox-Id") != "owned" {
			t.Error("checkpoint request escaped its envd scope")
		}
		switch {
		case r.URL.Path == "/files" && r.Method == http.MethodPost:
			requests.Add(1)
			name := r.URL.Query().Get("path")
			body, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			part, err := body.NextPart()
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			var request struct {
				Binding    guestarchive.Binding             `json:"binding"`
				Checkpoint guestarchive.CheckpointSelection `json:"checkpoint"`
			}
			if err := json.NewDecoder(part).Decode(&request); err != nil || request.Binding != binding ||
				request.Checkpoint.IncludeNew || !slices.Equal(request.Checkpoint.KnownPaths, selection.KnownPaths) || !strings.HasSuffix(name, ".json") {
				t.Error("envd did not receive the fixed checkpoint selection", err)
			}
			_ = json.NewEncoder(w).Encode([]map[string]string{{"path": name, "type": "file"}})
		case r.URL.Path == "/process.Process/Start":
			payload, err := io.ReadAll(r.Body)
			if err != nil || len(payload) < 5 {
				t.Error("invalid envd argv frame", err)
				w.WriteHeader(400)
				return
			}
			var input struct {
				Process struct {
					Cmd  string   `json:"cmd"`
					Args []string `json:"args"`
				} `json:"process"`
			}
			if err := json.Unmarshal(payload[5:], &input); err != nil || input.Process.Cmd != e2bWorkspaceHelper || len(input.Process.Args) < 2 {
				t.Error("unexpected envd argv", err)
				w.WriteHeader(400)
				return
			}
			var stdout []byte
			switch input.Process.Args[0] {
			case "export":
				exports.Add(1)
				stdout = metadata
			case "clean":
				cleanups.Add(1)
			default:
				t.Error("unexpected workspace helper action")
			}
			w.Header().Set("Content-Type", "application/connect+json")
			_, _ = w.Write(frame(0, `{"event":{"start":{"pid":123}}}`))
			if stdout != nil {
				_, _ = w.Write(frame(0, `{"event":{"data":{"stdout":"`+base64.StdEncoding.EncodeToString(stdout)+`"}}}`))
			}
			_, _ = w.Write(frame(0, `{"event":{"end":{"exited":true}}}`))
			_, _ = w.Write(frame(2, `{}`))
		case r.URL.Path == "/files" && r.Method == http.MethodGet:
			if corrupt.Load() {
				_, _ = w.Write(append(bytes.Clone(data), 1))
				return
			}
			_, _ = w.Write(data)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	provider, err := NewE2B(E2BConfig{APIOrigin: server.URL, ProxyOrigin: server.URL, APIKey: "team", GuestUser: "agent",
		TeamID: "a06f1de3-714a-4227-91da-411bf7303e4c", WorkspaceHelperSHA256: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	ref := Ref{ID: "owned", CreationKey: "create"}
	var restored bytes.Buffer
	got, err := provider.ExportWorkspaceCheckpoint(t.Context(), ref, binding, selection, &restored)
	if err != nil || got != receipt || !bytes.Equal(restored.Bytes(), data) {
		t.Fatalf("Guest checkpoint transfer differed from its receipt: %+v %v", got, err)
	}
	corrupt.Store(true)
	if _, err := provider.ExportWorkspaceCheckpoint(t.Context(), ref, binding, selection, io.Discard); err == nil {
		t.Fatal("unexpected bytes accepted after the verified archive")
	}
	if requests.Load() != 2 || exports.Load() != 2 || cleanups.Load() != 4 {
		t.Fatalf("checkpoint transfer did not clean its staging files: %d/%d/%d", requests.Load(), exports.Load(), cleanups.Load())
	}
}
