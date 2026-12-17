package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRepositoryAliasSecurity(t *testing.T) {
	for _, raw := range []string{"git@work-git:team/app.git", "ssh://git@git.example.invalid:2222/team/app.git", "ssh://git@git.example.invalid/team/app.git"} {
		if !aliasSSHAddress(raw) {
			t.Fatal("unsupported precise SSH address")
		}
	}
	for _, raw := range []string{"git@github.com:team/app.git", "ssh://git@github.com/team/app.git", "ssh://git@git.example.invalid:/team/app.git",
		"ssh://git@a.host:65536/team/app.git", "ssh://git@a.host:0022/team/app.git", "git@host:/absolute", "git@host:~user/x", "git@host:name?x",
		"git@host:../out", "ssh://joe@host/x", "ssh://git@host/a%2Fb.git", "ssh://git@host/a#", "file:///bad", "ext::echo x"} {
		if aliasSSHAddress(raw) {
			t.Fatal("unsafe SSH alias")
		}
	}
}

func TestPostgresRepositoryAliasesAdminAndSession(t *testing.T) {
	s, ctx, cmd, p, _ := storageFixture(t)
	actor := cmd.Actor
	admin := func(key string) Command { return fixtureCommand(actor, key) }
	repo := secretRepository(t, ctx, s, actor, p.ID)
	q, err := s.CreateProject(ctx, admin("fork"), CreateProject{Name: "Fork"})
	if err != nil {
		t.Fatal(err)
	}
	fork := secretRepository(t, ctx, s, actor, q.ID)
	const origin = "https://git.example.invalid:8443"
	if err := s.ConfigureRepositoryProbe(origin); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	s.repositoryProbe.exchange = s.repositoryProbe.runRepositoryExchange
	s.repositoryProbe.client.Transport = gitIdentityFixture(func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		if req.URL.String() != origin+"/team/App.git/info/refs?service=git-upload-pack" {
			t.Error("unexpected registered destination")
		}
		return nil, context.DeadlineExceeded
	})
	first := RepositoryAliasInput{Instance: "enterprise", Provider: "source100", HTTPS: origin + "/team/App.git",
		SSH: []string{"git@work-git:team/App.git", "ssh://git@git.example.invalid:2222/team/App.git"}, Expires: time.Now().UTC().Add(time.Hour)}
	second := RepositoryAliasInput{Instance: "enterprise", Provider: "fork200", HTTPS: origin + "/member/App.git", Expires: first.Expires}
	alias, err := s.RegisterRepositoryAlias(ctx, admin("alias"), p.ID, repo, p.Version, first)
	if err != nil || alias.State != "active" || alias.IdentityID == nil {
		t.Fatalf("mapping: %v %s", err, alias.State)
	}
	if _, err := s.RegisterRepositoryAlias(ctx, admin("fork-target"), q.ID, fork, q.Version, second); err != nil {
		t.Fatal(err)
	}
	match := func(user Actor, session string, hints ResolveHints, status, project string) ProjectResolution {
		t.Helper()
		got, err := s.ResolveProject(ctx, user, session, hints)
		if err != nil || got.Status != status || valueOrEmpty(got.SelectedProject) != project {
			t.Fatalf("resolution %s / %s wanted %s: %v", got.Status, got.Reason, status, err)
		}
		return got
	}
	hint := IdentityHint{Kind: "git_repository", Issuer: first.Instance, ProofRef: alias.ID, Fingerprint: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(first.Instance+":"+first.Provider)))}
	mapped := ResolveHints{IdentityHints: []IdentityHint{hint}}
	match(actor, "", mapped, "matched", p.ID)
	s.repositoryProbe.origins[origin] = false
	match(actor, "", mapped, "unknown", "")
	match(actor, "", ResolveHints{RepositoryURL: first.HTTPS}, "unknown", "")
	s.repositoryProbe.origins[origin] = true
	for _, raw := range append(slices.Clone(first.SSH), first.HTTPS) {
		match(actor, "", ResolveHints{RepositoryURL: raw}, "matched", p.ID)
	}
	for _, raw := range []string{origin + "/team/app.git", origin + "/team/App", "ssh://git@git.example.invalid:2223/team/App.git", "git@unknown:team/App.git"} {
		match(actor, "", ResolveHints{RepositoryURL: raw}, "unknown", "")
	}
	h := ResolveHints{Remotes: []ResolveRemote{{Name: "upstream", FetchURLs: []string{first.HTTPS}, PushURLs: []string{second.HTTPS}}}}
	match(actor, "", h, "matched", p.ID)
	h.Remotes[0].FetchURLs = append(h.Remotes[0].FetchURLs, second.HTTPS)
	match(actor, "", h, "ambiguous", "")
	h.RepositoryURL = second.HTTPS
	match(actor, "", h, "matched", q.ID)
	foreign, _, err := s.Bootstrap(ctx, NewID("other"), "Other", "Other")
	if err != nil {
		t.Fatal(err)
	}
	if got := match(foreign, "", ResolveHints{RepositoryURL: first.HTTPS}, "unknown", ""); len(got.Candidates) != 0 {
		t.Fatal("foreign candidate count")
	}
	if _, err := s.ListRepositoryAliases(ctx, foreign, p.ID, "", 10); err == nil {
		t.Fatal("foreign alias history")
	}
	if requests.Load() != 0 {
		t.Fatal("resolution triggered a network request")
	}
	session, err := s.OpenSession(ctx, admin("bound"), SessionOpen{Mode: "new_from_saved_revision", ExplicitProjectID: p.ID, Baseline: SessionBaseline{RevisionID: *p.RevisionID}})
	if err != nil || len(session.WorkspaceIDs) != 1 {
		t.Fatalf("session: %v %s", err, session.Stage)
	}
	conflict := match(actor, session.ID, ResolveHints{RepositoryURL: second.HTTPS}, "binding_conflict", "")
	if conflict.Reason != "BINDING_CONFLICT" || len(conflict.Candidates) != 2 {
		t.Fatal("fork switched session silently")
	}
	match(actor, session.ID, ResolveHints{}, "matched", p.ID)
	if requests.Load() != 0 {
		t.Fatal("session resolution left the database")
	}
	probe, err := s.ProbeRepositoryRef(ctx, actor, map[string]any{"repository_url": first.SSH[0], "check_remote": true}, "")
	if err != nil || probe.Status != "unreachable" || valueOrEmpty(probe.RepositoryID) != repo || valueOrEmpty(probe.CanonicalIdentity) != "enterprise:source100" || requests.Load() != 1 {
		t.Fatalf("offline: %v %s", err, probe.Status)
	}
	w, err := s.GetWorkspace(ctx, actor, session.WorkspaceIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	checkpoint, err := s.CheckpointWorkspace(ctx, admin("checkpoint"), w.ID, "host_local", w.Version, nil)
	if err != nil {
		t.Fatal(err)
	}
	resume, err := s.OpenSession(ctx, admin("offline"), SessionOpen{Mode: "new_from_saved_revision", Baseline: SessionBaseline{CheckpointID: checkpoint.ID}})
	if err != nil || len(resume.WorkspaceIDs) != 1 || resume.WorkspaceIDs[0] == w.ID || resume.GuestAgentReady || requests.Load() != 1 {
		t.Fatalf("offline resume: %v", err)
	}
	moved := first
	moved.Previous = alias.ID
	moved.HTTPS = origin + "/moved/App.git"
	moved.SSH = nil
	if _, err := s.RegisterRepositoryAlias(ctx, admin("stale"), p.ID, repo, p.Version, moved); err == nil {
		t.Fatal("stale revision")
	}
	bad := moved
	bad.Provider = "otherID"
	if _, err := s.RegisterRepositoryAlias(ctx, admin("replace"), p.ID, repo, p.Version+1, bad); err == nil {
		t.Fatal("silently rebound instance")
	}
	blind := moved
	blind.Previous = ""
	if _, err := s.RegisterRepositoryAlias(ctx, admin("blind"), p.ID, repo, p.Version+1, blind); err == nil {
		t.Fatal("blind update replaced evidence")
	}
	next, err := s.RegisterRepositoryAlias(ctx, admin("rename"), p.ID, repo, p.Version+1, moved)
	if err != nil {
		t.Fatal(err)
	}
	match(actor, "", ResolveHints{RepositoryURL: first.HTTPS}, "unknown", "")
	match(actor, "", ResolveHints{RepositoryURL: moved.HTTPS}, "matched", p.ID)
	replay, err := s.RegisterRepositoryAlias(ctx, admin("alias"), p.ID, repo, p.Version, first)
	if err != nil || replay.State != "superseded" {
		t.Fatal("replay reactivated old address")
	}
	if _, err := s.RevokeProjectIdentity(ctx, admin("revoke"), p.ID, *next.IdentityID, p.Version+2); err != nil {
		t.Fatal(err)
	}
	match(actor, "", ResolveHints{RepositoryURL: moved.HTTPS}, "unknown", "")
	history, err := s.ListRepositoryAliases(ctx, actor, p.ID, "", 1)
	if err != nil || len(history.Items) != 1 || history.Items[0].State != "revoked" || history.Next == nil {
		t.Fatalf("history: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE project_identities SET expires_at=clock_timestamp() WHERE tenant_id=$1 AND project_id=$2`, actor.TenantID, q.ID); err != nil {
		t.Fatal(err)
	}
	match(actor, "", ResolveHints{RepositoryURL: second.HTTPS}, "unknown", "")
}

func TestPostgresRepositoryAliasesProviderTransfer(t *testing.T) {
	s, ctx, cmd, p, _ := storageFixture(t)
	actor := cmd.Actor
	admin := func(key string) Command { return fixtureCommand(actor, key) }
	repo := secretRepository(t, ctx, s, actor, p.ID)
	var requests atomic.Int32
	var current atomic.Int64
	current.Store(101)
	const old = "https://github.com/acme/old.git"
	const next = "https://github.com/acme/new.git"
	s.repositoryProbe = &repositoryProbeClient{origins: map[string]bool{"https://github.com:443": true, "https://api.github.com:443": true},
		client: &http.Client{Transport: gitIdentityFixture(func(r *http.Request) (*http.Response, error) {
			requests.Add(1)
			name := strings.TrimPrefix(r.URL.Path, "/repos/")
			if r.URL.Host != "api.github.com" || name != "acme/old" && name != "acme/new" {
				t.Fatal("unapproved endpoint")
			}
			body := fmt.Sprintf(`{"id":%d,"full_name":"%s","clone_url":"https://github.com/%s.git","ssh_url":"git@github.com:%s.git"}`, current.Load(), name, name, name)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}}
	if _, err := s.VerifyRepositoryEvidence(ctx, admin("misleading"), p.ID, repo, old, "", "", "999"); err == nil {
		t.Fatal("unconfirmed ID bound to repository")
	}
	if _, err := s.VerifyRepositoryEvidence(ctx, admin("verify"), p.ID, repo, old, "", "", "101"); err != nil {
		t.Fatal(err)
	}
	hint := IdentityHint{Kind: "git_repository", Issuer: "github.com", ProofRef: repo, Fingerprint: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("github.com:101")))}
	if _, err := s.bindProjectIdentity(ctx, admin("bind"), p.ID, p.Version, hint); err != nil {
		t.Fatal(err)
	}
	resolve := func(raw, want string) {
		t.Helper()
		count := requests.Load()
		result, err := s.ResolveProject(ctx, actor, "", ResolveHints{RepositoryURL: raw})
		if err != nil || valueOrEmpty(result.SelectedProject) != want || requests.Load() != count {
			t.Fatalf("provider lookup %s: %v", result.Status, err)
		}
	}
	for _, value := range []string{old, "git@github.com:ACME/old.git", "ssh://git@github.com/acme/Old", "https://github.com/acme/old"} {
		resolve(value, p.ID)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE repository_probe_evidence SET valid_until=clock_timestamp() WHERE tenant_id=$1`, actor.TenantID); err != nil {
		t.Fatal(err)
	}
	resolve(old, "")
	page, err := s.ListRepositoryAliases(ctx, actor, p.ID, "", 10)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("history: %v", err)
	}
	if _, err := s.VerifyRepositoryIdentity(ctx, admin("unchecked-move"), p.ID, repo, next); err == nil {
		t.Fatal("rename missing alias CAS")
	}
	if _, err := s.VerifyRepositoryEvidence(ctx, admin("stale-proof"), p.ID, repo, next, "", page.Items[0].ID, "102"); err == nil {
		t.Fatal("different provider ID bypassed confirmation")
	}
	if _, err := s.VerifyRepositoryEvidence(ctx, admin("move"), p.ID, repo, next, "", page.Items[0].ID, "101"); err != nil {
		t.Fatal(err)
	}
	resolve(next, p.ID)
	resolve(old, "")
	current.Store(202)
	_, err = s.ProbeRepositoryRef(ctx, actor, map[string]any{"repository_url": old, "check_remote": true}, "")
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "REPOSITORY_IDENTITY_CHANGED" {
		t.Fatalf("URL reuse %v", err)
	}
	resolve(old, "")
	resolve(next, p.ID)
	page, err = s.ListRepositoryAliases(ctx, actor, p.ID, "", 10)
	if err != nil || len(page.Items) != 2 || page.Items[1].State != "conflict" || page.Items[0].URL != next || page.Items[0].Provider != "101" {
		t.Fatalf("rename history: %v", err)
	}
	if _, err = s.VerifyRepositoryIdentity(ctx, admin("replace"), p.ID, repo, next); !errors.As(err, &problem) || problem.Code != "REPOSITORY_IDENTITY_CHANGED" {
		t.Fatalf("ID replacement %v", err)
	}
	resolve(next, "")
}
