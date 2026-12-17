package platform

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// This fixture starts with a real git project with no revision or Connector.
// Its transport is trusted only inside this process and the disposable TLS server.
func NewRemoteImportFixture(t *testing.T, ctx context.Context, dsn string) *RepositoryFetchFixture {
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
	git := &RepositoryPushFixture{Service: s, repo: t.TempDir()}
	f := &RepositoryFetchFixture{RepositoryPushFixture: git, entries: []*RepositoryPushFixture{git}}
	f.Owner, f.Token, err = s.Bootstrap(ctx, NewID("tenant"), "Git import", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	pr, err := s.CreateProject(ctx, f.command(), CreateProject{Name: "First approved source", Kind: "git"})
	if err != nil || pr.RevisionID != nil {
		t.Fatal("wrong project", err)
	}
	f.Input.Project = pr.ID
	f.Input.Repository = NewID("repo")
	f.Repos = []string{f.Input.Repository}
	if _, err = git.git(ctx, nil, "init", "--bare", "--initial-branch=main", "--object-format=sha1", "--template="); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if os.Chmod(dir, 0700) != nil {
		t.Fatal("private directory")
	}
	f.Path = filepath.Join(dir, "fetch")
	download, token := credentialFixture(t, f.Owner, pr.ID, f.Input.Repository, "")
	path := "/initial.git"
	server := f.fixtureTLS(t, map[string]*RepositoryPushFixture{path: git}, map[string]string{path: token})
	remote := server.URL + path
	src, _ := credentialFixture(t, f.Owner, pr.ID, f.Input.Repository, remote)
	src.Provision = true
	if err = s.ConfigureRepositorySecrets([]RepositorySecretSource{src}); err != nil {
		t.Fatal(err)
	}
	options, err := s.ListRepositorySecretSources(ctx, f.Owner)
	if err != nil || len(options) != 1 || options[0].ID != src.ID {
		t.Fatal("operator source not selectable", err)
	}
	f.Secret, err = s.CreateRepositorySecret(ctx, f.command(), src.ID)
	if err != nil {
		t.Fatal("reserve source", err)
	}
	p, err := s.GetProject(ctx, f.Owner, pr.ID)
	if err != nil || p.Version != pr.Version || p.RevisionID != nil || len(p.Identities) != 0 || f.Reads.Load() != 0 {
		t.Fatal("provisioning created an identity or synchronized data", err)
	}
	alias, err := s.RegisterRepositoryAlias(ctx, f.command(), pr.ID, src.Repository, p.Version, RepositoryAliasInput{HTTPS: remote, Instance: "selfhost", Provider: "approved", Expires: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	p, err = s.GetProject(ctx, f.Owner, pr.ID)
	if err != nil || p.RevisionID != nil || f.Reads.Load() != 0 {
		t.Fatal("registration initiated sync", err)
	}
	f.Version = p.Version
	f.Policies = []repositoryFetchPolicy{{Tenant: f.Owner.TenantID, User: f.Owner.UserID, Project: pr.ID, Repository: src.Repository, Alias: alias.ID, Remote: remote,
		Connection: f.Secret.ID, Version: f.Secret.Version, Refs: []string{"refs/heads/main"}, Username: "read", File: download.File, Expires: src.Expires, Import: &remoteImportPolicy{Ref: "refs/heads/main", Format: "sha1", Mount: "."}}}
	f.WriteImportPolicy(t, ".")
	if err = s.ConfigureRepositoryFetchFile(f.Path); err != nil {
		t.Fatal(err)
	}
	s.fetchExchange = s.repositoryProbe.readGitRemote
	if f.Reads.Load() != 0 {
		t.Fatal("configuration contacted Git")
	}
	return f
}

func (f *RepositoryFetchFixture) WriteImportPolicy(t *testing.T, mount string) {
	t.Helper()
	rule := f.Policies[0]
	if mount == "" {
		rule.Import = nil
	} else {
		rule.Import = &remoteImportPolicy{Ref: "refs/heads/main", Format: "sha1", Mount: mount}
	}
	data, err := json.Marshal([]repositoryFetchPolicy{rule})
	if err != nil || os.WriteFile(f.Path, data, 0600) != nil {
		t.Fatal("private import file")
	}
}

func (f *RepositoryFetchFixture) AddSHA1Commit(t *testing.T, ctx context.Context, content string) {
	t.Helper()
	write := func(kind, body string, args ...string) string {
		value, err := f.git(ctx, strings.NewReader(body), args...)
		if err != nil || !validGitOID(strings.TrimSpace(string(value)), 20) {
			t.Fatalf("isolated %s: %v", kind, err)
		}
		return strings.TrimSpace(string(value))
	}
	oid := write("blob", content, "hash-object", "-w", "--stdin")
	tree := write("tree", "100644 blob "+oid+"\tREADME\n", "mktree")
	parent := ""
	if len(f.Heads) != 0 {
		parent = "parent " + f.Heads[0] + "\n"
	}
	data := "tree " + tree + "\n" + parent + "author Fixture <a@example.invalid> 1701000000 +0000\ncommitter Fixture <a@example.invalid> 1701000000 +0000\n\nfixture\n"
	head := write("commit", data, "hash-object", "-t", "commit", "-w", "--stdin")
	if _, err := f.git(ctx, nil, "update-ref", "refs/heads/main", head); err != nil {
		t.Fatal(err)
	}
	f.Heads = []string{head}
}

func (f *RepositoryFetchFixture) CheckRemoteImport(t *testing.T, ctx context.Context, rev, content string) {
	t.Helper()
	p, err := f.Service.GetProject(ctx, f.Owner, f.Input.Project)
	if err != nil || valueOrEmpty(p.RevisionID) != rev || f.Wrong.Load() {
		t.Fatal("publication or transport mismatch", err)
	}
	if rev != "" {
		r, err := f.Service.GetGitRepositoryRevision(ctx, f.Owner, p.ID, rev, f.Input.Repository)
		if err != nil || r.Archive.ObjectFormat != "sha1" || r.Archive.HeadOID != f.Heads[0] || len(r.Archive.Files) != 1 || r.Archive.Files[0].Path != "README" || len(r.Archive.Index) != 1 {
			t.Fatal("incomplete imported archive", err)
		}
		var raw strings.Builder
		if err = f.Service.objects.readFile(ctx, f.Owner.TenantID, r.Archive.Files[0], &raw); err != nil || raw.String() != content {
			t.Fatal("content mismatch", err)
		}
	}
	var leaked bool
	material, err := readRepositoryToken(f.Policies[0].File)
	if err != nil {
		t.Fatal("fixture unavailable")
	}
	err = f.Service.pool.QueryRow(ctx, `SELECT EXISTS(
       SELECT 1 FROM remote_import_pins p WHERE tenant_id=$1 AND position($2 IN to_jsonb(p)::text)>0
       UNION ALL SELECT 1 FROM idempotency_keys WHERE tenant_id=$1 AND position($2 IN response::text)>0
       UNION ALL SELECT 1 FROM audit_logs a WHERE tenant_id=$1 AND position($2 IN to_jsonb(a)::text)>0
       UNION ALL SELECT 1 FROM object_upload_reservations WHERE tenant_id=$1
       UNION ALL SELECT 1 FROM object_archive_reservations WHERE tenant_id=$1
       UNION ALL SELECT 1 FROM runtime_sandboxes WHERE tenant_id=$1
       UNION ALL SELECT 1 FROM project_objects WHERE tenant_id=$1 AND $3::text='')`, f.Owner.TenantID, material, rev).Scan(&leaked)
	if err != nil || leaked {
		t.Fatal("unexpected disclosure, active lease or partial publication", err)
	}
}

func TestRemoteImportRules(t *testing.T) {
	if ValidID("@remote") {
		t.Fatal("reserved ID allowed to Connector")
	}
	for _, mount := range []string{"", "../outside", "/absolute", "C:/first", "a/.git/config", "build/.env", "\\\\host\\resource"} {
		if (remoteImportPolicy{Ref: "refs/heads/main", Format: "sha1", Mount: mount}).valid() {
			t.Fatal("unsafe mount", mount)
		}
	}
}

func TestPostgresRemoteProvisionConnectorDenied(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	f := NewRemoteImportFixture(t, t.Context(), dsn)
	ctx, s := t.Context(), f.Service
	id := secretRepository(t, ctx, s, f.Owner, f.Input.Project)
	source, _ := credentialFixture(t, f.Owner, f.Input.Project, id, f.Secret.Remote)
	source.Provision = true
	s.repositorySecrets[source.Tenant+"/"+source.ID] = source
	options, err := s.ListRepositorySecretSources(ctx, f.Owner)
	if err != nil || len(options) != 0 {
		t.Fatal("existing Connector appeared as a provisionable import", err)
	}
	if _, err = s.CreateRepositorySecret(ctx, f.command(), source.ID); !sessionNotFound(err) {
		t.Fatal("existing Connector was reassigned", err)
	}
	var unchanged bool
	err = s.pool.QueryRow(ctx, `SELECT connector_id='fixture' AND connector_repository_ref='repository'
		AND NOT EXISTS(SELECT 1 FROM repository_secret_versions v WHERE tenant_id=$1 AND project_id=$2 AND repository_id=$3)
		FROM project_repositories WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, f.Owner.TenantID, f.Input.Project, id).Scan(&unchanged)
	if err != nil || !unchanged || f.Reads.Load() != 0 {
		t.Fatal("Connector or transport changed", err)
	}
}
