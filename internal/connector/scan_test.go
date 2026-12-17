package connector

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func writeFile(t *testing.T, dir, name, data string, mode fs.FileMode) {
	t.Helper()
	full := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(full, mode); err != nil {
		t.Fatal(err)
	}
}

func TestInspectDirectory(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, ".env", "secret-marker", 0600)
	writeFile(t, root, "node_modules/test", "cached-test-dependency", 0600)
	writeFile(t, root, "node_modules/other/lib", "cache", 0600)
	writeFile(t, root, "main\n中文", "\x00bytes", 0755)
	writeFile(t, root, "private/report", "private", 0600)
	if err := os.Symlink("main\n中文", filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	policy, err := NewPolicy([]string{"node_modules/test", ".env"}, []string{"private"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := Inspect(t.Context(), root, policy)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Files) != 3 || result.Files[0].LinkTarget != "main\n中文" ||
		result.Files[1].Path != "main\n中文" || result.Files[1].Mode != 0755 || result.Files[2].Path != "node_modules/test" {
		t.Fatalf("unexpected manifest: %v", result.Files)
	}
	for _, entry := range []Exclusion{{".env", "potential_secret"}, {"private", "explicit_exclusion"}, {"node_modules/other", "generated_cache"}} {
		if !slices.Contains(result.Excluded, entry) {
			t.Fatalf("missing precise exclusion %v in %v", entry, result.Excluded)
		}
	}
	repeat, err := Inspect(t.Context(), root, policy)
	if err != nil || repeat.Digest != result.Digest {
		t.Fatal("manifest digest is not stable")
	}
	outside := t.TempDir()
	writeFile(t, outside, "outside", "unapproved bytes", 0600)
	if err := os.Symlink(filepath.Join(outside, "outside"), filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(t.Context(), root, policy); err == nil {
		t.Fatal("the escaping link was accepted")
	}
}

func TestInspectReportsGitIndexAndWorktreeSeparately(t *testing.T) {
	root := t.TempDir()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is unavailable")
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root, "-c", "user.name=Connector Test",
			"-c", "user.email=connector@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=" + os.DevNull}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Git %v: %v %s", args[0], err, data)
		}
		return gitLine(data)
	}
	git("init", "--object-format=sha256", "-b", "work")
	unborn, err := Inspect(t.Context(), root, Policy{})
	if err != nil || unborn.Git == nil || unborn.Git.HeadState != "unborn" || unborn.Git.BranchRef != "refs/heads/work" {
		t.Fatalf("unborn state: %v %v", unborn.Git, err)
	}
	writeFile(t, root, ".gitignore", "ignored/\n", 0600)
	writeFile(t, root, "source\n文件", "\x00head", 0600)
	writeFile(t, root, "delete-me", "head", 0600)
	writeFile(t, root, "rename-me", "head", 0600)
	git("add", "--", ".")
	git("commit", "-m", "original")
	writeFile(t, root, "ahead", "unpublished", 0600)
	git("add", "--", "ahead")
	git("commit", "-m", "local-only")
	head := git("rev-parse", "HEAD")
	git("config", "url.https://read.example.invalid/.insteadOf", "alias:")
	git("remote", "add", "fork", "alias:namespace/repo.git")
	git("remote", "set-url", "--add", "fork", "https://example-marker:test-marker@mirror.example.invalid:9443/Case/Repo.git?private-marker=1#fragment-marker")
	git("remote", "set-url", "--push", "fork", "ssh://git@push.example.invalid:2222/Case/Repo.git")
	git("remote", "add", "upstream", "git@upstream.example.invalid:Other/Repo.git")
	git("branch", "--set-upstream-to=refs/heads/work", "work")
	git("config", "branch.work.remote", "fork")
	writeFile(t, root, "source\n文件", "\x00staged", 0600)
	git("add", "--", "source\n文件")
	stagedOID := git("rev-parse", ":source\n文件")
	writeFile(t, root, "source\n文件", "\x00working", 0600)
	git("rm", "--", "delete-me")
	git("mv", "--", "rename-me", "different")
	writeFile(t, root, "untracked.bin", "\xff\x00current", 0600)
	writeFile(t, root, "ignored/cache", "ignored cache", 0600)
	writeFile(t, root, ".env", "secret-marker", 0600)
	git("add", "--", ".env")

	result, err := Inspect(t.Context(), root, Policy{})
	if err != nil {
		t.Fatal(err)
	}
	info := result.Git
	if info == nil || info.ObjectFormat != "sha256" || info.HeadOID != head || info.TrackingRemote != "fork" || len(info.Remotes) != 2 {
		t.Fatalf("unexpected Git metadata: %+v", info)
	}
	if !slices.Equal(info.Remotes[0].FetchURLs, []string{"https://read.example.invalid/namespace/repo.git",
		"https://mirror.example.invalid:9443/Case/Repo.git"}) ||
		!slices.Equal(info.Remotes[0].PushURLs, []string{"ssh://git@push.example.invalid:2222/Case/Repo.git"}) ||
		info.Remotes[1].FetchURLs[0] != "git@upstream.example.invalid:Other/Repo.git" {
		t.Fatalf("incorrect remotes: %+v", info.Remotes)
	}
	if !slices.Equal(info.Staged, []string{"delete-me", "different", "rename-me", "source\n文件"}) ||
		!slices.Equal(info.Unstaged, []string{"source\n文件"}) || !slices.Equal(info.Untracked, []string{"untracked.bin"}) {
		t.Fatalf("wrong change categories: %+v", info)
	}
	if !slices.Contains(info.Index, GitIndexEntry{Path: "source\n文件", Mode: "100644", OID: stagedOID}) ||
		!slices.Contains(result.Excluded, Exclusion{Path: "ignored/cache", Reason: "git_ignored"}) {
		t.Fatalf("missing index or ignored entry: %+v %+v", info.Index, result.Excluded)
	}
	serialized, err := json.Marshal(result)
	if err != nil || strings.Contains(string(serialized), "-marker") || strings.Contains(string(serialized), git("rev-parse", ":.env")) {
		t.Fatal("secret or its hash appeared in the preview")
	}
	git("switch", "--detach", "HEAD")
	detached, err := Inspect(t.Context(), root, Policy{})
	if err != nil || detached.Git.HeadState != "detached" || detached.Git.BranchRef != "" || detached.Git.HeadOID != head {
		t.Fatalf("detached state: %v %v", detached.Git, err)
	}
}

func TestInspectRejectsExternalGitMetadata(t *testing.T) {
	for _, kind := range []string{"worktree", "include", "alternates"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			external := filepath.Join(t.TempDir(), "external")
			switch kind {
			case "worktree":
				writeFile(t, root, ".git", "gitdir: "+external+"\n", 0600)
			case "include":
				writeFile(t, root, ".git/config", "[include]\npath = "+external+"\n", 0600)
			case "alternates":
				writeFile(t, root, ".git/objects/info/alternates", external+"\n", 0600)
			}
			if _, err := Inspect(t.Context(), root, Policy{}); err == nil {
				t.Fatalf("accepted external repository metadata (%s)", kind)
			}
		})
	}
}

func TestClientNeverFollowsRedirect(t *testing.T) {
	var called atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
		http.Error(w, "unexpected redirected request", http.StatusInternalServerError)
	}))
	defer other.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	client, err := NewClient(source.URL, "test-key")
	if err != nil {
		t.Fatal(err)
	}
	err = client.call(context.Background(), request{method: http.MethodGet, path: "/projects/sample", status: http.StatusOK}, nil)
	if err == nil || called.Load() != 0 {
		t.Fatal("followed a redirect outside the selected origin")
	}
}
