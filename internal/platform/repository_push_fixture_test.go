package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// These helpers exist only in the test binary. The public service never
// accepts a client-supplied transport, TLS root or endpoint override.
type RepositoryPushFixture struct {
	Service                                 *Service
	Owner                                   Actor
	Token, StageOID                         string
	Secret                                  RepositorySecret
	Input                                   RepositoryPushInput
	Version                                 int
	Posts                                   atomic.Int32
	ReadBytes, SentBytes, WrongEndpoint     atomic.Int64
	Parent                                  string
	parent                                  *RepositoryPushFixture
	LoseReply, Unavailable, Moved, Rejected atomic.Bool
	repo                                    string
}

func (f *RepositoryPushFixture) git(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
	command.Dir = f.repo
	command.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_ATTR_NOSYSTEM=1", "HOME=" + f.repo}
	command.Stdin = stdin
	return command.Output()
}

func (f *RepositoryPushFixture) VerifyBranch(t *testing.T, ctx context.Context, ref string) {
	t.Helper()
	value, err := f.git(ctx, nil, "rev-parse", "--verify", ref)
	if err != nil || strings.TrimSpace(string(value)) != f.Input.Source {
		t.Fatal("the approved commit is not the branch tip")
	}
	if _, err = f.git(ctx, nil, "cat-file", "-e", f.StageOID); err == nil {
		t.Fatal("uploaded an uncommitted index object")
	}
}

func (f *RepositoryPushFixture) RunOne(t *testing.T, ctx context.Context, operation string, crashAfterFence bool) {
	t.Helper()
	s := f.Service
	job, err := s.claimOperationKind(ctx, NewID("worker"), operationLease, repositoryPushAction)
	if err != nil || job == nil || job.ID != operation {
		t.Fatalf("claiming approved operation: %v", err)
	}
	if crashAfterFence {
		detail, err := s.RepositoryPushStatus(ctx, f.Owner, f.Input.Repository, operation)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.armRepositoryPush(ctx, job, detail.Plan); err != nil {
			t.Fatal(err)
		}
		if _, err = s.pool.Exec(ctx, `UPDATE operations SET lease_until=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, f.Owner.TenantID, operation); err != nil {
			t.Fatal(err)
		}
		f.RunOne(t, ctx, operation, false)
		return
	}
	if err = s.processOperation(ctx, job); err != nil {
		t.Fatal(err)
	}
}

func NewRepositoryPushFixture(t *testing.T, ctx context.Context, dsn string) *RepositoryPushFixture {
	return newPushFixture(t, ctx, dsn, false)
}

func NewRepositoryForkFixture(t *testing.T, ctx context.Context, dsn string) *RepositoryPushFixture {
	return newPushFixture(t, ctx, dsn, true)
}

func (f *RepositoryPushFixture) VerifyReadSource(t *testing.T, ctx context.Context) {
	t.Helper()
	if f.parent == nil || f.ReadBytes.Load() == 0 || f.SentBytes.Load() == 0 || f.WrongEndpoint.Load() != 0 {
		t.Fatal("missing or misdirected Git transport")
	}
	value, err := f.parent.git(ctx, nil, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil || strings.TrimSpace(string(value)) != "refs/heads/main "+f.Input.Source {
		t.Fatal("reading the parent changed its branches")
	}
}

func newPushFixture(t *testing.T, ctx context.Context, dsn string, fork bool) *RepositoryPushFixture {
	t.Helper()
	s, err := Open(ctx, dsn, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.ConfigureObjects(filepath.Join(t.TempDir(), "objects")); err != nil {
		t.Fatal(err)
	}
	f := &RepositoryPushFixture{Service: s, repo: t.TempDir()}
	f.Owner, f.Token, err = s.Bootstrap(ctx, NewID("tenant"), "Push acceptance", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.git(ctx, nil, "init", "--bare", "--initial-branch=main", "--object-format=sha256", "--template="); err != nil {
		t.Fatal("git init --bare --object-format=sha256:", err)
	}
	tree := gitTestOID("tree", nil)
	data := []byte("tree " + tree + "\nauthor Fixture <a@example.invalid> 1700000000 +0000\ncommitter Fixture <a@example.invalid> 1700000000 +0000\n\nfixture\n")
	stage := []byte("unsent index-only fixture\n")
	head := gitTestOID("commit", data)
	f.StageOID = gitTestOID("blob", stage)
	pack := gitTestPack(t, testGitObject{1, data}, testGitObject{2, nil}, testGitObject{3, stage})
	digest := sha256.Sum256(pack)
	file := File{Path: "objects.pack", SHA256: hex.EncodeToString(digest[:]), Size: int64(len(pack)), Mode: 0600}
	meta := GitArchiveManifest{ObjectFormat: "sha256", HeadOID: head, BranchRef: "refs/heads/main", Files: []File{}, PackDigest: file.SHA256, PackSize: file.Size,
		Index: []GitIndexEntry{{Path: "notes", Mode: "100644", OID: f.StageOID}}}
	cmd := func() Command { return Command{Actor: f.Owner, RequestID: NewID("req"), Key: NewID("test")} }
	p, err := s.CreateProject(ctx, cmd(), CreateProject{Name: "isolated push fixture", Kind: "git"})
	if err != nil {
		t.Fatal(err)
	}
	upload, err := s.BeginUpload(ctx, cmd(), p.ID, []ObjectRef{{SHA256: file.SHA256, Size: file.Size}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutChunk(ctx, cmd(), upload.ID, 0, bytes.NewReader(pack)); err != nil {
		t.Fatal(err)
	}
	staged, err := s.StageGitConnector(ctx, cmd(), p.ID, p.Version, GitConnectorUpload{ConnectorID: "fixture", Repository: "repo", MountPath: ".", Archive: meta, Pack: file})
	if err != nil {
		t.Fatal("stage:", err)
	}
	_, err = s.ImportProjectSource(ctx, cmd(), map[string]any{"project_id": p.ID, "source_type": "local_connector", "project_kind": "git", "local_connector_id": "fixture", "expected_version": p.Version, "manifest_id": staged.ID})
	if err != nil {
		t.Fatal("import:", err)
	}
	p, err = s.GetProject(ctx, f.Owner, p.ID)
	if err != nil || p.RevisionID == nil {
		t.Fatal("missing revision:", err)
	}
	w, err := s.CreateWorkspace(ctx, cmd(), p.ID, *p.RevisionID, "Push verification")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CheckpointWorkspace(ctx, cmd(), w.ID, "host_local", w.Version, nil); err != nil {
		t.Fatal(err)
	}
	w, err = s.GetWorkspace(ctx, f.Owner, w.ID)
	if err != nil || len(w.GitHeads) != 1 || w.GitHeads[0].Head != head {
		t.Fatal("workspace Git state:", err)
	}
	f.Input = RepositoryPushInput{Project: p.ID, Workspace: w.ID, Repository: w.GitHeads[0].RepositoryID, Source: head, Remote: "origin", Destination: "refs/heads/approved"}
	f.Version = w.Version
	if fork {
		// The test client sees a parent with read-only discovery and an
		// independent empty fork. Both repositories exist only in this fixture.
		parent := &RepositoryPushFixture{repo: t.TempDir()}
		if _, err := parent.git(ctx, nil, "init", "--bare", "--initial-branch=main", "--object-format=sha256", "--template="); err != nil {
			t.Fatal("parent initialization")
		}
		if _, err := parent.git(ctx, bytes.NewReader(pack), "index-pack", "--stdin"); err != nil {
			t.Fatal("parent objects")
		}
		if _, err := parent.git(ctx, nil, "update-ref", "refs/heads/main", head); err != nil {
			t.Fatal("parent branch")
		}
		f.parent = parent
	}
	token := NewID("fixture")
	next := NewID("rotated")
	server := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if fork && strings.HasPrefix(r.URL.Path, "/parent/") {
			if r.Method != "GET" || r.URL.RequestURI() != "/parent/project.git/info/refs?service=git-upload-pack" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				f.WrongEndpoint.Add(1)
				rw.WriteHeader(403)
				return
			}
			refs, err := f.parent.git(r.Context(), nil, "upload-pack", "--stateless-rpc", "--advertise-refs", ".")
			if err != nil {
				rw.WriteHeader(500)
				return
			}
			rw.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			n, err := rw.Write(append([]byte(gitPacket("# service=git-upload-pack\n")+"0000"), refs...))
			if err == nil {
				f.ReadBytes.Add(int64(n))
			}
			return
		}
		user, password, ok := r.BasicAuth()
		if !ok || user != "fixture" || (password != token && password != next) || r.Header.Get("Cookie") != "" || r.Header.Get("Referer") != "" {
			rw.WriteHeader(403)
			return
		}
		if f.Unavailable.Load() {
			rw.WriteHeader(503)
			return
		}
		switch {
		case r.Method == "GET" && r.URL.RequestURI() == "/owner/repo.git/info/refs?service=git-receive-pack":
			refs, err := f.git(r.Context(), nil, "receive-pack", "--stateless-rpc", "--advertise-refs", ".")
			if err != nil {
				rw.WriteHeader(500)
				return
			}
			rw.Header().Set("Content-Type", receiveMedia+"advertisement")
			io.WriteString(rw, gitPacket("# service=git-receive-pack\n")+"0000")
			if f.Moved.Load() {
				refs = []byte(gitPacket(strings.Repeat("b", 64)+" "+f.Input.Destination+"\x00report-status object-format=sha256\n") + "0000")
			}
			rw.Write(refs)
		case r.Method == "POST" && r.URL.RequestURI() == "/owner/repo.git/git-receive-pack" && r.Header.Get("Content-Type") == receiveMedia+"request":
			f.Posts.Add(1)
			if f.Rejected.Load() {
				rw.Header().Set("Content-Type", receiveMedia+"result")
				io.WriteString(rw, gitPacket("unpack ok\n")+gitPacket("ng "+f.Input.Destination+" denied\n")+"0000")
				return
			}
			payload, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err != nil || len(payload) == 1<<20 {
				rw.WriteHeader(413)
				return
			}
			f.SentBytes.Add(int64(len(payload)))
			reply, err := f.git(r.Context(), bytes.NewReader(payload), "receive-pack", "--stateless-rpc", ".")
			if err != nil {
				rw.WriteHeader(500)
				return
			}
			if f.LoseReply.Load() {
				f.Unavailable.Store(true)
				rw.WriteHeader(503)
				return
			}
			rw.Header().Set("Content-Type", receiveMedia+"result")
			rw.Write(reply)
		default:
			rw.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	if err = s.ConfigureRepositoryProbe(server.URL); err != nil {
		t.Fatal(err)
	}
	// Preserve normal timeouts and redirect policy. Only the synthetic TLS
	// endpoint's loopback transport is substituted in this test process.
	s.repositoryProbe.client.Transport = server.Client().Transport
	dir := t.TempDir()
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(dir, "synthetic")
	if err = os.WriteFile(filePath, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	source := RepositorySecretSource{ID: "fixture1", Tenant: f.Owner.TenantID, User: f.Owner.UserID, Project: p.ID, Repository: f.Input.Repository,
		Remote: server.URL + "/owner/repo.git", Name: "origin", Purpose: pushPurpose, Username: "fixture", File: filePath, Expires: time.Now().UTC().Add(time.Hour)}
	rotate := source
	rotate.ID = "rotate"
	rotate.File = filepath.Join(dir, "rotated")
	if err = os.WriteFile(rotate.File, []byte(next), 0600); err != nil {
		t.Fatal(err)
	}
	alternate := source
	alternate.ID = "secondary"
	alternate.File = filepath.Join(dir, "other")
	alternate.Name = "secondary"
	if err = os.WriteFile(alternate.File, []byte(NewID("other")), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.ConfigureRepositorySecrets([]RepositorySecretSource{source, rotate, alternate}); err != nil {
		t.Fatal(err)
	}
	if fork {
		// The child process intentionally does not inherit a test CA. Use the
		// same isolated HTTPS exchange function with the fixture transport.
		s.repositoryProbe.exchange = s.repositoryProbe.runRepositoryExchange
		f.Parent = server.URL + "/parent/project.git"
		if _, err = s.RegisterRepositoryAlias(ctx, cmd(), p.ID, f.Input.Repository, p.Version, RepositoryAliasInput{Instance: "selfhost", Provider: "synthetic-parent", HTTPS: f.Parent, Expires: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal("parent mapping:", err)
		}
	}
	f.Secret, err = s.CreateRepositorySecret(ctx, cmd(), source.ID)
	if err != nil {
		t.Fatal("register connection:", err)
	}
	return f
}
