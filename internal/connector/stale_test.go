package connector

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"runisle/internal/platform"
)

func previewFile(name, data string) platform.File {
	return platform.File{Path: name, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(data))), Size: int64(len(data)), Mode: 0600}
}

func TestStaleDirectoryComparison(t *testing.T) {
	regular := previewFile("entry", "before")
	modified := previewFile("entry", "after")
	executable := regular
	executable.Mode = 0700
	link := platform.File{Path: "entry", Mode: 0777, LinkTarget: "target"}
	dest := link
	dest.LinkTarget = "other"
	chunked := regular
	chunked.Chunks = []platform.ObjectRef{{SHA256: regular.SHA256, Size: regular.Size}}
	files := func(f ...platform.File) []platform.File { return f }
	for _, test := range []struct {
		name                  string
		base, local, incoming []platform.File
		want                  directoryComparison
	}{
		{"retained", files(regular), files(regular), files(regular), directoryComparison{}},
		{"same content chunked", files(regular), files(regular), files(chunked), directoryComparison{}},
		{"one mode change", files(regular), files(executable), files(regular), directoryComparison{localOnly: 1}},
		{"incoming deletes", files(regular), files(regular), nil, directoryComparison{incomingOnly: 1}},
		{"same delete", files(regular), nil, nil, directoryComparison{identical: 1}},
		{"same binary", nil, files(modified), files(modified), directoryComparison{identical: 1}},
		{"delete and edit", files(regular), nil, files(modified), directoryComparison{conflicts: 1}},
		{"replaced link", files(link), files(regular), files(dest), directoryComparison{conflicts: 1}},
		{"executable and edit", files(regular), files(modified), files(executable), directoryComparison{conflicts: 1}},
		{"new parent file", nil, files(previewFile("entry/child", "new")), files(regular), directoryComparison{localOnly: 1, incomingOnly: 1, invalidTree: true}},
		{"combined link escape", nil, files(platform.File{Path: "dir/first", Mode: 0777, LinkTarget: "second/../outside"}), files(platform.File{Path: "dir/second", Mode: 0777, LinkTarget: ".."}), directoryComparison{localOnly: 1, incomingOnly: 1, invalidTree: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := compareDirectories(test.base, test.local, test.incoming, Policy{}); got != test.want {
				t.Fatalf("got %#v want %#v", got, test.want)
			}
		})
	}
	policy, err := NewPolicy([]string{"node_modules/included"}, []string{"explicit"})
	if err != nil {
		t.Fatal(err)
	}
	hidden := files(previewFile(".env", "filtered"), previewFile("explicit", "omitted"), previewFile("node_modules/out", "cache"))
	base := append(hidden, previewFile("node_modules/included", "select"))
	if got := compareDirectories(base, nil, base, policy); got != (directoryComparison{localOnly: 1}) {
		t.Fatalf("excluded path treated as deletion: %#v", got)
	}
}

func TestStalePreviewKeepsCASAndAuthorization(t *testing.T) {
	for _, scenario := range []string{"read-only", "missing-source", "wrong-source", "same-version", "mount-change", "wrong-mount", "wrong-kind", "denied", "revoked", "advancing", "scanned-change", "replaced-root", "git", "cancel", "unsafe-manifest", "nested-git", "unavailable"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			root := filepath.Join(t.TempDir(), "confidential-root")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			const localName = "confidential-local"
			writeFile(t, root, localName, "local", 0600)
			const projectPath = "/api/v1/projects/alpha"
			var gets, access, mutations, manifests atomic.Int32
			var changed atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					mutations.Add(1)
					w.WriteHeader(500)
					return
				}
				reply := json.NewEncoder(w)
				switch r.URL.Path {
				case projectPath:
					current := "current"
					if gets.Add(1) > 1 {
						switch scenario {
						case "advancing":
							current = "next"
						case "scanned-change":
							changed.Store(os.WriteFile(filepath.Join(root, localName), []byte("different"), 0600) == nil)
						case "replaced-root":
							changed.Store(os.Rename(root, root+".old") == nil && os.Mkdir(root, 0700) == nil && os.WriteFile(filepath.Join(root, localName), []byte("local"), 0600) == nil)
						case "nested-git":
							changed.Store(os.Mkdir(filepath.Join(root, ".git"), 0700) == nil)
						case "cancel":
							cancel()
						}
					}
					_ = reply.Encode(platform.Project{ID: "alpha", Kind: "mixed", Version: 4, State: "active", RevisionID: &current})
				case projectPath + "/access":
					n := access.Add(1)
					if scenario == "unavailable" {
						w.WriteHeader(404)
						return
					}
					_ = reply.Encode(platform.ProjectAccess{ProjectID: "alpha", Version: 4, State: "active", CanWrite: scenario != "denied" && (scenario != "revoked" || n == 1)})
				case projectPath + "/revisions/base/sources/input", projectPath + "/revisions/current/sources/input":
					manifests.Add(1)
					if scenario == "missing-source" {
						w.WriteHeader(404)
						return
					}
					m := platform.SourceManifest{RevisionItem: platform.RevisionItem{SourceID: "input", SourceType: "directory", MountPath: "code", RevisionID: "immutable"}, Files: []platform.File{previewFile(localName, "base")}}
					if strings.Contains(r.URL.Path, "/current/") {
						m.RevisionID = "changed"
						m.Files = []platform.File{previewFile(localName, "incoming"), previewFile("new", "incoming"), previewFile(".env", "hidden")}
						switch scenario {
						case "same-version":
							m.RevisionID = "immutable"
						case "wrong-source":
							m.SourceID = "elsewhere"
						case "mount-change":
							m.MountPath = "different"
						case "wrong-kind":
							m.SourceType = "git"
						case "unsafe-manifest":
							m.Files[0].Path = "../outside"
						}
					}
					_ = reply.Encode(m)
				default:
					mutations.Add(1)
					w.WriteHeader(500)
				}
			}))
			defer server.Close()
			client, err := NewClient(server.URL, "fixture-only")
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "git" {
				// Even one published directory and the same mount are not a Git identity.
				_, err = client.StageGitArchive(ctx, GitUpload{ProjectID: "alpha", ConnectorID: "known", RepositoryRef: "input", BaseRevision: "base", ArchiveDir: root, MountPath: "code"})
			} else {
				input := DirectorySync{ProjectID: "alpha", SourceID: "input", BaseRevisionID: "base", Root: root}
				if scenario == "wrong-mount" {
					input.MountPath = "wrong"
				}
				_, err = client.SyncDirectory(ctx, input)
			}
			var stale *platform.Error
			if !errors.As(err, &stale) || stale.Code != "STALE_VERSION" || stale.Status != 409 || stale.Retryable || mutations.Load() != 0 {
				t.Fatal("stale baseline accepted, uploaded or misreported")
			}
			note := SafeSyncError(err).Error()
			if strings.Contains(note, "confidential") || strings.Contains(note, root) || strings.Contains(note, ".env") {
				t.Fatal("preview disclosed private input")
			}
			switch scenario {
			case "read-only":
				if !strings.Contains(note, "local_only=0 incoming_only=1 same_change=0 conflicts=1") || access.Load() != 2 || gets.Load() != 2 || manifests.Load() != 2 {
					t.Fatal("comparison absent or not revalidated")
				}
			case "git":
				if manifests.Load() != 0 || access.Load() != 0 || !strings.Contains(note, "cannot prove") {
					t.Fatal("inferred a Git repository")
				}
			default:
				if note != platform.StaleVersion().Error() {
					t.Fatal("stale or unauthorized preview disclosed")
				}
				if (scenario == "replaced-root" || scenario == "scanned-change" || scenario == "nested-git") && !changed.Load() {
					t.Fatal("invalid mutation fixture")
				}
			}
		})
	}
}
