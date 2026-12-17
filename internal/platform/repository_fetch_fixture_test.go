package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type RepositoryFetchFixture struct {
	*RepositoryPushFixture
	Reads, Requests, Reused, Wire atomic.Int64
	Failure                       atomic.Int32
	Corrupt, Wrong, Flip          atomic.Bool
	Changed                       string
	Heads, Repos                  []string
	VersionID                     string
	Path                          string
	DisconnectRemote              func()
	Policies                      []repositoryFetchPolicy
	entries                       []*RepositoryPushFixture
}

func (f *RepositoryFetchFixture) command() Command {
	return Command{Actor: f.Owner, RequestID: NewID("req"), Key: NewID("key")}
}
func (f *RepositoryFetchFixture) Advance(t *testing.T, ctx context.Context, i int, mode, name string, payload []byte) string {
	t.Helper()
	git := f.entries[i]
	kind := "blob"
	oid := gitTestOID("blob", payload)
	if mode == "160000" {
		kind = "commit"
		oid = f.Heads[i]
	} else if value, err := git.git(ctx, bytes.NewReader(payload), "hash-object", "-w", "--stdin"); err != nil || strings.TrimSpace(string(value)) != oid {
		t.Fatal("create isolated blob")
	}
	tree, err := git.git(ctx, strings.NewReader(mode+" "+kind+" "+oid+"\t"+name+"\n"), "mktree")
	if err != nil {
		t.Fatal("create isolated tree", err)
	}
	data := []byte("tree " + strings.TrimSpace(string(tree)) + "\nparent " + f.Heads[i] + "\nauthor Fixture <a@example.invalid> 1701000000 +0000\ncommitter Fixture <a@example.invalid> 1701000000 +0000\n\nfixture\n")
	commit, err := git.git(ctx, bytes.NewReader(data), "hash-object", "-t", "commit", "-w", "--stdin")
	if err != nil {
		t.Fatal("create isolated commit", err)
	}
	result := strings.TrimSpace(string(commit))
	if _, err = git.git(ctx, nil, "update-ref", "refs/heads/main", result); err != nil {
		t.Fatal("update isolated fixture", err)
	}
	f.Heads[i] = result
	return result
}
func (f *RepositoryFetchFixture) integrity(t *testing.T, ctx context.Context) {
	t.Helper()
	s := f.Service
	p, err := s.GetProject(ctx, f.Owner, f.Input.Project)
	if err != nil || *p.RevisionID != f.VersionID {
		t.Fatal("project current revision changed")
	}
	w, err := s.GetWorkspace(ctx, f.Owner, f.Input.Workspace)
	if err != nil || w.DirtyState != "dirty" || w.GitHeads[0].Head != f.Input.Source {
		t.Fatal("previous dirty copy changed")
	}
	rev, err := s.GetGitRepositoryRevision(ctx, f.Owner, p.ID, w.BaseRevisionID, f.Input.Repository)
	if err != nil || len(rev.Archive.Index) != 1 || rev.Archive.Index[0].OID != f.StageOID {
		t.Fatal("previous index changed")
	}
	files, err := s.WorkspaceManifest(ctx, f.Owner, w.ID)
	if err != nil || len(files) != 1 || files[0].Path != "dirty" || f.Wrong.Load() {
		t.Fatal("unexpected transport or discarded local file")
	}
	var leaked bool
	if err = s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM object_archive_reservations WHERE tenant_id=$1 UNION ALL SELECT 1 FROM object_upload_reservations WHERE tenant_id=$1 UNION ALL SELECT 1 FROM runtime_sandboxes WHERE tenant_id=$1)`, f.Owner.TenantID).Scan(&leaked); err != nil || leaked {
		t.Fatal("state leak", err)
	}
	for _, policy := range f.Policies {
		tok, err := readRepositoryToken(policy.File)
		if err != nil {
			t.Fatal("fixture material")
		}
		if err = s.pool.QueryRow(ctx, `SELECT EXISTS(
   SELECT 1 FROM audit_logs a WHERE tenant_id=$1 AND (position($2 in to_jsonb(a)::text)>0 OR position($3 in to_jsonb(a)::text)>0)
   UNION ALL SELECT 1 FROM idempotency_keys WHERE tenant_id=$1 AND position($2 in response::text)>0
   UNION ALL SELECT 1 FROM remote_fetch_sessions s WHERE tenant_id=$1 AND position($2 in to_jsonb(s)::text)>0
   UNION ALL SELECT 1 FROM remote_fetch_cache c WHERE tenant_id=$1 AND position($2 in to_jsonb(c)::text)>0
   )`, f.Owner.TenantID, tok, policy.File).Scan(&leaked); err != nil || leaked {
			t.Fatal("secret content appeared in records")
		}
	}
}

func NewRepositoryFetchFixture(t *testing.T, ctx context.Context, dsn string, count int) *RepositoryFetchFixture {
	t.Helper()
	prior := NewRepositoryForkFixture(t, ctx, dsn)
	f := &RepositoryFetchFixture{RepositoryPushFixture: prior}
	s := f.Service
	project := f.Input.Project
	getProject := func() Project {
		p, err := s.GetProject(ctx, f.Owner, project)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := getProject()
	rev, err := s.GetGitRepositoryRevision(ctx, f.Owner, project, *p.RevisionID, f.Input.Repository)
	if err != nil {
		t.Fatal(err)
	}
	prev, err := s.ListRepositoryAliasHistory(ctx, f.Owner, project, f.Input.Repository, "", 5)
	if err != nil || len(prev.Items) != 1 {
		t.Fatal("alias history", err)
	}
	firstAlias := prev.Items[0].ID
	if count > 1 {
		for i := range count {
			p = getProject()
			input := GitConnectorUpload{ConnectorID: "fixture", Repository: "repo", BaseRevision: p.RevisionID, MountPath: "item" + strconv.Itoa(i), Archive: rev.Archive, Pack: rev.pack}
			if i > 0 {
				input.Repository += strconv.Itoa(i)
			}
			stage, err := s.StageGitConnector(ctx, f.command(), project, p.Version, input)
			if err != nil {
				t.Fatal("secondary stage", err)
			}
			_, err = s.ImportProjectSource(ctx, f.command(), map[string]any{"project_id": project, "source_type": "local_connector", "project_kind": "git", "local_connector_id": "fixture", "expected_version": p.Version, "manifest_id": stage.ID})
			if err != nil {
				t.Fatal("secondary source", err)
			}
		}
	}
	p = getProject()
	manifest, err := s.GetRevision(ctx, f.Owner, project, *p.RevisionID)
	if err != nil || len(manifest.Items) != count {
		t.Fatal("source count", err)
	}
	f.VersionID = manifest.ID
	dir := t.TempDir()
	if os.Chmod(dir, 0700) != nil {
		t.Fatal("private fixture dir")
	}
	f.Path = filepath.Join(dir, "policy")
	tokens := map[string]string{}
	repos := map[string]*RepositoryPushFixture{}
	for i, item := range manifest.Items {
		git := prior.parent
		if i > 0 {
			git = &RepositoryPushFixture{repo: t.TempDir()}
			if _, err = git.git(ctx, nil, "init", "--bare", "--initial-branch=main", "--object-format=sha256", "--template="); err != nil {
				t.Fatal(err)
			}
			var pack bytes.Buffer
			if err = s.objects.readFile(ctx, f.Owner.TenantID, rev.pack, &pack); err != nil {
				t.Fatal(err)
			}
			if _, err = git.git(ctx, &pack, "index-pack", "--stdin"); err != nil {
				t.Fatal(err)
			}
			if _, err = git.git(ctx, nil, "update-ref", "refs/heads/main", f.Input.Source); err != nil {
				t.Fatal(err)
			}
		}
		f.Repos = append(f.Repos, item.RepositoryID)
		f.entries = append(f.entries, git)
		f.Heads = append(f.Heads, f.Input.Source)
		path := "/parent/" + strconv.Itoa(i) + ".git"
		repos[path] = git
		tokens[path] = NewID("fetch")
		f.Advance(t, ctx, i, "100755", "README", bytes.Repeat([]byte("first source\n"), 1000))
	}
	server := f.fixtureTLS(t, repos, tokens)
	var secrets []RepositorySecretSource
	for i, id := range f.Repos {
		name := strconv.Itoa(i)
		path := "/parent/" + name + ".git"
		target := server.URL + path
		p = getProject()
		previous := ""
		provider := "synthetic-parent" + name
		if i == 0 {
			previous = firstAlias
			provider = "synthetic-parent"
		}
		alias, err := s.RegisterRepositoryAlias(ctx, f.command(), project, id, p.Version, RepositoryAliasInput{Previous: previous, HTTPS: target, Instance: "selfhost", Provider: provider, Expires: time.Now().UTC().Add(time.Hour)})
		if err != nil {
			t.Fatal("bind approved remote", err)
		}
		tokenFile := filepath.Join(dir, "download"+name)
		probeFile := filepath.Join(dir, "discover"+name)
		if os.WriteFile(tokenFile, []byte(tokens[path]), 0600) != nil || os.WriteFile(probeFile, []byte(NewID("probe")), 0600) != nil {
			t.Fatal("private material")
		}
		secret := RepositorySecretSource{ID: NewID("probe"), Tenant: f.Owner.TenantID, Project: project, Repository: id, User: f.Owner.UserID, Purpose: "repository_probe", Remote: target, Name: "read", Username: "read", File: probeFile, Expires: time.Now().Add(time.Hour)}
		secrets = append(secrets, secret)
		f.Policies = append(f.Policies, repositoryFetchPolicy{Tenant: f.Owner.TenantID, User: f.Owner.UserID, Project: project, Repository: id, Alias: alias.ID, Remote: target, Refs: []string{"refs/heads/main"}, Username: "read", File: tokenFile, Expires: secret.Expires})
	}
	s.repositorySecrets = nil
	if err = s.ConfigureRepositorySecrets(secrets); err != nil {
		t.Fatal(err)
	}
	for i, src := range secrets {
		grant, err := s.CreateRepositorySecret(ctx, f.command(), src.ID)
		if err != nil {
			t.Fatal("grant", err)
		}
		f.Policies[i].Connection = grant.ID
		f.Policies[i].Version = grant.Version
		if i == 0 {
			f.Secret = grant
		}
	}
	data, err := json.Marshal(f.Policies)
	if err != nil || os.WriteFile(f.Path, data, 0600) != nil {
		t.Fatal("write read grants")
	}
	if err = s.ConfigureRepositoryFetchFile(f.Path); err != nil {
		t.Fatal("read grants", err)
	}
	s.fetchExchange = s.repositoryProbe.readGitRemote
	lease, err := s.AcquireWorkspaceLease(ctx, f.command(), f.Input.Workspace, 60, nil)
	if err != nil {
		t.Fatal(err)
	}
	dirty := []byte("private uncommitted state\n")
	sum := sha256.Sum256(dirty)
	digest := hex.EncodeToString(sum[:])
	up, err := s.BeginUpload(ctx, f.command(), project, []ObjectRef{{SHA256: digest, Size: int64(len(dirty))}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutChunk(ctx, f.command(), up.ID, 0, bytes.NewReader(dirty)); err != nil {
		t.Fatal(err)
	}
	edit := WorkspaceEdit{WriteFence: WriteFence{LeaseID: lease.ID, Epoch: lease.Epoch}, ExpectedGeneration: lease.Generation, Changes: []FileChange{{Path: "dirty", File: &File{Path: "dirty", Mode: 0644, Size: int64(len(dirty)), SHA256: digest}}}}
	if _, err = s.EditWorkspace(ctx, f.command(), f.Input.Workspace, edit); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReleaseWorkspaceLease(ctx, f.command(), f.Input.Workspace, edit.WriteFence); err != nil {
		t.Fatal(err)
	}
	f.integrity(t, ctx)
	t.Logf("isolated HTTPS Git fixture with %d repository source(s)", count)
	return f
}

func (f *RepositoryFetchFixture) Damage(t *testing.T, ctx context.Context, w Workspace, pack bool) {
	t.Helper()
	rev, err := f.Service.GetGitRepositoryRevision(ctx, f.Owner, w.ProjectID, w.BaseRevisionID, f.Repos[0])
	if err != nil {
		t.Fatal(err)
	}
	file := rev.Archive.Files[0]
	if pack {
		file = rev.pack
	}
	if err = f.Service.objects.remove(ctx, f.Owner.TenantID, file.objects()[0].SHA256); err != nil {
		t.Fatal("fixture damage", err)
	}
}
func (f *RepositoryFetchFixture) Retire(t *testing.T, ctx context.Context) {
	t.Helper()
	if _, err := f.Service.RevokeRepositorySecret(ctx, f.command(), f.Secret.Ref, f.Secret.Version); err != nil {
		t.Fatal("revoke", err)
	}
}
func (f *RepositoryFetchFixture) Validate(t *testing.T, ctx context.Context, w Workspace, body []byte) {
	t.Helper()
	files, err := f.Service.WorkspaceManifest(ctx, f.Owner, w.ID)
	if err != nil || len(files) != len(f.Heads) {
		t.Fatal("manifest", err)
	}
	var data bytes.Buffer
	if err = f.Service.objects.readFile(ctx, f.Owner.TenantID, files[len(files)-1], &data); err != nil || !bytes.Equal(data.Bytes(), body) {
		t.Fatal("wrong remote worktree")
	}
	f.integrity(t, ctx)
}
func (f *RepositoryFetchFixture) Check(t *testing.T, ctx context.Context) {
	t.Helper()
	f.integrity(t, ctx)
}
func (f *RepositoryFetchFixture) Inventory(t *testing.T, ctx context.Context) string {
	t.Helper()
	var counts string
	if err := f.Service.pool.QueryRow(ctx, `SELECT concat_ws('/',
  (SELECT count(*) FROM project_revision_manifests WHERE tenant_id=$1),
  (SELECT count(*) FROM repository_revisions WHERE tenant_id=$1),
  (SELECT count(*) FROM workspaces WHERE tenant_id=$1),
  (SELECT count(*) FROM business_sessions WHERE tenant_id=$1))`, f.Owner.TenantID).Scan(&counts); err != nil {
		t.Fatal(err)
	}
	return counts
}
func (f *RepositoryFetchFixture) Offline(t *testing.T, ctx context.Context, w Workspace) {
	t.Helper()
	c, err := f.Service.CheckpointWorkspace(ctx, f.command(), w.ID, "host_local", w.Version, nil)
	if err != nil {
		t.Fatal("checkpoint", err)
	}
	restored, err := f.Service.RestoreWorkspace(ctx, f.command(), w.ID, c.ID, "Offline copy", c.WorkspaceVersion)
	if err != nil || restored.ID == w.ID || restored.BaseRevisionID != w.BaseRevisionID || len(restored.GitHeads) != 1 || restored.GitHeads[0].Head != w.GitHeads[0].Head {
		t.Fatal("offline restore", err)
	}
}

func (f *RepositoryFetchFixture) PrivatePending(t *testing.T, ctx context.Context) {
	t.Helper()
	data := bytes.Repeat([]byte("first source\n"), 1000)
	digest := sha256.Sum256(data)
	ref := ObjectRef{SHA256: hex.EncodeToString(digest[:]), Size: int64(len(data))}
	upload, err := f.Service.BeginUpload(ctx, f.command(), f.Input.Project, []ObjectRef{ref})
	if err != nil || upload.RequiredUploadBytes != ref.Size || len(upload.MissingChunks) != 1 {
		t.Fatal("unpublished reads became available to an authorized project user", err)
	}
}

func (f *RepositoryFetchFixture) TightQuota(t *testing.T, ctx context.Context) func() {
	t.Helper()
	var original int64
	pool, tenant := f.Service.pool, f.Owner.TenantID
	if pool.QueryRow(ctx, `SELECT object_quota_bytes FROM tenants WHERE id=$1`, tenant).Scan(&original) != nil {
		t.Fatal("quota fixture")
	}
	if _, err := pool.Exec(ctx, `UPDATE tenants SET object_quota_bytes=(SELECT sum(size_bytes) FROM content_objects WHERE tenant_id=$1) WHERE id=$1`, tenant); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := pool.Exec(ctx, `UPDATE tenants SET object_quota_bytes=$2 WHERE id=$1`, tenant, original); err != nil {
			t.Fatal(err)
		}
	}
}

// Exercise quarantine of an expired hard-linked staged object and independent
// cleanup of another staged object, an old cache and an unrelated reservation.
func (f *RepositoryFetchFixture) Sweep(t *testing.T, ctx context.Context) {
	t.Helper()
	s, tenant := f.Service, f.Owner.TenantID
	var digest string
	if err := s.pool.QueryRow(ctx, `SELECT digest FROM remote_fetch_staged WHERE tenant_id=$1 ORDER BY digest LIMIT 1`, tenant).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.objects.backend.(*localObjects).root.Name(), tenant, digest)
	link := filepath.Join(t.TempDir(), "unexpected-link")
	if err := os.Link(path, link); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`UPDATE remote_fetch_staged SET expires_at=clock_timestamp()-interval '2 minutes' WHERE tenant_id=$1`,
		`UPDATE remote_fetch_cache SET verified_at=clock_timestamp()-interval '31 minutes' WHERE tenant_id=$1`,
		`INSERT INTO object_archive_reservations (tenant_id,id,size_bytes,expires_at) VALUES ($1,'stale',1024,clock_timestamp()-interval '1 minute')`,
	} {
		if _, err := s.pool.Exec(ctx, query, tenant); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.cleanupExpiredStorage(ctx); err != nil {
		t.Fatal(err)
	}
	var delayed, other int
	if err := s.pool.QueryRow(ctx, `SELECT
	(SELECT count(*) FROM remote_fetch_staged WHERE tenant_id=$1 AND digest=$2 AND expires_at<clock_timestamp() AND retry_after>clock_timestamp()),
	(SELECT count(*) FROM remote_fetch_staged WHERE tenant_id=$1 AND digest<>$2)
	 + (SELECT count(*) FROM object_archive_reservations WHERE tenant_id=$1)
	 + (SELECT count(*) FROM remote_fetch_cache WHERE tenant_id=$1)`, tenant, digest).Scan(&delayed, &other); err != nil || delayed != 1 || other != 0 {
		t.Fatal("isolated deferred sweep", err, delayed, other)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE remote_fetch_staged SET retry_after=clock_timestamp() WHERE tenant_id=$1`, tenant); err != nil {
		t.Fatal(err)
	}
	if err := s.cleanupExpiredStorage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("orphan remained after retry")
	}
}

func (f *RepositoryFetchFixture) CloseDuringTransfer(t *testing.T, ctx context.Context) {
	t.Helper()
	exchange := f.Service.fetchExchange
	f.Service.fetchExchange = func(outer context.Context, r remoteReadRequest, w io.Writer) error {
		err := exchange(outer, r, w)
		if err == nil && r.Want != "" {
			_, err = f.Service.RevokeRepositorySecret(ctx, f.command(), f.Secret.Ref, f.Secret.Version)
			if err != nil {
				t.Error("revoke while receiving", err)
			}
		}
		return err
	}
}

func (f *RepositoryFetchFixture) fixtureTLS(t *testing.T, repos map[string]*RepositoryPushFixture, tokens map[string]string) *httptest.Server {
	t.Helper()
	s := f.Service
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.Reads.Add(1)
		path := strings.TrimSuffix(strings.TrimSuffix(r.URL.Path, "/info/refs"), "/git-upload-pack")
		user, key, ok := r.BasicAuth()
		git := repos[path]
		if !ok || user != "read" || key != tokens[path] || git == nil || r.Header.Get("Cookie") != "" || r.Header.Get("Referer") != "" {
			f.Wrong.Store(true)
			w.WriteHeader(403)
			return
		}
		if r.Method == "GET" && r.URL.RequestURI() == path+"/info/refs?service=git-upload-pack" {
			raw, err := git.git(r.Context(), nil, "upload-pack", "--stateless-rpc", "--advertise-refs", ".")
			if err != nil {
				w.WriteHeader(500)
				return
			}
			w.Header().Set("Content-Type", fetchMedia+"advertisement")
			_, _ = io.WriteString(w, gitPacket("# service=git-upload-pack\n")+"0000")
			if f.Flip.Load() && f.Requests.Load() > 0 {
				raw = []byte(gitPacket(strings.Repeat("b", 64)+" refs/heads/main\x00object-format=sha256\n") + "0000")
			}
			_, _ = w.Write(raw)
			return
		}
		if r.Method != "POST" || r.URL.RequestURI() != path+"/git-upload-pack" || r.Header.Get("Content-Type") != fetchMedia+"request" {
			f.Wrong.Store(true)
			w.WriteHeader(404)
			return
		}
		f.Requests.Add(1)
		if failure := f.Failure.Load(); failure != 0 && git == f.entries[len(f.entries)-1] {
			if failure == 307 {
				w.Header().Set("Location", "/unexpected")
			}
			w.WriteHeader(int(failure))
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 4096))
		if err != nil || len(body) >= 4096 || f.Input.Source != "" && bytes.Contains(body, []byte(f.Input.Source)) || f.StageOID != "" && bytes.Contains(body, []byte(f.StageOID)) {
			f.Wrong.Store(true)
			w.WriteHeader(403)
			return
		}
		if bytes.Contains(body, []byte("have ")) {
			f.Reused.Add(1)
		}
		raw, err := git.git(r.Context(), bytes.NewReader(body), "upload-pack", "--stateless-rpc", ".")
		if err != nil || len(raw) < 32 {
			w.WriteHeader(500)
			return
		}
		if f.Corrupt.Load() {
			raw[len(raw)-1] ^= 1
		}
		w.Header().Set("Content-Type", fetchMedia+"result")
		f.Wire.Add(int64(len(raw)))
		_, _ = w.Write(raw)
	}))
	t.Cleanup(server.Close)
	f.DisconnectRemote = server.Close
	if err := s.ConfigureRepositoryProbe(server.URL); err != nil {
		t.Fatal(err)
	}
	s.repositoryProbe.client.Transport = server.Client().Transport
	return server
}
