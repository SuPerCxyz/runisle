package platform

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestarchive"
	"runisle/internal/runtime"
)

type testAllocationFixture struct {
	service   *Service
	context   context.Context
	owner     Command
	project   Project
	target    testTarget
	run       testRun
	parent    *claim
	component testComponent
	provider  *testAllocationProvider
}

type testAllocationProvider struct {
	workspaceGuestFixture
}

func (p *testAllocationProvider) Create(ctx context.Context, req runtime.CreateRequest) (runtime.Instance, error) {
	instance, err := p.workspaceGuestFixture.Create(ctx, req)
	instance.CPUCount, instance.MemoryMB = req.CPUCount, req.MemoryMB
	p.instance = instance
	return instance, err
}

func (p *testAllocationProvider) Probe(ctx context.Context, ref runtime.Ref, marker string) (runtime.Readiness, error) {
	ready, err := p.workspaceGuestFixture.Probe(ctx, ref, marker)
	ready.GuestAgentSHA256 = strings.Repeat("b", 64)
	return ready, err
}

func (*testAllocationProvider) AllowsResidentPause() bool { return true }

func (p *testAllocationProvider) SetResidentPause(_ context.Context, _ runtime.Ref, pause bool) error {
	p.instance.State = "running"
	if pause {
		p.instance.State = "paused"
	}
	return nil
}

func createTestAllocationFixture(t *testing.T) testAllocationFixture {
	t.Helper()
	s, ctx, cmd, project, _ := storageFixture(t)
	digest := "sha256:" + strings.Repeat("b", 64)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	provider := &testAllocationProvider{workspaceGuestFixture: workspaceGuestFixture{root: root, afterImport: func(guestarchive.Receipt) {}}}
	binding := RuntimeBinding{TenantID: cmd.Actor.TenantID, InstanceID: "test-allocation", TemplateRevisionID: "test-allocation-image",
		BuildRef: digest, BuildMarkerSHA256: strings.Repeat("a", 64), Provider: provider, NativePlaywrightPolicy: "fixture-local",
		CatalogArtifact: PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: digest, RootFSDigest: digest, GuestAgentDigest: digest, FirecrackerVersion: runtime.NativeFirecrackerVersion}}
	if err := s.ConfigureRuntime(ctx, binding); err != nil {
		t.Fatal(err)
	}
	cmd.Key = "target"
	target, err := s.changeTestTarget(ctx, cmd, "test_target_create", environmentArgs{"project_id": project.ID, "name": "Local target",
		"spec": testTargetSpec{Kind: "sandbox_service", ComponentKey: "runner", NetworkPolicy: binding.NativePlaywrightPolicy}})
	if err != nil {
		t.Fatal(err)
	}
	cmd.Key = "allocation-image"
	probeOperation, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: project.ID, TemplateID: binding.TemplateRevisionID})
	if err != nil {
		t.Fatal(err)
	}
	sandbox, err := readSandbox(ctx, s.pool, cmd.Actor, valueOrEmpty(probeOperation.ResourceID), false)
	if err != nil {
		t.Fatal(err)
	}
	intent := EnvironmentContext{TaskKind: "e2e", Role: "test_runner", Scope: EnvironmentScope{Kind: "project"}, TargetID: target.ID}
	analysis, err := s.computeEnvironmentAnalysis(ctx, s.pool, cmd.Actor, project.ID, valueOrEmpty(project.RevisionID), intent, nil)
	if err != nil {
		t.Fatal(err)
	}
	component := testComponent{Key: "runner", Role: intent.Role, Scope: intent.Scope}
	now := time.Now().UTC()
	probe := imageProbe{ID: NewID("probe"), Platform: &EnvironmentPlatform{OS: "linux", Architecture: "amd64"},
		Tools: []measuredEnvironmentTool{}, Details: map[string]string{}, Outcome: "verified", ObservedAt: now}
	expires := now.Add(5 * time.Minute)
	plan := environmentPlanRecord{ResolvedEnvironmentPlan: ResolvedEnvironmentPlan{ID: NewID("env-plan"), ProjectID: project.ID,
		RevisionID: analysis.RevisionID, Context: intent, DependencyFingerprint: analysis.Fingerprint, Origin: "automatic",
		TemplateRevisionID: binding.TemplateRevisionID, RuntimeInstanceID: binding.InstanceID, ProviderKind: runtime.NativeKind,
		Artifact: binding.CatalogArtifact, RevalidateAfter: &expires},
		ProbeID: probe.ID, BuildRef: binding.BuildRef, Marker: binding.BuildMarkerSHA256, RuntimeIdentity: binding.Provider.Fingerprint(),
		Constraints: environmentRunConstraints{TargetVersion: target.Version, TargetDigest: target.Digest,
			Resources: map[string]int{"vcpu": 1, "memory_mb": 1024}}}
	route := json.RawMessage(`{"kind":"direct"}`)
	preview := testPreview{ID: NewID("preview"), ProjectID: project.ID, PlanID: NewID("test-plan"), PlanRevision: NewID("test-plan-rev"),
		ProjectRevision: plan.RevisionID, PlanVersion: 1, Resolver: testMatrixResolver, ExpiresAt: expires, CellCount: 1, RawCount: 1, Budget: testBudget{Cells: 1, Parallelism: 1, Attempts: 1, Timeout: 120},
		Cells: []testCell{{ID: NewID("cell"), PlanID: NewID("cell-plan"), TargetID: target.ID, TargetVersion: target.Version, TargetDigest: target.Digest,
			Components: []testComponentPlan{{Key: component.Key, PlanID: &plan.ID}}, Capability: "supported", Required: true, Route: &route}},
		RequiredSupported: 1}
	preview.Hash, err = preview.digest()
	if err != nil {
		t.Fatal(err)
	}
	var run testRun
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		if err := s.saveRuntimeImageProbe(ctx, tx, &claim{ID: probeOperation.ID, Command: cmd}, sandbox, probe, runtime.Instance{}); err != nil {
			return err
		}
		image, err := readEnvironmentImage(ctx, tx, cmd.Actor, "", binding.TemplateRevisionID)
		if err != nil {
			return err
		}
		plan.ImageVersion = image.Version
		if err := insertResolvedEnvironmentPlan(ctx, tx, cmd.Actor, &plan); err != nil {
			return err
		}
		args := []any{cmd.Actor.TenantID, project.ID, preview.PlanID, preview.PlanRevision}
		if _, err := tx.Exec(ctx, `INSERT INTO test_plans(tenant_id,project_id,id,current_revision_id) VALUES($1,$2,$3,$4)`, args...); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO test_plan_revisions(tenant_id,project_id,plan_id,id,revision_number,name,spec,spec_sha256)
			VALUES($1,$2,$3,$4,1,'Allocation fixture','{"matrix":{"max_cells":1},"parallelism_limit":1,"timeout_seconds":120}' ,$5)`, append(args, strings.Repeat("a", 64))...); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO test_matrix_previews(tenant_id,project_id,plan_id,plan_revision_id,id,project_revision_id,result)
			VALUES($1,$2,$3,$4,$5,$6,$7)`, append(args, preview.ID, plan.RevisionID, preview)...); err != nil {
			return err
		}
		run, err = s.persistTestRun(ctx, tx, cmd.Actor, cmd, preview, "require_all_supported")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	parent, err := s.claimOperationKind(ctx, "allocation-parent", time.Minute, "test.run")
	if err != nil || parent == nil {
		t.Fatalf("claim TestRun: %v %v", parent, err)
	}
	run.State = "running"
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		return writeRunProjection(ctx, tx, cmd.Actor.TenantID, run)
	}); err != nil {
		t.Fatal(err)
	}
	return testAllocationFixture{s, ctx, cmd, project, target, run, parent, component, provider}
}

func (f *testAllocationFixture) prepare() (testAttempt, error) {
	return f.service.prepareNativeAttempt(f.context, f.parent, &f.run, &f.run.Jobs[0], []testComponent{f.component}, nil, time.Now().Add(time.Minute))
}

func (f *testAllocationFixture) sandbox(attempt testAttempt) (Operation, error) {
	cmd, input := f.createSandboxInput(attempt)
	return f.service.CreateSandbox(f.context, cmd, input)
}

func (f *testAllocationFixture) createSandboxInput(attempt testAttempt) (Command, CreateSandbox) {
	cmd := f.owner
	cmd.Key = "test-child"
	cmd.test = &testRuntimeCommand{claim: f.parent, jobID: f.run.Jobs[0].ID, attemptID: attempt.ID}
	workspace := attempt.Workspaces[0]
	return cmd, CreateSandbox{ProjectID: f.project.ID, PlanID: workspace.Plan, WorkspaceIDs: []string{workspace.Workspace}}
}

func requireAllocationError(t *testing.T, err error, code string) {
	t.Helper()
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

func TestPostgresTestRunAllocationCAS(t *testing.T) {
	t.Run("archive_wins_workspace", func(t *testing.T) {
		f := createTestAllocationFixture(t)
		tx, err := f.service.pool.Begin(f.context)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(f.context)
		actor := f.owner.Actor
		if err := authorizeProjectWrite(f.context, tx, actor, f.project.ID); err != nil {
			t.Fatal(err)
		}
		var blocker int
		if err := tx.QueryRow(f.context, "SELECT pg_backend_pid()").Scan(&blocker); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() {
			_, err := f.prepare()
			result <- err
		}()
		for {
			var waiting bool
			err := f.service.pool.QueryRow(f.context, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`,
				blocker).Scan(&waiting)
			if err != nil {
				t.Fatal(err)
			}
			if waiting {
				break
			}
			select {
			case err := <-result:
				t.Fatalf("allocation did not wait for the project write: %v", err)
			case <-f.context.Done():
				t.Fatal(f.context.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
		if _, err := tx.Exec(f.context, `UPDATE test_plans SET state='archived',version=version+1 WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
			actor.TenantID, f.project.ID, f.run.PlanID); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(f.context); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			requireAllocationError(t, err, "ENVIRONMENT_REVALIDATION_REQUIRED")
		case <-f.context.Done():
			t.Fatal(f.context.Err())
		}
		var count int
		if err := f.service.pool.QueryRow(f.context, `SELECT count(*) FROM workspaces WHERE tenant_id=$1 AND project_id=$2`,
			actor.TenantID, f.project.ID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("archive committed first, allocated %d workspaces: %v", count, err)
		}
	})

	for _, phase := range []string{"reservation", "dispatch"} {
		t.Run("target_change_wins_"+phase, func(t *testing.T) {
			f := createTestAllocationFixture(t)
			attempt, err := f.prepare()
			if err != nil {
				t.Fatal(err)
			}
			workspace := attempt.Workspaces[0].Workspace
			var op Operation
			if phase == "dispatch" {
				op, err = f.sandbox(attempt)
				if err != nil {
					t.Fatal(err)
				}
			}
			cmd := f.owner
			cmd.Key = "update-target"
			spec := f.target.Spec
			spec.HealthPath = "/ready"
			changed, err := f.service.changeTestTarget(f.context, cmd, "test_target_update", environmentArgs{"project_id": f.project.ID,
				"target_id": f.target.ID, "expected_version": float64(f.target.Version), "spec": spec})
			if err != nil || changed.Version != f.target.Version+1 {
				t.Fatalf("update target: %v %v", changed, err)
			}
			if phase == "reservation" {
				_, err := f.sandbox(attempt)
				requireAllocationError(t, err, "ENVIRONMENT_REVALIDATION_REQUIRED")
			} else {
				child, err := f.service.claimOperationSelection(f.context, "allocation-child", time.Minute, "sandbox.create", true)
				if err != nil || child == nil || child.ID != op.ID {
					t.Fatalf("claim child: %v %v", child, err)
				}
				if err := f.service.processRuntimeOperation(f.context, child); err != nil {
					t.Fatal(err)
				}
				result, err := f.service.GetOperation(f.context, cmd.Actor, op.ID)
				if err != nil || result.State != "failed" || valueOrEmpty(result.ErrorCode) != "ENVIRONMENT_REVALIDATION_REQUIRED" {
					t.Fatalf("stale dispatch returned %v %v", result, err)
				}
			}
			var count, dispatched int
			expectedSandboxes := 0
			if phase == "dispatch" {
				expectedSandboxes = 1
			}
			var lease *string
			if err := f.service.pool.QueryRow(f.context, `SELECT w.writer_lease_id,count(b.id),
				count(b.id) FILTER (WHERE b.create_dispatched OR b.state<>'FAILED' OR b.provider_sandbox_id IS NOT NULL)
				FROM workspaces w LEFT JOIN runtime_sandboxes b ON (b.tenant_id,b.workspace_id)=(w.tenant_id,w.id)
				WHERE w.tenant_id=$1 AND w.id=$2 GROUP BY w.writer_lease_id`, cmd.Actor.TenantID, workspace).Scan(&lease, &count, &dispatched); err != nil {
				t.Fatal(err)
			}
			if lease != nil || dispatched != 0 || f.provider.instance.ID != "" || count != expectedSandboxes {
				t.Fatalf("sandbox count=%d wrong state=%d lease=%v Guest=%s", count, dispatched, lease, f.provider.instance.ID)
			}
		})
	}

	for _, phase := range []string{"reservation", "dispatch"} {
		t.Run("owner_revocation_wins_"+phase, func(t *testing.T) {
			f := createTestAllocationFixture(t)
			attempt, err := f.prepare()
			if err != nil {
				t.Fatal(err)
			}
			var operation Operation
			if phase == "dispatch" {
				operation, err = f.sandbox(attempt)
				if err != nil {
					t.Fatal(err)
				}
			}
			cmd := f.owner
			cmd.Key = "other-admin"
			admin, err := f.service.CreateUser(f.context, cmd, "Other administrator", "admin")
			if err != nil {
				t.Fatal(err)
			}
			cmd.Key = "other-key"
			key, _, err := f.service.IssueKey(f.context, cmd, admin.ID, "Revocation", time.Now().Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			cmd.Actor.UserID, cmd.Actor.KeyID = admin.ID, key.ID
			cmd.Key = "revoke-owner"
			if _, err := f.service.RevokeKey(f.context, cmd, f.owner.Actor.KeyID); err != nil {
				t.Fatal(err)
			}
			if phase == "reservation" {
				_, err = f.sandbox(attempt)
				requireAllocationError(t, err, "AUTH_REQUIRED")
				if state, _ := nativeTestError(err, false); state != "blocked" {
					t.Fatalf("revocation should block the TestRun, got %s", state)
				}
			} else {
				child, err := f.service.claimOperationSelection(f.context, "allocation-child", time.Minute, "sandbox.create", true)
				if err != nil || child == nil || child.ID != operation.ID {
					t.Fatalf("claim child: %v %v", child, err)
				}
				if err := f.service.processRuntimeOperation(f.context, child); err != nil {
					t.Fatal(err)
				}
				result, err := f.service.GetOperation(f.context, f.owner.Actor, operation.ID)
				if err != nil || result.State != "failed" || valueOrEmpty(result.ErrorCode) != "AUTH_REQUIRED" || f.provider.instance.ID != "" {
					t.Fatalf("revoked owner triggered Guest dispatch: %s %s %v", result.State, valueOrEmpty(result.ErrorCode), err)
				}
			}
			var lease *string
			if err := f.service.pool.QueryRow(f.context, `SELECT writer_lease_id FROM workspaces WHERE tenant_id=$1 AND id=$2`,
				cmd.Actor.TenantID, attempt.Workspaces[0].Workspace).Scan(&lease); err != nil || lease != nil {
				t.Fatalf("revoked owner obtained a workspace lease: %v %v", lease, err)
			}
		})
	}
}
