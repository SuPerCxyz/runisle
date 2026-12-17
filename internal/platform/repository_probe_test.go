package platform

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGitRepositoryProbeAgainstLocalGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is unavailable")
	}
	dir := t.TempDir()
	git := func(args ...string) []byte {
		t.Helper()
		command := exec.CommandContext(t.Context(), "git", args...)
		command.Dir = dir
		command.Env = append(os.Environ(), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("Git %s: %v %s", args[0], err, output)
		}
		return output
	}
	git("init", "-b", "main", filepath.Join(dir, "repo"))
	repo := filepath.Join(dir, "repo")
	empty := git("upload-pack", "--stateless-rpc", "--advertise-refs", repo)
	if err := os.WriteFile(filepath.Join(repo, "readme"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	git("-C", repo, "add", "readme")
	git("-C", repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-m", "fixture")
	full := git("upload-pack", "--stateless-rpc", "--advertise-refs", repo)
	var redirects atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.RawQuery != "service=git-upload-pack" || request.Method != http.MethodGet || request.Header.Get("Authorization") != "" {
			http.Error(w, "unexpected git probe request", http.StatusBadRequest)
			return
		}
		switch strings.TrimSuffix(request.URL.Path, "/info/refs") {
		case "/denied":
			http.Error(w, "forbidden", 403)
		case "/private":
			http.Error(w, "private", 404)
		case "/redirect":
			http.Redirect(w, request, "/unexpected", http.StatusTemporaryRedirect)
		case "/unexpected":
			redirects.Add(1)
		case "/unavailable":
			http.Error(w, "offline", 503)
		case "/invalid":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "not a Git repository")
		case "/empty", "/full":
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			prefix := "# service=git-upload-pack\n"
			fmt.Fprintf(w, "%04x%s0000", len(prefix)+4, prefix)
			if strings.HasPrefix(request.URL.Path, "/empty/") {
				w.Write(empty)
			} else {
				w.Write(full)
			}
		}
	}))
	defer srv.Close()
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	probe := repositoryProbeClient{client: client}
	for name, want := range map[string]string{"empty": "accessible_empty", "full": "accessible_with_refs",
		"denied": "forbidden", "private": "auth_required_or_not_found", "redirect": "unknown", "unavailable": "unreachable",
		"invalid": "unknown"} {
		t.Run(name, func(t *testing.T) {
			u, err := url.Parse(srv.URL + "/" + name)
			if err != nil {
				t.Fatal(err)
			}
			status, refs := probe.discover(t.Context(), u)
			if status != want || (name == "full" && (len(refs) != 1 || refs[0] != "refs/heads/main")) {
				t.Fatalf("got %s %v, want %s", status, refs, want)
			}
		})
	}
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	probe.origins = map[string]bool{repositoryOrigin(u): true}
	service := &Service{repositoryProbe: &probe}
	missing, err := service.ProbeRepositoryRef(t.Context(), Actor{}, map[string]any{"repository_url": srv.URL + "/full", "check_remote": true}, "refs/heads/other")
	if err != nil || missing.Status != "ref_not_found" {
		t.Fatalf("named absent ref: %v %v", missing.Status, err)
	}
	if redirects.Load() != 0 {
		t.Fatal("probe followed a forbidden redirect")
	}
}

func TestGitRepositoryProbeAddressPolicy(t *testing.T) {
	for _, value := range []string{"127.0.0.1", "::1", "10.0.0.1", "192.168.1.1", "169.254.169.254", "fc00::1", "fe80::10",
		"::ffff:127.0.0.1", "64:ff9b::7f00:1", "100.100.100.200", "198.18.0.1", "203.0.113.1"} {
		if routableRepositoryIP(netip.MustParseAddr(value)) {
			t.Fatalf("non-public address passed: %s", value)
		}
	}
	for _, value := range []string{"file:///path/repo", "https://user:password@example.invalid/org/repo",
		"https://example.invalid/org/%2e%2e/path", "https://example.invalid/org/repo?secret=value", "https://example.invalid/a/../b"} {
		if _, err := parseRepositoryHTTPS(value); err == nil {
			t.Fatal("unsafe or unsupported URL passed")
		}
	}
}

type gitIdentityFixture func(*http.Request) (*http.Response, error)

func (f gitIdentityFixture) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitHubIdentityRequiresMatchingProviderEvidence(t *testing.T) {
	p := &repositoryProbeClient{origins: map[string]bool{"https://github.com:443": true, "https://api.github.com:443": true}}
	p.client = &http.Client{Transport: gitIdentityFixture(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != "https://api.github.com/repos/org/project" || req.Header.Get("Authorization") != "" {
			t.Fatal("unexpected provider request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{
			"id": 3902,
			"full_name": "Org/Project",
			"clone_url": "https://github.com/Org/Project.git",
			"ssh_url": "git@github.com:Org/Project.git"
		}`))}, nil
	})}
	for _, endpoint := range []string{"git@github.com:Org/Project.git", "ssh://git@github.com/org/project", "https://github.com/ORG/PROJECT.git"} {
		id := p.githubIdentity(context.Background(), endpoint)
		if id == nil || id.canonical() != "github.com:3902" {
			t.Fatalf("trusted GitHub paths should match: %+v", id)
		}
	}
	for _, endpoint := range []string{"ssh://git@github.com:443/org/project", "https://ghe.example.invalid/org/project",
		"https://token@github.com/org/project", "https://github.com/org/project?token=test"} {
		if p.githubIdentity(context.Background(), endpoint) != nil {
			t.Fatal("unverified URL was treated as a provider alias")
		}
	}
}
