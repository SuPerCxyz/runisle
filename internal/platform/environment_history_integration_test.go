package platform

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

type historyRuntimeFixture struct {
	workspaceGuestFixture
	identity string
}

func (f *historyRuntimeFixture) Fingerprint() string { return f.identity }

func TestPostgresEnvironmentHistoryPrivateScopeAndTie(t *testing.T) {
	s, ctx, cmd, project, _ := storageFixture(t)
	owner := cmd.Actor
	cmd.Key = "another-admin"
	user, err := s.CreateUser(ctx, cmd, "Another admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cmd.Key = "another-key"
	_, token, err := s.IssueKey(ctx, cmd, user.ID, "Other admin", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Authenticate(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	var private workspaceRecord
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		files := []File{}
		digest, err := contentDigest(files)
		if err != nil {
			return err
		}
		private, err = insertOwnedWorkspace(ctx, tx, owner, project.ID, *project.RevisionID, "Private", files, digest, digest, &owner.UserID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	input := environmentResolveInput{Project: project.ID, Revision: *project.RevisionID, Context: defaultEnvironmentContext()}
	analysis, err := s.computeEnvironmentAnalysis(ctx, s.pool, owner, input.Project, input.Revision, input.Context, nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	seed := func(template string, workspaceID *string, recorded time.Time) (selectedRuntimeImage, string) {
		digest := "sha256:" + strings.Repeat("b", 64)
		binding := RuntimeBinding{TenantID: owner.TenantID, InstanceID: template + "-host", TemplateRevisionID: template,
			BuildRef: digest, BuildMarkerSHA256: strings.Repeat("a", 64), Provider: &historyRuntimeFixture{identity: template + "-owner"},
			CatalogArtifact: PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: digest, RootFSDigest: digest, GuestAgentDigest: digest, FirecrackerVersion: "1.15.1"}}
		if err := s.ConfigureRuntime(ctx, binding); err != nil {
			t.Fatal(err)
		}
		cmd.Key = "history-" + template
		op, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: project.ID, TemplateID: template})
		if err != nil {
			t.Fatal(err)
		}
		box, err := readSandbox(ctx, s.pool, owner, valueOrEmpty(op.ResourceID), false)
		if err != nil {
			t.Fatal(err)
		}
		probe := imageProbe{ID: NewID("probe"), Platform: &EnvironmentPlatform{OS: "linux", Architecture: "amd64"},
			Tools: []measuredEnvironmentTool{}, Details: map[string]string{}, Outcome: "verified", ObservedAt: now}
		var candidate selectedRuntimeImage
		if err := s.transaction(ctx, func(tx pgx.Tx) error {
			if err := s.saveRuntimeImageProbe(ctx, tx, &claim{ID: op.ID, Command: cmd}, box, probe, runtime.Instance{}); err != nil {
				return err
			}
			var err error
			candidate.Image, err = readEnvironmentImage(ctx, tx, owner, "", template)
			if err != nil {
				return err
			}
			candidate.Tools = []selectedEnvironmentTool{}
			plan := environmentPlanRecord{ResolvedEnvironmentPlan: ResolvedEnvironmentPlan{ID: NewID("plan"), ProjectID: project.ID,
				RevisionID: input.Revision, Context: input.Context, DependencyFingerprint: analysis.Fingerprint, Origin: "automatic",
				TemplateRevisionID: template, RuntimeInstanceID: binding.InstanceID, Artifact: binding.CatalogArtifact, Tools: candidate.Tools, RevalidateAfter: candidate.Image.ExpiresAt},
				WorkspaceID: workspaceID, ImageVersion: candidate.Image.Version, ProbeID: probe.ID, BuildRef: binding.BuildRef,
				Marker: binding.BuildMarkerSHA256, RuntimeIdentity: binding.Provider.Fingerprint()}
			stale := plan
			stale.ID = NewID("plan")
			expired := time.Now().Add(-time.Minute)
			stale.RevalidateAfter = &expired
			var reason *Error
			if err := insertResolvedEnvironmentPlan(ctx, tx, owner, &stale); !errors.As(err, &reason) || reason.Code != "PLAN_STALE" {
				return errors.New("expired candidate did not lose its publication race")
			}
			var count int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM resolved_environment_plans WHERE tenant_id=$1 AND id=$2`, owner.TenantID, stale.ID).Scan(&count); err != nil {
				return err
			}
			if count != 0 {
				return errors.New("published an expired plan")
			}
			if err := insertResolvedEnvironmentPlan(ctx, tx, owner, &plan); err != nil {
				return err
			}
			if err := writeEnvironmentHistory(ctx, tx, cmd, op.ID, plan, "ready", &box, nil); err != nil {
				return err
			}
			// PE-040: redeliver the terminal event itself, independently of the
			// HTTP request's Idempotency-Key. The first fact is immutable.
			snapshot := func() (string, error) {
				var raw string
				err := tx.QueryRow(ctx, `SELECT jsonb_build_array(
				 (SELECT jsonb_agg(to_jsonb(h) ORDER BY h.id) FROM environment_history h WHERE h.tenant_id=$1 AND h.operation_id=$2),
				 (SELECT jsonb_agg(to_jsonb(b) ORDER BY b.id) FROM project_environment_bindings b WHERE b.tenant_id=$1 AND b.project_id=$3),
				 (SELECT bindings_version FROM projects WHERE tenant_id=$1 AND id=$3))::text`, owner.TenantID, op.ID, project.ID).Scan(&raw)
				return raw, err
			}
			before, err := snapshot()
			if err != nil {
				return err
			}
			newCommand := cmd
			newCommand.RequestID = NewID("retry")
			newCommand.Key = NewID("retry")
			if err := writeEnvironmentHistory(ctx, tx, newCommand, op.ID, plan, "ready", &box, nil); err != nil {
				return err
			}
			after, err := snapshot()
			if err != nil {
				return err
			}
			if before != after || strings.Count(after, "\"history_id\"") != 1 {
				return errors.New("PE-040 terminal redelivery changed history or bindings")
			}
			t.Log("PE-040 second terminal event kept one immutable row and unchanged defaults")
			_, err = tx.Exec(ctx, `UPDATE environment_history SET result=jsonb_set(result,'{recorded_at}',to_jsonb($3::timestamptz))
				WHERE tenant_id=$1 AND operation_id=$2`, owner.TenantID, op.ID, recorded)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return candidate, op.ID
	}
	privateImage, _ := seed("history-private", &private.ID, now)
	publicImage, publicOp := seed("history-shared", nil, now.Add(-time.Second))
	images := []selectedRuntimeImage{privateImage, publicImage}
	check := func(actor Actor, workspace *workspaceRecord, expected int) {
		t.Helper()
		selection := environmentHistorySelection{Origin: "automatic", Fingerprint: analysis.Fingerprint, Workspace: workspace}
		if index, err := preferredHistoryImage(ctx, s.pool, actor, input, selection, images); err != nil || index != expected {
			t.Fatalf("history ranking returned index %d, expected %d: %v", index, expected, err)
		}
	}
	check(owner, nil, 1)
	check(other, &private, 1)
	check(owner, &private, 0)
	if _, err := s.pool.Exec(ctx, `UPDATE environment_history SET result=jsonb_set(result,'{recorded_at}',to_jsonb($3::timestamptz))
		WHERE tenant_id=$1 AND operation_id=$2`, owner.TenantID, publicOp, now); err != nil {
		t.Fatal(err)
	}
	check(owner, &private, -1)
}
