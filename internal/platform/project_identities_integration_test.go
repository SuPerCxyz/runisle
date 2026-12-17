package platform

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPostgresProjectIdentityRequiresVerifiedGitRepository(t *testing.T) {
	s, ctx, cmd, project, _ := storageFixture(t)
	tenant := cmd.Actor.TenantID
	repository := NewID("repo")
	if _, err := s.pool.Exec(ctx, `INSERT INTO project_repositories(tenant_id,project_id,id,creator_id,connector_id,connector_repository_ref)
		VALUES($1,$2,$3,$4,'fixture-connector','fixture-repo')`, tenant, project.ID, repository, cmd.Actor.UserID); err != nil {
		t.Fatal(err)
	}
	hint := IdentityHint{Kind: "git_repository", Issuer: githubCloudInstance, ProofRef: repository,
		Fingerprint: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("github.com:3902")))}
	cmd.Key = "unverified-git"
	if _, err := s.bindProjectIdentity(ctx, cmd, project.ID, project.Version, hint); !sessionNotFound(err) {
		t.Fatalf("an unverified Git record enabled project identification: %v", err)
	}
	s.repositoryProbe = &repositoryProbeClient{origins: map[string]bool{"https://github.com:443": true, "https://api.github.com:443": true},
		client: &http.Client{Transport: gitIdentityFixture(func(req *http.Request) (*http.Response, error) {
			if req.URL.String() != "https://api.github.com/repos/org/project" {
				return nil, errors.New("unexpected provider request")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"id":3902,"full_name":"Org/Project",
				"clone_url":"https://github.com/Org/Project.git","ssh_url":"git@github.com:Org/Project.git"}`))}, nil
		})}}
	cmd.Key = "verify-git"
	if _, err := s.VerifyRepositoryIdentity(ctx, cmd, project.ID, repository, "git@github.com:Org/Project.git"); err != nil {
		t.Fatal(err)
	}
	wrongIssuer := hint
	wrongIssuer.Issuer = "untrusted.example"
	cmd.Key = "wrong-issuer"
	if _, err := s.bindProjectIdentity(ctx, cmd, project.ID, project.Version, wrongIssuer); !sessionNotFound(err) {
		t.Fatalf("a caller assigned a new issuer to an existing Git proof: %v", err)
	}
	cmd.Key = "bind-git"
	bound, err := s.bindProjectIdentity(ctx, cmd, project.ID, project.Version, hint)
	if err != nil || bound.Kind != "git_repository" || bound.Verification.Method != "repository_registry" || bound.Fingerprint != hint.Fingerprint {
		t.Fatalf("verified Git proof could not bind a tenant-scoped identity: %+v %v", bound, err)
	}
	resolution, err := s.ResolveProject(ctx, cmd.Actor, "", ResolveHints{IdentityHints: []IdentityHint{hint}})
	if err != nil || resolution.Status != "matched" || valueOrEmpty(resolution.SelectedProject) != project.ID {
		t.Fatalf("the Git proof did not resolve its bound project: %+v %v", resolution, err)
	}
	cmd.Key = "shared-repo-project"
	second, err := s.CreateProject(ctx, cmd, CreateProject{Name: "Another project of the same repository"})
	if err != nil {
		t.Fatal(err)
	}
	secondHint := hint
	secondHint.ProofRef = NewID("repo")
	if _, err := s.pool.Exec(ctx, `INSERT INTO project_repositories(tenant_id,project_id,id,creator_id,connector_id,connector_repository_ref)
		VALUES($1,$2,$3,$4,'fixture-connector','fixture-repo')`, tenant, second.ID, secondHint.ProofRef, cmd.Actor.UserID); err != nil {
		t.Fatal(err)
	}
	cmd.Key = "verify-second-git"
	if _, err := s.VerifyRepositoryIdentity(ctx, cmd, second.ID, secondHint.ProofRef, "https://github.com/org/project"); err != nil {
		t.Fatal(err)
	}
	cmd.Key = "bind-second-git"
	if _, err := s.bindProjectIdentity(ctx, cmd, second.ID, second.Version, secondHint); err != nil {
		t.Fatal(err)
	}
	if resolved, err := s.ResolveProject(ctx, cmd.Actor, "", ResolveHints{IdentityHints: []IdentityHint{hint}}); err != nil ||
		resolved.Status != "ambiguous" || len(resolved.Candidates) != 2 || resolved.SelectedProject != nil {
		t.Fatalf("a Git repository bound to two projects remained an automatic match: %+v %v", resolved, err)
	}
	var launches int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM operations WHERE tenant_id=$1 AND kind='sandbox.create'`, tenant).
		Scan(&launches); err != nil || launches != 0 {
		t.Fatalf("an ambiguous identity scheduled a sandbox: %d %v", launches, err)
	}
	cmd.Key = "revoke-git"
	if _, err := s.RevokeProjectIdentity(ctx, cmd, project.ID, bound.ID, project.Version+1); err != nil {
		t.Fatal(err)
	}
	if resolved, err := s.ResolveProject(ctx, cmd.Actor, "", ResolveHints{IdentityHints: []IdentityHint{hint}}); err != nil ||
		resolved.Status != "unknown" || len(resolved.Candidates) != 0 {
		t.Fatalf("the revoked Git alias still matched a project: %+v %v", resolved, err)
	}
	if resolved, err := s.ResolveProject(ctx, cmd.Actor, "", ResolveHints{IdentityHints: []IdentityHint{secondHint}}); err != nil ||
		resolved.Status != "matched" || valueOrEmpty(resolved.SelectedProject) != second.ID {
		t.Fatalf("the revoked Git alias affected an independent project: %+v %v", resolved, err)
	}
}
