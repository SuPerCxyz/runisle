package platform

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"runisle/internal/guestarchive"
)

func TestWorkspaceGitMetadataIsUsableByGit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git is unavailable")
	}
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			src := t.TempDir()
			command := func(dir string, stdin io.Reader, args ...string) []byte {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), git, append([]string{"-C", dir, "-c", "user.name=RunIsle Test", "-c", "user.email=test@example.invalid",
					"-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
				cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
				cmd.Stdin = stdin
				output, err := cmd.Output()
				if err != nil {
					t.Fatalf("Git %s: %v", args[0], err)
				}
				return output
			}
			const name = "example.txt"
			command(src, nil, "init", "--object-format="+format, "--initial-branch=feature")
			if err := os.WriteFile(filepath.Join(src, name), []byte("head\n"), 0644); err != nil {
				t.Fatal(err)
			}
			command(src, nil, "add", name)
			command(src, nil, "commit", "-m", "fixture")
			head := strings.TrimSpace(string(command(src, nil, "rev-parse", "HEAD")))
			if err := os.WriteFile(filepath.Join(src, name), []byte("stage\n"), 0644); err != nil {
				t.Fatal(err)
			}
			command(src, nil, "add", name)
			staged := strings.TrimSpace(string(command(src, nil, "rev-parse", ":"+name)))
			objects := append(command(src, nil, "rev-list", "--objects", "--no-object-names", "HEAD"), []byte(staged+"\n")...)
			pack := command(src, bytes.NewReader(objects), "pack-objects", "--stdout", "--window=0", "--no-reuse-object")
			meta := GitArchiveManifest{ObjectFormat: format, HeadOID: head, BranchRef: "refs/heads/feature",
				Index: []GitIndexEntry{{Path: name, Mode: "100644", OID: staged}}}
			packIndex, packID, err := workspacePackIndex(t.Context(), bytes.NewReader(pack), meta)
			if err != nil {
				t.Fatal(err)
			}
			var layout workspaceGitFiles
			layout.add(GitRepositoryRevision{RevisionItem: RevisionItem{MountPath: "code"}, Archive: meta, pack: File{Size: int64(len(pack))}}, packIndex, packID)
			const dirty = "\x00working\n"
			layout.files = append(layout.files, File{Path: "code/" + name, Size: int64(len(dirty)), Mode: 0644})
			var contents bytes.Buffer
			writer := tar.NewWriter(&contents)
			for _, file := range layout.files {
				if err := writer.WriteHeader(&tar.Header{Name: file.Path, Mode: int64(file.Mode), Size: file.Size}); err != nil {
					t.Fatal(err)
				}
				data := layout.generated[file.Path]
				if strings.HasSuffix(file.Path, ".pack") {
					data = pack
				} else if data == nil {
					data = []byte(dirty)
				}
				if _, err := writer.Write(data); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			dest := t.TempDir()
			root, err := os.OpenRoot(dest)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			receipt := guestarchive.Receipt{Binding: guestarchive.Binding{WorkspaceID: "workspace", IncarnationID: "guest", LeaseEpoch: 1},
				Size: int64(contents.Len()), SHA256: fmt.Sprintf("%x", sha256.Sum256(contents.Bytes())), GitMetadata: true}
			if err := guestarchive.Import(t.Context(), root, receipt, bytes.NewReader(contents.Bytes()), -1, -1); err != nil {
				t.Fatal(err)
			}
			repository := filepath.Join(dest, "code")
			if got := strings.TrimSpace(string(command(repository, nil, "rev-parse", "HEAD"))); got != head {
				t.Fatalf("restored HEAD = %s, want %s", got, head)
			}
			if got := string(command(repository, nil, "show", ":"+name)); got != "stage\n" {
				t.Fatalf("restored staged file = %q", got)
			}
			if got := string(command(repository, nil, "status", "--short")); got != "MM example.txt\n" {
				t.Fatalf("restored working status = %q", got)
			}
			command(repository, nil, "verify-pack", ".git/objects/pack/pack-"+packID+".idx")
			command(repository, nil, "fsck", "--strict")
			if data, err := root.ReadFile("code/" + name); err != nil || string(data) != dirty {
				t.Fatalf("restored worktree differs: %v", err)
			}
			if _, err := guestarchive.Export(t.Context(), root, receipt.Binding, []string{"code/.git/config"}, io.Discard); err == nil {
				t.Fatal("ordinary workspace export exposed private Git metadata")
			}
		})
	}
}
