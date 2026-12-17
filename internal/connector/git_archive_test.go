package connector

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func gitAt(t *testing.T, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir, "-c", "user.name=Archive Test",
		"-c", "user.email=archive@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Git %s returned %v: %s", args[0], err, data)
	}
	return data
}

func TestOfflineGitArchiveRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is unavailable")
	}
	for _, headState := range []string{"attached", "detached", "unborn"} {
		t.Run(headState, func(t *testing.T) {
			source := t.TempDir()
			gitAt(t, source, "init", "--object-format=sha256", "-b", "feature")
			name := "binary\n项目"
			if headState != "unborn" {
				writeFile(t, source, name, "\x00first", 0600)
				writeFile(t, source, "keep", "base", 0700)
				writeFile(t, source, "remove", "base", 0600)
				gitAt(t, source, "add", "--", ".")
				gitAt(t, source, "commit", "-m", "first")
				writeFile(t, source, "ahead", "local", 0600)
				gitAt(t, source, "add", "--", "ahead")
				gitAt(t, source, "commit", "-m", "local commit")
				gitAt(t, source, "rm", "--", "remove")
			}
			writeFile(t, source, name, "\x00staged", 0600)
			gitAt(t, source, "add", "--", name)
			writeFile(t, source, name, "\x00worktree", 0600)
			writeFile(t, source, ".gitignore", "ignored\n", 0600)
			writeFile(t, source, ".env", "excluded fixture", 0600)
			writeFile(t, source, "ignored", "excluded fixture", 0600)
			if err := os.Symlink(name, filepath.Join(source, "link")); err != nil {
				t.Fatal(err)
			}
			if headState == "detached" {
				gitAt(t, source, "switch", "--detach", "HEAD")
			}
			gitAt(t, source, "remote", "add", "do-not-copy", "https://fake-test-marker@example.invalid/repo")
			before, err := Inspect(t.Context(), source, Policy{})
			if err != nil {
				t.Fatal(err)
			}
			base := t.TempDir()
			archive, destination := filepath.Join(base, "archive"), filepath.Join(base, "restored")
			if err := ArchiveGit(t.Context(), source, archive, Policy{}); err != nil {
				t.Fatalf("archive Git: %v", err)
			}
			if err := RestoreGit(t.Context(), archive, destination, Policy{}); err != nil {
				t.Fatalf("restore Git: %v", err)
			}
			after, err := Inspect(t.Context(), destination, Policy{})
			if err != nil {
				t.Fatal(err)
			}
			if before.Digest != after.Digest || before.Git.HeadOID != after.Git.HeadOID ||
				before.Git.BranchRef != after.Git.BranchRef || before.Git.HeadState != after.Git.HeadState ||
				!reflect.DeepEqual(before.Git.Index, after.Git.Index) || len(after.Git.Remotes) != 0 {
				t.Fatalf("restored archive does not match HEAD, index and worktree")
			}
			if actual, expected := gitAt(t, destination, "ls-files", "--stage", "-z"), gitAt(t, source, "ls-files", "--stage", "-z"); !bytes.Equal(actual, expected) {
				t.Fatal("raw Git index differs from source")
			}
			info, err := os.Stat(destination)
			if err != nil || info.Mode().Perm() != 0700 {
				t.Fatal("restored directory is not private")
			}
			if _, err := os.Stat(filepath.Join(destination, ".env")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("excluded secret was restored")
			}
			packPath := filepath.Join(archive, "objects.pack")
			pack, err := os.ReadFile(packPath)
			if err != nil {
				t.Fatal(err)
			}
			pack[len(pack)-1] ^= 1
			if err := os.WriteFile(packPath, pack, 0600); err != nil {
				t.Fatal(err)
			}
			bad := filepath.Join(base, "bad-restore")
			if err := RestoreGit(t.Context(), archive, bad, Policy{}); err == nil {
				t.Fatal("corrupt object pack was accepted")
			}
			if _, err := os.Lstat(bad); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed reconstruction left a destination")
			}
		})
	}
}

func TestOfflineGitArchiveBlocksExcludedHistory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is unavailable")
	}
	source := t.TempDir()
	gitAt(t, source, "init", "-b", "work")
	writeFile(t, source, ".env", "test fixture", 0600)
	gitAt(t, source, "add", "--", ".env")
	gitAt(t, source, "commit", "-m", "historical file")
	gitAt(t, source, "rm", "--", ".env")
	gitAt(t, source, "commit", "-m", "removed file")
	output := filepath.Join(t.TempDir(), "archive")
	if err := ArchiveGit(t.Context(), source, output, Policy{}); err == nil {
		t.Fatal("a secret removed from HEAD was included in the historical pack")
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the rejected repository created an archive")
	}
}

func TestOfflineGitArchiveRejectsUnresolvedLFS(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is unavailable")
	}
	source := t.TempDir()
	gitAt(t, source, "init", "-b", "work")
	writeFile(t, source, "asset.bin", lfsPointerPrefix+"\noid sha256:0000000000000000000000000000000000000000000000000000000000000000\nsize 12\n", 0600)
	for _, state := range []string{"untracked", "staged", "committed"} {
		t.Run(state, func(t *testing.T) {
			switch state {
			case "staged":
				gitAt(t, source, "add", "--", "asset.bin")
			case "committed":
				gitAt(t, source, "commit", "-m", "asset")
			}
			output := filepath.Join(t.TempDir(), "archive")
			if err := ArchiveGit(t.Context(), source, output, Policy{}); err == nil {
				t.Fatal("an unresolved LFS pointer was archived")
			}
			if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("rejected LFS input left an archive")
			}
		})
	}
}

func TestGitOutputPublishedOnlyAfterSuccess(t *testing.T) {
	parent := t.TempDir()
	final := filepath.Join(parent, "final")
	for _, conflict := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		err := preparePrivateDirectory(final, func(stage *os.Root) error {
			if err := stage.WriteFile("incomplete", []byte("fixture"), 0600); err != nil {
				return err
			}
			if _, err := os.Lstat(final); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("an incomplete directory was visible at the final path")
			}
			if conflict {
				return os.Mkdir(final, 0700)
			}
			cancel()
			return ctx.Err()
		})
		cancel()
		if conflict {
			if !errors.Is(err, fs.ErrExist) {
				t.Fatalf("concurrent destination: %v", err)
			}
			contents, err := os.ReadDir(final)
			if err != nil || len(contents) != 0 {
				t.Fatal("publication replaced an existing directory")
			}
			if err := os.Remove(final); err != nil {
				t.Fatal(err)
			}
		} else if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled build: %v", err)
		}
		entries, err := os.ReadDir(parent)
		if err != nil || len(entries) != 0 {
			t.Fatal("a failed publication left an incomplete final or staging directory")
		}
	}
}
