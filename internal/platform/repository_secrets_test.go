package platform

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func credentialFixture(t *testing.T, owner Actor, project, repository, remote string) (RepositorySecretSource, string) {
	t.Helper()
	dir := t.TempDir()
	if os.Chmod(dir, 0700) != nil {
		t.Fatal("private directory")
	}
	path := filepath.Join(dir, "material")
	token := rand.Text() + rand.Text()
	if os.WriteFile(path, []byte(token+"\n"), 0600) != nil {
		t.Fatal("private file")
	}
	return RepositorySecretSource{ID: NewID("source"), Tenant: owner.TenantID, User: owner.UserID, Project: project,
		Repository: repository, Name: "origin", Remote: remote, Username: "fixture-login", File: path, Purpose: "repository_probe", Expires: time.Now().UTC().Add(time.Hour)}, token
}

func TestRepositorySecretCredentialsRejectUnsafeFilesAndDestinations(t *testing.T) {
	source, _ := credentialFixture(t, Actor{TenantID: "tenant", UserID: "member"}, "project", "repository", "https://git.example.org/o/p.git")
	if _, _, err := source.material(); err != nil {
		t.Fatal(err)
	}
	alias := source.File + "-alias"
	if os.Symlink(source.File, alias) != nil {
		t.Fatal("private alias")
	}
	if _, err := readRepositoryToken(alias); err == nil {
		t.Fatal("symlink read")
	}
	if os.Chmod(source.File, 0644) != nil {
		t.Fatal("fixture permissions")
	}
	if _, err := readRepositoryToken(source.File); err == nil {
		t.Fatal("open file read")
	}
	if os.Chmod(source.File, 0600) != nil || os.Link(source.File, source.File+"-link") != nil {
		t.Fatal("hardlink fixture")
	}
	if _, err := readRepositoryToken(source.File); err == nil {
		t.Fatal("linked file read")
	}
	for _, remote := range []string{"https://git.example.org/o/p.git?query", "https://git.example.org/o/../p.git", "https://other.example.org/o/p.git", "http://git.example.org/o/p.git", "https://github.com/o/p.git", "https://git.example.org/o/p.git#", "https://git.example.org/o/p%2Egit"} {
		var s Service
		if err := s.ConfigureRepositoryProbe("https://git.example.org,https://github.com"); err != nil {
			t.Fatal(err)
		}
		source.Remote = remote
		if err := s.ConfigureRepositorySecrets([]RepositorySecretSource{source}); err == nil {
			t.Fatal("unexpected destination policy")
		}
	}
}

func secretRepository(t *testing.T, ctx context.Context, s *Service, owner Actor, p string) string {
	t.Helper()
	id := NewID("repo")
	if _, err := s.pool.Exec(ctx, `INSERT INTO project_repositories(tenant_id,project_id,id,creator_id,connector_id,connector_repository_ref)
	 VALUES($1,$2,$3,$4,'fixture','repository')`, owner.TenantID, p, id, owner.UserID); err != nil {
		t.Fatal(err)
	}
	return id
}

func fixtureCommand(owner Actor, key string) Command {
	return Command{Actor: owner, RequestID: NewID("req"), Key: key}
}

func TestPostgresRepositorySecretTLSRotation(t *testing.T) {
	s, ctx, cmd, p, _ := storageFixture(t)
	owner := cmd.Actor
	repo := secretRepository(t, ctx, s, owner, p.ID)
	var hits, invalidCalls, mode atomic.Int32
	src, token := credentialFixture(t, owner, p.ID, repo, "")
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		user, value, ok := r.BasicAuth()
		if !ok || user != src.Username || value != token || r.Method != "GET" || r.URL.RequestURI() != "/o/p.git/info/refs?service=git-upload-pack" {
			invalidCalls.Add(1)
			w.WriteHeader(401)
			return
		}
		switch status := mode.Load(); status {
		case 0:
			packet := func(v string) string { return fmt.Sprintf("%04x%s", 4+len(v), v) }
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			_, _ = io.WriteString(w, packet("# service=git-upload-pack\n")+"0000"+packet(strings.Repeat("1", 40)+" refs/heads/main\n")+packet(strings.Repeat("2", 40)+" refs/tags/"+value+"\n")+"0000")
		case 302:
			w.Header().Set("Location", "/redirected")
			w.WriteHeader(302)
		default:
			w.WriteHeader(int(status))
			_, _ = io.WriteString(w, value)
		}
	}))
	defer fixture.Close()
	src.Remote = fixture.URL + "/o/p.git"
	second, _ := credentialFixture(t, owner, p.ID, repo, src.Remote)
	third, _ := credentialFixture(t, owner, p.ID, repo, src.Remote)
	reused := src
	reused.ID = NewID("source")
	push, _ := credentialFixture(t, owner, p.ID, repo, src.Remote)
	push.Purpose = "repository_push"
	if err := s.ConfigureRepositoryProbe(fixture.URL); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureRepositorySecrets([]RepositorySecretSource{src, second, third, push, reused}); err != nil {
		t.Fatal(err)
	}
	s.repositoryProbe.client.Transport = fixture.Client().Transport
	s.repositoryProbe.exchange = s.repositoryProbe.runRepositoryExchange
	create := fixtureCommand(owner, "launch")
	active, err := s.CreateRepositorySecret(ctx, create, src.ID)
	if err != nil || active.State != "active" || active.Version != 1 {
		t.Fatalf("activation: %v (%s)", err, active.State)
	}
	if _, err = s.CreateRepositorySecret(ctx, fixtureCommand(owner, "duplicate"), second.ID); err == nil {
		t.Fatal("duplicate active scope")
	}
	if _, err = s.RotateRepositorySecret(ctx, fixtureCommand(owner, "reuse"), active.Ref, 1, reused.ID); err == nil {
		t.Fatal("reused bytes")
	}
	if _, err = s.RotateRepositorySecret(ctx, fixtureCommand(owner, "push"), active.Ref, 1, push.ID); err == nil {
		t.Fatal("purpose changed")
	}
	allowedPush, err := s.CreateRepositorySecret(ctx, fixtureCommand(owner, "separate-push"), push.ID)
	if err != nil {
		t.Fatal(err)
	}
	probe := func(actor Actor, id, connection, remote, ref string) (RepositoryProbe, error) {
		return s.ProbeRepositoryRef(ctx, actor, map[string]any{"repository_id": id, "repository_url": remote, "credential_connection_id": connection, "check_remote": true}, ref)
	}
	for code, want := range map[int32]string{0: "accessible_with_refs", 302: "unknown", 401: "auth_required_or_not_found", 403: "forbidden", 404: "auth_required_or_not_found", 503: "unreachable"} {
		mode.Store(code)
		got, err := probe(owner, repo, active.ID, "", "refs/heads/main")
		if err != nil || got.Status != want || !got.PlatformHas || len(got.Refs) > 0 {
			t.Fatalf("probe %d returned %v %s", code, err, got.Status)
		}
	}
	mode.Store(0)
	absent, err := probe(owner, "", active.ID, src.Remote, "refs/heads/absent")
	if err != nil || absent.Status != "ref_not_found" {
		t.Fatalf("missing ref: %v %s", err, absent.Status)
	}
	other, _, err := s.Bootstrap(ctx, NewID("tenant"), "Foreign", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		actor                    Actor
		repo, connection, remote string
	}{
		{owner, repo, active.ID, src.Remote + "/alias"}, {owner, "unrelated", active.ID, ""}, {owner, repo, allowedPush.ID, ""},
		{owner, repo, active.Ref, ""}, {other, repo, active.ID, ""},
	} {
		if _, err := probe(check.actor, check.repo, check.connection, check.remote, ""); err == nil {
			t.Fatal("invalid grant used")
		}
	}
	if invalidCalls.Load() != 0 || hits.Load() != 7 {
		t.Fatalf("unexpected HTTP requests: %d, invalid: %d", hits.Load(), invalidCalls.Load())
	}
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		link, err := s.repositoryConnection(ctx, tx, owner, p.ID, repo, "origin", "repository_push")
		if err != nil || link.Ref != allowedPush.ID || link.SecretRef != allowedPush.Ref || link.Remote != src.Remote || link.Version != 1 {
			t.Fatalf("push resolution %v", err)
		}
		if _, err := s.repositorySecret(ctx, tx, owner, p.ID, repo, src.Remote, "repository_push", active.ID); err == nil {
			t.Fatal("probe credentials used for push")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Two concurrent admins cannot each apply a rotation to version 1.
	results := make(chan bool, 2)
	for _, id := range []string{second.ID, third.ID} {
		go func() {
			_, err := s.RotateRepositorySecret(ctx, fixtureCommand(owner, id), active.Ref, 1, id)
			results <- err == nil
		}()
	}
	if a, b := <-results, <-results; a == b {
		t.Fatal("expected one rotation winner")
	}
	updated, err := s.CreateRepositorySecret(ctx, create, src.ID)
	if err != nil || updated.Version != 2 || updated.ID == active.ID || updated.Ref != active.Ref {
		t.Fatalf("unsafe replay: %v", err)
	}
	if _, err := probe(owner, repo, active.ID, "", ""); err == nil {
		t.Fatal("rotated connection")
	}
	if _, err := s.RevokeRepositorySecret(ctx, fixtureCommand(owner, "stale"), active.Ref, 1); err == nil {
		t.Fatal("revoked with stale version")
	}
	closed, err := s.RevokeRepositorySecret(ctx, fixtureCommand(owner, "revoke"), active.Ref, 2)
	if err != nil || closed.State != "revoked" || closed.Closed == nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := probe(owner, repo, updated.ID, "", ""); err == nil {
		t.Fatal("revoked connection")
	}
	history, err := s.ListRepositorySecrets(ctx, owner, active.Ref, "", 10)
	if err != nil || len(history.Items) != 2 || history.Items[1].State != "rotated" || history.Items[0].State != "revoked" {
		t.Fatalf("history %v", err)
	}
	if _, err := s.GetRepositorySecret(ctx, other, active.Ref); err == nil {
		t.Fatal("foreign metadata")
	}
	if _, err := s.CreateRepositorySecret(ctx, fixtureCommand(owner, "recreate"), src.ID); err == nil {
		t.Fatal("reused revoked source")
	}
	var events []byte
	if err := s.pool.QueryRow(ctx, `SELECT json_build_array((SELECT json_agg(a) FROM audit_logs a WHERE tenant_id=$1),(SELECT json_agg(i) FROM idempotency_keys i WHERE tenant_id=$1))`, owner.TenantID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	view, _ := json.Marshal(history)
	for _, value := range []string{token, src.File, src.Username, "private_fingerprint", "private_config"} {
		if bytes.Contains(view, []byte(value)) || bytes.Contains(events, []byte(value)) {
			t.Fatal("sensitive metadata in responses or audit")
		}
	}
	for _, key := range []string{"secret.create", "secret.rotate", "secret.revoke", "secret.probe"} {
		if !bytes.Contains(events, []byte(key)) {
			t.Fatal("missing audit entry")
		}
	}
}

func TestPostgresRepositorySecretGrantEpoch(t *testing.T) {
	s, ctx, cmd, p, _ := storageFixture(t)
	owner := cmd.Actor
	repo := secretRepository(t, ctx, s, owner, p.ID)
	user, err := s.CreateUser(ctx, fixtureCommand(owner, "member"), "Editor", "member")
	if err != nil {
		t.Fatal(err)
	}
	issue := func(key string) Actor {
		_, token, err := s.IssueKey(ctx, fixtureCommand(owner, key), user.ID, "Grant", time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		actor, err := s.Authenticate(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		return actor
	}
	member := issue("member-key")
	sources := make([]RepositorySecretSource, 4)
	for i := range sources {
		sources[i], _ = credentialFixture(t, member, p.ID, repo, "https://git.example.org/o/p.git")
	}
	if err := s.ConfigureRepositoryProbe("https://git.example.org"); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureRepositorySecrets(sources); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRepositorySecret(ctx, fixtureCommand(owner, "without-access"), sources[0].ID); err == nil {
		t.Fatal("user lacking project permissions")
	}
	grant := func() {
		if _, err := s.pool.Exec(ctx, `INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES($1,$2,$3,'editor')`, owner.TenantID, p.ID, member.UserID); err != nil {
			t.Fatal(err)
		}
	}
	grant()
	active, err := s.CreateRepositorySecret(ctx, fixtureCommand(owner, "activate"), sources[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListRepositorySecrets(ctx, member, "", "", 10); err == nil {
		t.Fatal("member listed other users' secret metadata")
	}
	if _, err := s.CreateRepositorySecret(ctx, fixtureCommand(member, "self"), sources[1].ID); err == nil {
		t.Fatal("member enrolled own key")
	}
	check := func(actor Actor, v RepositorySecret, want bool) {
		t.Helper()
		links, err := s.ListRepositoryConnections(ctx, actor, p.ID)
		if err != nil || (len(links) > 0) != want {
			t.Fatalf("unexpected grant list: %v entries %d", err, len(links))
		}
		_, err = s.ProbeRepositoryRef(ctx, actor, map[string]any{"repository_id": repo, "credential_connection_id": v.ID}, "")
		if (err == nil) != want {
			t.Fatalf("unexpected grant check: %v", err)
		}
	}
	check(member, active, true)
	check(owner, active, false)
	if _, err := s.pool.Exec(ctx, `DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3`, owner.TenantID, p.ID, member.UserID); err != nil {
		t.Fatal(err)
	}
	grant()
	check(member, active, false)
	active, err = s.RotateRepositorySecret(ctx, fixtureCommand(owner, "after-grant"), active.Ref, 1, sources[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	check(member, active, true)
	for i, revoke := range []bool{true, false} {
		if _, err := s.SetRole(ctx, fixtureCommand(owner, fmt.Sprintf("revoke%d", i)), user.ID, i+1, "member", &revoke); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ListRepositoryConnections(ctx, member, p.ID); err == nil {
		t.Fatal("old API key alive after membership restoration")
	}
	member = issue("fresh")
	check(member, active, false)
	active, err = s.RotateRepositorySecret(ctx, fixtureCommand(owner, "after-role"), active.Ref, 2, sources[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	check(member, active, true)
	if os.WriteFile(sources[2].File, []byte(rand.Text()+rand.Text()), 0600) != nil {
		t.Fatal("alteration")
	}
	check(member, active, false)
	v, err := s.GetRepositorySecret(ctx, owner, active.Ref)
	if err != nil || v.State != "unavailable" {
		t.Fatalf("replaced file still current: %v", err)
	}
}

func TestPostgresRepositorySecretProviderIdentity(t *testing.T) {
	s, ctx, cmd, p, _ := storageFixture(t)
	owner := cmd.Actor
	repo := secretRepository(t, ctx, s, owner, p.ID)
	src, token := credentialFixture(t, owner, p.ID, repo, "https://github.com/org/project.git")
	var api, discovery, provider, invalid, deny atomic.Int32
	provider.Store(745)
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/project":
			api.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+token {
				invalid.Add(1)
				w.WriteHeader(401)
				return
			}
			if status := deny.Load(); status != 0 {
				w.WriteHeader(int(status))
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":%d,"full_name":"Org/Project","clone_url":"https://github.com/Org/Project.git","ssh_url":"git@github.com:Org/Project.git"}`, provider.Load())
		case "/org/project.git/info/refs":
			discovery.Add(1)
			user, value, ok := r.BasicAuth()
			if !ok || value != token || user != src.Username {
				invalid.Add(1)
				w.WriteHeader(401)
				return
			}
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			_, _ = io.WriteString(w, "001e# service=git-upload-pack\n00000000")
		default:
			invalid.Add(1)
			w.WriteHeader(404)
		}
	}))
	defer fixture.Close()
	target, _ := url.Parse(fixture.URL)
	if err := s.ConfigureRepositoryProbe("https://github.com,https://api.github.com"); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureRepositorySecrets([]RepositorySecretSource{src}); err != nil {
		t.Fatal(err)
	}
	// Only this test's TLS client rewrites the two exact provider endpoints.
	s.repositoryProbe.client.Transport = gitIdentityFixture(func(r *http.Request) (*http.Response, error) {
		clone := r.Clone(r.Context())
		if !(r.URL.Host == "github.com" && r.URL.Path == "/org/project.git/info/refs" || r.URL.Host == "api.github.com" && r.URL.Path == "/repos/org/project") {
			invalid.Add(1)
			return nil, Forbidden()
		}
		clone.URL.Host = target.Host
		clone.Host = target.Host
		return fixture.Client().Transport.RoundTrip(clone)
	})
	s.repositoryProbe.exchange = s.repositoryProbe.runRepositoryExchange
	active, err := s.CreateRepositorySecret(ctx, fixtureCommand(owner, "enroll"), src.ID)
	if err != nil {
		t.Fatal(err)
	}
	verify := func() error {
		_, err := s.VerifyRepositoryIdentityWithConnection(ctx, fixtureCommand(owner, "verify"), p.ID, repo, src.Remote, active.ID)
		return err
	}
	if err = verify(); err != nil {
		t.Fatal(err)
	}
	if err = verify(); err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{"repository_id": repo, "credential_connection_id": active.ID, "check_remote": true}
	probe, err := s.ProbeRepositoryRef(ctx, owner, fields, "")
	if err != nil || probe.Status != "accessible_empty" || valueOrEmpty(probe.CanonicalIdentity) != "github.com:745" {
		t.Fatalf("identity: %v %s", err, probe.Status)
	}
	hint := IdentityHint{Kind: "git_repository", Issuer: "github.com", ProofRef: repo, Fingerprint: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("github.com:745")))}
	if _, err := s.bindProjectIdentity(ctx, fixtureCommand(owner, "bind-credential"), p.ID, p.Version, hint); err != nil {
		t.Fatal(err)
	}
	resolve := func(expected string) {
		t.Helper()
		count := api.Load() + discovery.Load()
		result, err := s.ResolveProject(ctx, owner, "", ResolveHints{RepositoryURL: src.Remote})
		if err != nil || valueOrEmpty(result.SelectedProject) != expected || expected == "" && len(result.Candidates) > 0 || api.Load()+discovery.Load() != count {
			t.Fatalf("private offline resolution: %v %s", err, result.Status)
		}
	}
	resolve(p.ID)
	deny.Store(403)
	denied, err := s.ProbeRepositoryRef(ctx, owner, fields, "")
	if err != nil || denied.Status != "forbidden" || denied.CanonicalIdentity != nil {
		t.Fatalf("provider denial: %v %s", err, denied.Status)
	}
	resolve("")
	if _, err := s.pool.Exec(ctx, `DELETE FROM repository_probe_evidence WHERE tenant_id=$1`, owner.TenantID); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-time.Second)
	denied, err = s.ProbeRepositoryRef(ctx, owner, fields, "")
	if err != nil || denied.Status != "forbidden" {
		t.Fatal("first provider denial")
	}
	if _, err := s.observeProvider(ctx, owner, RepositoryIdentity{ProviderInstanceID: "github.com", ProviderID: "745", CanonicalPath: "org/project"}, active.ID, stale); err != nil {
		t.Fatal(err)
	}
	resolve("")
	deny.Store(0)
	delayed := time.Now().Add(-time.Minute)
	if _, err := s.ProbeRepositoryRef(ctx, owner, fields, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.expireObservedURL(ctx, owner, src.Remote, active.ID, delayed); err != nil {
		t.Fatal(err)
	}
	resolve(p.ID)
	provider.Store(746)
	if _, err := s.ProbeRepositoryRef(ctx, owner, fields, ""); err == nil {
		t.Fatal("provider transfer")
	}
	if _, err := s.RevokeRepositorySecret(ctx, fixtureCommand(owner, "close"), active.Ref, 1); err != nil {
		t.Fatal(err)
	}
	if err = verify(); err == nil {
		t.Fatal("replayed private identity after revocation")
	}
	if api.Load() != 6 || discovery.Load() != 2 || invalid.Load() != 0 {
		t.Fatal("unexpected API access")
	}
}

func TestRepositorySecretManifestIsolation(t *testing.T) {
	source, _ := credentialFixture(t, Actor{TenantID: "tenant", UserID: "editor"}, "project", "repository", "https://git.example.org/a/b.git")
	config := filepath.Join(filepath.Dir(source.File), "manifest")
	data, _ := json.Marshal([]RepositorySecretSource{source})
	if os.WriteFile(config, data, 0600) != nil {
		t.Fatal("manifest fixture")
	}
	load := func(path string) error {
		var service Service
		if err := service.ConfigureRepositoryProbe("https://git.example.org"); err != nil {
			t.Fatal(err)
		}
		return service.ConfigureRepositorySecretsFile(path)
	}
	if err := load(config); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if os.Symlink(filepath.Dir(config), link) != nil {
		t.Fatal("parent alias fixture")
	}
	if load(filepath.Join(link, "manifest")) == nil {
		t.Fatal("parent symlink was followed")
	}
	if os.Link(config, config+"-link") != nil {
		t.Fatal("manifest alias fixture")
	}
	if load(config) == nil {
		t.Fatal("accepted multiply linked manifest")
	}
}

func TestPostgresRepositorySecretExpiredWhileBlocked(t *testing.T) {
	s, ctx, cmd, p, _ := storageFixture(t)
	repo := secretRepository(t, ctx, s, cmd.Actor, p.ID)
	source, _ := credentialFixture(t, cmd.Actor, p.ID, repo, "https://git.example.org/o/p.git")
	source.Expires = time.Now().UTC().Add(800 * time.Millisecond)
	if err := s.ConfigureRepositoryProbe("https://git.example.org"); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureRepositorySecrets([]RepositorySecretSource{source}); err != nil {
		t.Fatal(err)
	}
	active, err := s.CreateRepositorySecret(ctx, fixtureCommand(cmd.Actor, "activate"), source.ID)
	if err != nil {
		t.Fatal(err)
	}
	var count atomic.Int32
	s.repositoryProbe.exchange = func(context.Context, repositoryExchange) (repositoryObservation, error) {
		count.Add(1)
		return repositoryObservation{Status: "accessible_empty"}, nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err = tx.Exec(ctx, `SELECT 1 FROM secret_refs WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, cmd.Actor.TenantID, active.Ref); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.ProbeRepositoryRef(ctx, cmd.Actor, map[string]any{"repository_id": repo, "credential_connection_id": active.ID, "check_remote": true}, "")
		done <- err
	}()
	// The grace period is intentionally tied to the actual configured expiry.
	select {
	case <-time.After(time.Until(source.Expires) + 10*time.Millisecond):
	case <-done:
		t.Fatal("probe bypassed credential lock")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || count.Load() != 0 {
		t.Fatal("expired source reached network")
	}
	replayed, err := s.CreateRepositorySecret(ctx, fixtureCommand(cmd.Actor, "activate"), source.ID)
	if err != nil || replayed.State != "expired" {
		t.Fatal("expired credential survived replay")
	}
}
