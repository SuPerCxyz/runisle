package platform

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

type testRuntimeCommand struct {
	claim     *claim
	jobID     string
	attemptID string
	component string
}

type testAttempt struct {
	ID          string                  `json:"attempt_id"`
	Number      int                     `json:"attempt_number"`
	State       string                  `json:"state"`
	Browser     bool                    `json:"browser_required"`
	Workspaces  []testWorkspace         `json:"component_workspaces"`
	Components  []observedTestComponent `json:"observed_components"`
	AppOS       *browserDeviceOS        `json:"application_os"`
	RunnerOS    *browserDeviceOS        `json:"runner_os"`
	Browsers    []observedTestBrowser   `json:"observed_browsers"`
	Executions  []string                `json:"execution_ids"`
	Artifacts   []string                `json:"artifact_ids"`
	Checkpoints []string                `json:"checkpoint_ids"`
	Retries     int                     `json:"framework_retry_count"`
	Counts      testCounts              `json:"test_counts"`
	Coverage    *testCoverage           `json:"coverage"`
	ExitCode    *int                    `json:"exit_code"`
	Error       *string                 `json:"error_code"`
	Cleanup     testCleanup             `json:"cleanup"`
	StartedAt   *time.Time              `json:"started_at"`
	FinishedAt  *time.Time              `json:"finished_at"`
}

type testWorkspace struct {
	Key       string  `json:"component_key"`
	Role      string  `json:"role"`
	Workspace string  `json:"workspace_id"`
	Sandbox   *string `json:"sandbox_id"`
	Plan      string  `json:"plan_id"`
}

type observedTestComponent struct {
	Key      string          `json:"component_key"`
	Role     string          `json:"role"`
	Plan     string          `json:"plan_id"`
	Runtime  string          `json:"runtime_instance_id"`
	Template string          `json:"template_revision_id"`
	OS       browserDeviceOS `json:"os"`
	Evidence []string        `json:"verification_artifact_ids"`
}

type observedTestBrowser struct {
	Location         string          `json:"location"`
	Framework        string          `json:"framework"`
	Protocol         string          `json:"protocol"`
	Engine           string          `json:"engine"`
	Brand            string          `json:"brand"`
	Version          string          `json:"version"`
	Channel          *string         `json:"channel"`
	BrowserOS        browserDeviceOS `json:"browser_os"`
	Provider         *string         `json:"provider_id"`
	ProviderRevision *string         `json:"provider_revision_id"`
	ProviderSession  *string         `json:"provider_session_id"`
	Capabilities     string          `json:"capabilities_artifact_id"`
	Context          any             `json:"context"`
	Evidence         []string        `json:"verification_artifact_ids"`
	ObservedAt       time.Time       `json:"observed_at"`
}

type browserContext struct {
	Headless bool           `json:"headless"`
	Viewport map[string]int `json:"viewport"`
}

type testCounts struct {
	Total   int `json:"total"`
	Passed  int `json:"passed"`
	Failed  int `json:"failed"`
	Skipped int `json:"skipped"`
}

type testCoverage struct {
	Inventory        string    `json:"test_inventory_sha256"`
	Shard            testShard `json:"shard"`
	FrameworkVersion string    `json:"framework_version"`
	Complete         bool      `json:"complete"`
}

type testCleanup struct {
	State    string   `json:"state"`
	Sessions []string `json:"provider_session_ids"`
	Evidence []string `json:"evidence_artifact_ids"`
	Reason   *string  `json:"reason"`
}

func newTestAttempt() testAttempt {
	return testAttempt{ID: NewID("attempt"), Number: 1, State: "provisioning", Browser: true, StartedAt: testNow(),
		Workspaces: []testWorkspace{}, Components: []observedTestComponent{}, Browsers: []observedTestBrowser{},
		Executions: []string{}, Checkpoints: []string{}, Artifacts: []string{},
		Cleanup: testCleanup{State: "not_started", Sessions: []string{}, Evidence: []string{}}}
}

func (job testJob) lastAttempt() *testAttempt {
	if len(job.Attempts) == 0 {
		return nil
	}
	return &job.Attempts[len(job.Attempts)-1]
}

func (job *testJob) setAttempt(attempt testAttempt) {
	if last := job.lastAttempt(); last != nil && last.ID == attempt.ID {
		*last = attempt
	} else {
		job.Attempts = append(job.Attempts, attempt)
	}
	job.State, job.Error, job.StartedAt, job.FinishedAt = attempt.State, attempt.Error, job.Attempts[0].StartedAt, attempt.FinishedAt
	job.Workspaces, job.Executions, job.Checkpoints = attempt.Workspaces, attempt.Executions, attempt.Checkpoints
	job.Artifacts = []string{}
	for _, completed := range job.Attempts {
		job.Artifacts = append(job.Artifacts, completed.Artifacts...)
	}
	job.Flaky = attempt.State == "passed" && (attempt.Retries > 0 || slices.ContainsFunc(job.Attempts, func(prior testAttempt) bool {
		return prior.State == "failed"
	}))
}

func (job testJob) mayRetry(policy *testRetryPolicy) bool {
	last := job.lastAttempt()
	if policy == nil || len(job.Attempts) >= min(policy.Attempts, MaxTestAttempts) || last == nil || last.FinishedAt == nil || last.Cleanup.State != "completed" {
		return false
	}
	switch valueOrEmpty(last.Error) {
	case "ASSERTION_FAILED":
		return slices.Contains(policy.On, "assertion_failed")
	case "EXECUTION_TIMED_OUT", "COMMAND_TIMED_OUT":
		return slices.Contains(policy.On, "timed_out")
	case "SESSION_ABSENT", "TRANSPORT_UNCERTAIN":
		return slices.Contains(policy.On, "browser_disconnected")
	case "BROWSER_ARTIFACT_UNVERIFIED", "SCREENSHOT_UNVERIFIED":
		return slices.Contains(policy.On, "artifact_error")
	case "APP_READINESS_FAILED", "BROWSER_EXECUTION_FAILED", "GUEST_BUSY", "GUEST_NOT_READY", "NATIVE_START_FAILED",
		"NATIVE_CAPACITY_UNAVAILABLE", "PROVIDER_UNAVAILABLE", "WORKSPACE_NOT_READY":
		return slices.Contains(policy.On, "environment_error")
	default:
		return false
	}
}

func (s *Service) prepareNativeAttempt(ctx context.Context, owner *claim, run *testRun, job *testJob,
	components []testComponent, retry *testRetryPolicy, deadline time.Time) (testAttempt, error) {
	attempt := newTestAttempt()
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, owner)
		if err != nil {
			return err
		}
		if state == "cancel_requested" {
			return errTestRunCancelled
		}
		if !deadline.After(time.Now().Add(3 * time.Second)) {
			return context.DeadlineExceeded
		}
		actor, err := currentActor(ctx, tx, owner.Command.Actor)
		if err != nil {
			return err
		}
		if err := requireAdmin(tx, actor); err != nil {
			return err
		}
		if err := authorizeProjectWrite(ctx, tx, actor, run.ProjectID); err != nil {
			return err
		}
		runID, preview, err := readTestAllocationPreview(ctx, tx, actor, run.ProjectID, owner.ID)
		if err != nil {
			return err
		}
		if runID != run.ID || preview.ProjectRevision != run.ProjectRevision {
			return conflicts("TEST_ATTEMPT_CHANGED", "The worker no longer owns the fixed TestRun input.")
		}
		var persisted testJob
		if err := tx.QueryRow(ctx, `SELECT result FROM test_jobs WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND cell_id=$4 FOR UPDATE`,
			actor.TenantID, run.ProjectID, run.ID, job.CellID).Scan(&persisted); err != nil {
			return err
		}
		if persisted.ID != job.ID || persisted.State != job.State || len(persisted.Attempts) != len(job.Attempts) {
			return conflicts("TEST_ATTEMPT_CHANGED", "The persisted cell attempt changed before preparation.")
		}
		if len(persisted.Attempts) >= preview.Budget.Attempts {
			return conflicts("TEST_ATTEMPT_CHANGED", "The cell has exhausted its fixed platform attempt budget.")
		}
		if last := persisted.lastAttempt(); last != nil && (last.ID != job.lastAttempt().ID || !persisted.mayRetry(retry)) {
			return conflicts("TEST_ATTEMPT_CHANGED", "The previous cell attempt does not allow another allocation.")
		}
		cell, err := testAllocationCell(preview, persisted)
		if err != nil {
			return err
		}
		if _, err := fixedTestCellTarget(ctx, tx, actor.TenantID, run.ProjectID, cell); err != nil {
			return err
		}
		attempt.Number = len(persisted.Attempts) + 1
		revision, err := readRevision(ctx, tx, actor.TenantID, run.ProjectID, run.ProjectRevision)
		if err != nil {
			return err
		}
		files, err := projectFiles(ctx, tx, actor.TenantID, revision)
		if err != nil {
			return err
		}
		if err := s.verifyManifest(ctx, tx, actor.TenantID, run.ProjectID, files); err != nil {
			return err
		}
		digest, err := contentDigest(files)
		if err != nil {
			return err
		}
		for _, component := range components {
			var fixedID string
			for _, plan := range cell.Components {
				if plan.Key == component.Key {
					fixedID = valueOrEmpty(plan.PlanID)
					break
				}
			}
			base, err := readEnvironmentPlan(ctx, tx, actor, fixedID)
			if err != nil {
				return err
			}
			if base.ProjectID != run.ProjectID || base.RevisionID != run.ProjectRevision || base.Context.TargetID != cell.TargetID || base.ProviderKind != runtime.NativeKind {
				return conflicts("PLAN_STALE", "The fixed component plan does not belong to this execution.")
			}
			if _, err := s.validateExecutablePlan(ctx, tx, actor, base, true); err != nil {
				return err
			}
			workspace, err := insertOwnedWorkspace(ctx, tx, actor, run.ProjectID, run.ProjectRevision, "Test attempt "+attempt.ID, files, digest, digest, &actor.UserID)
			if err != nil {
				return err
			}
			checkpoint, err := saveCheckpoint(ctx, tx, actor, workspace, nil)
			if err != nil {
				return err
			}
			derived, err := pinTestWorkspace(ctx, tx, actor, base, workspace)
			if err != nil {
				return err
			}
			attempt.Workspaces = append(attempt.Workspaces, testWorkspace{Key: component.Key, Role: component.Role, Workspace: workspace.ID, Plan: derived})
			attempt.Checkpoints = append(attempt.Checkpoints, checkpoint.ID)
			if err := record(ctx, tx, owner.Command, &run.ProjectID, &owner.ID, "test.workspace_prepared", workspace.ID, "saved_local"); err != nil {
				return err
			}
		}
		persisted.setAttempt(attempt)
		if err := writeTestJobProjection(ctx, tx, actor.TenantID, run, persisted, state); err != nil {
			return err
		}
		return preview.checkExpiry()
	})
	return attempt, err
}

func pinTestWorkspace(ctx context.Context, tx pgx.Tx, actor Actor, base environmentPlanRecord, workspace workspaceRecord) (string, error) {
	plan := base.ResolvedEnvironmentPlan
	plan.ID, plan.CreatedAt, plan.Generation, plan.Digest = NewID("env-plan"), time.Now().UTC(), &workspace.CurrentGeneration, ""
	var err error
	plan.Digest, err = contentDigest([]any{base.ID, plan, workspace.ID, workspace.FileDigest, base.Constraints, base.RuntimeIdentity,
		base.BuildRef, base.Marker, base.ImageVersion, base.ProbeID})
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO resolved_environment_plans(tenant_id,project_id,id,revision_id,workspace_id,profile_id,profile_revision_id,
		template_revision_id,binding_id,binding_version,image_version,probe_id,runtime_identity,build_ref,marker_sha256,constraints,result)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)`, actor.TenantID, plan.ProjectID, plan.ID, plan.RevisionID,
		workspace.ID, plan.ProfileID, plan.ProfileRevisionID, plan.TemplateRevisionID, plan.BindingID, base.BindingVersion, base.ImageVersion, base.ProbeID,
		base.RuntimeIdentity, base.BuildRef, base.Marker, base.Constraints, plan)
	return plan.ID, err
}
