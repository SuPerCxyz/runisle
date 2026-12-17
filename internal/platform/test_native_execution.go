package platform

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

type nativeRunInput struct {
	nativeSuiteSettings
	Tag         string                 `json:"tag"`
	App         string                 `json:"app"`
	Suite       string                 `json:"suite"`
	AppSHA      string                 `json:"app_sha256"`
	SuiteSHA    string                 `json:"suite_sha256"`
	Origin      string                 `json:"origin"`
	Health      string                 `json:"health"`
	Engine      string                 `json:"engine"`
	Version     string                 `json:"version"`
	Framework   string                 `json:"framework"`
	ExistingApp bool                   `json:"existing_app,omitempty"`
	Capture     *nativeArtifactCapture `json:"artifact_capture,omitempty"`
}

type nativeRunResult struct {
	Tag        string                  `json:"tag"`
	Engine     string                  `json:"engine"`
	Version    string                  `json:"version"`
	Framework  string                  `json:"framework"`
	Kernel     string                  `json:"kernel"`
	Arch       string                  `json:"arch"`
	UID        int                     `json:"uid"`
	AppSHA     string                  `json:"app_sha256"`
	SuiteSHA   string                  `json:"suite_sha256"`
	Origin     string                  `json:"origin"`
	Screenshot string                  `json:"screenshot_sha256"`
	Passed     *bool                   `json:"passed"`
	Inventory  string                  `json:"test_inventory_sha256,omitempty"`
	Runner     string                  `json:"suite_runner,omitempty"`
	Shard      *testShard              `json:"shard,omitempty"`
	Cases      []nativeSuiteCaseResult `json:"cases,omitempty"`
	Captures   []browserCaptureReceipt `json:"captured_artifacts,omitempty"`
}

type nativeBrowserPlan struct {
	Browser struct {
		Engine  string          `json:"engine"`
		Brand   string          `json:"brand"`
		Version string          `json:"version"`
		OS      browserDeviceOS `json:"os"`
	} `json:"resolved_browser"`
	Context  browserContext `json:"resolved_context"`
	Evidence []string       `json:"verification_artifact_ids"`
}

func (s *Service) runNativeTestJob(ctx, worker context.Context, claim *claim, actor Actor, run *testRun, job *testJob,
	cell testCell, spec testPlanSpec, deadline time.Time, terminal error, cancelled *atomic.Bool) error {
	var attempt testAttempt
	disabled := len(spec.Components) != 1 || cell.disabledTopology()
	if disabled && terminal == nil {
		terminal = unsupportedTestRoute()
	}
	if latest := job.lastAttempt(); latest != nil && latest.FinishedAt == nil {
		attempt = *latest
	} else if terminal == nil {
		attempt, terminal = s.prepareNativeAttempt(ctx, claim, run, job, spec.Components, spec.Retry, deadline)
		if terminal == nil {
			job.setAttempt(attempt)
		}
	}
	if errors.Is(terminal, errLeaseLost) || worker.Err() != nil {
		return errLeaseLost
	}
	if latest := job.lastAttempt(); latest == nil || latest.FinishedAt != nil {
		if latest != nil {
			// Preparation failed before a retry could be persisted. Keep its predecessor's result.
			return nil
		}
		job.State, job.Error = nativeTestError(terminal, cancelled.Load())
		job.FinishedAt = testNow()
		return s.writeTestJob(worker, claim, run, *job)
	}
	if attempt.Cleanup.State != "pending" {
		var evidence []testArtifactData
		if terminal == nil {
			evidence, terminal = s.executeNativeTest(ctx, claim, actor, run, job, cell, spec, deadline, &attempt)
		}
		if errors.Is(terminal, errLeaseLost) || worker.Err() != nil {
			return errLeaseLost
		}
		_, attempt.Error = nativeTestError(terminal, cancelled.Load())
		attempt.State, attempt.Cleanup.State = "collecting_artifacts", "pending"
		if err := s.saveTestAttempt(worker, claim, run, job, &attempt, spec.Artifacts.Retain, evidence); err != nil {
			return err
		}
	}
	cleanup, stop := context.WithTimeout(worker, 70*time.Second)
	defer stop()
	var cleanupEvidence []testArtifactData
	var err error
	if disabled && attempt.Error == nil {
		_, attempt.Error = nativeTestError(terminal, cancelled.Load())
	}
	if len(spec.Components) > 1 || len(attempt.Workspaces) > 1 {
		cleanupEvidence, err = s.cleanupNativeDAG(cleanup, claim, run, job, &attempt)
	} else {
		cleanupEvidence, err = s.cleanupNativeAttempt(cleanup, claim, run, job, &attempt)
	}
	if errors.Is(err, errLeaseLost) || worker.Err() != nil {
		return errLeaseLost
	}
	if err != nil {
		attempt.Cleanup.State = "failed"
		attempt.Cleanup.Reason = ptrTestString("The Native runtime did not confirm termination and workspace lease release.")
		if attempt.Error == nil {
			attempt.Error = ptrTestString("CLEANUP_UNVERIFIED")
		}
	}
	if _, remote := remoteCellPlan(cell); remote {
		browserCleanup, cancel := context.WithTimeout(worker, 12*time.Second)
		err := s.reconcileTestWebDriverSession(browserCleanup, claim, run, job, attempt)
		cancel()
		if errors.Is(err, errLeaseLost) || worker.Err() != nil {
			return errLeaseLost
		}
		if err != nil {
			attempt.Cleanup.State, attempt.Cleanup.Reason = "failed", ptrTestString("The remote browser session termination could not be confirmed.")
			if attempt.Error == nil {
				attempt.Error = ptrTestString("BROWSER_CLEANUP_UNVERIFIED")
			}
		}
	}
	attempt.State = nativeTestState(attempt)
	attempt.FinishedAt = testNow()
	return s.saveTestAttempt(worker, claim, run, job, &attempt, spec.Artifacts.Retain, cleanupEvidence)
}

var errTestRunCancelled = errors.New("test run cancellation was requested")

func nativeTestError(err error, cancelled bool) (string, *string) {
	if cancelled || errors.Is(err, errTestRunCancelled) {
		return "cancelled", ptrTestString("CANCELLED")
	}
	if err == nil {
		return "passed", nil
	}
	if errors.Is(err, context.Canceled) {
		return "error", ptrTestString("TEST_EXECUTION_INTERRUPTED")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed_out", ptrTestString("EXECUTION_TIMED_OUT")
	}
	var problem *Error
	if errors.As(err, &problem) && problem.Code != "" {
		switch problem.Code {
		case "ASSERTION_FAILED":
			return "failed", &problem.Code
		case "EXECUTION_TIMED_OUT", "COMMAND_TIMED_OUT", "EXPIRED":
			return "timed_out", &problem.Code
		case "PLAN_STALE", "PLAN_EXPIRED", "ENVIRONMENT_REVALIDATION_REQUIRED", "AUTH_REQUIRED", "UNAUTHORIZED", "FORBIDDEN", "TARGET_ORIGIN_DENIED":
			return "blocked", &problem.Code
		default:
			return "error", &problem.Code
		}
	}
	return "error", ptrTestString("TEST_EXECUTION_UNVERIFIED")
}

// Only the fixed Native browser command uses this status. The Guest's
// untrusted stdout/stderr is never parsed as an authorization decision.
func nativeBrowserDenied(exit Execution) bool {
	return exit.State == "exited" && exit.ExitCode != nil && *exit.ExitCode == 3
}

func nativeTestState(attempt testAttempt) string {
	if attempt.Error != nil {
		state, _ := nativeTestError(&Error{Code: *attempt.Error}, *attempt.Error == "CANCELLED")
		return state
	}
	if attempt.Coverage == nil || !attempt.Coverage.Complete || attempt.Counts.Total < 1 || attempt.Counts.Passed != attempt.Counts.Total ||
		attempt.ExitCode == nil || *attempt.ExitCode != 0 || attempt.Cleanup.State != "completed" {
		return "error"
	}
	return "passed"
}

func (s *Service) executeNativeTest(ctx context.Context, claim *claim, actor Actor, run *testRun, job *testJob, cell testCell,
	spec testPlanSpec, deadline time.Time, attempt *testAttempt) ([]testArtifactData, error) {
	work := &attempt.Workspaces[0]
	cmd := claim.Command
	cmd.test = &testRuntimeCommand{claim: claim, jobID: job.ID, attemptID: attempt.ID}
	cmd.Key = attempt.ID + "/create"
	create, err := testChild(ctx, s.pool, cmd.test, "sandbox.create")
	if errors.Is(err, pgx.ErrNoRows) {
		create, err = s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: run.ProjectID, PlanID: work.Plan,
			Name: "Test attempt " + attempt.ID, WorkspaceIDs: []string{work.Workspace}, HardExpiresAt: &deadline})
	}
	if err != nil {
		return nil, err
	}
	work.Sandbox = create.ResourceID
	if _, err := waitNativeTestChild(ctx, s, actor, create); err != nil {
		return nil, err
	}
	sandbox, err := readSandbox(ctx, s.pool, actor, valueOrEmpty(work.Sandbox), false)
	if err != nil {
		return nil, err
	}
	if !sandbox.Readiness.WorkspaceReady || !sandbox.Readiness.BuildVerified || !sandbox.Readiness.ToolsReady ||
		sandbox.ProviderID == nil || valueOrEmpty(sandbox.ParentTestOperation) != claim.ID || valueOrEmpty(sandbox.PlanID) != work.Plan ||
		valueOrEmpty(sandbox.WorkspaceID) != work.Workspace || valueOrEmpty(sandbox.WorkspaceCheckpoint) != attempt.Checkpoints[0] ||
		!digestPattern.MatchString(valueOrEmpty(sandbox.WorkspaceArchiveDigest)) {
		return nil, conflicts("WORKSPACE_NOT_READY", "The sandbox did not confirm the fixed build and workspace checkpoint.")
	}
	if fixed, remote := remoteCellPlan(cell); remote {
		return s.executeWebDriverTest(ctx, claim, actor, run, job, cell, spec, sandbox, attempt, fixed)
	}
	input, seconds, browser, err := s.nativeRunSpec(ctx, actor, run, cell, spec, sandbox, attempt.ID)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	execution, err := testChild(ctx, s.pool, cmd.test, "sandbox.exec")
	if errors.Is(err, pgx.ErrNoRows) {
		cmd.Key = attempt.ID + "/exec"
		execution, err = s.QueueExecution(ctx, cmd, sandbox.ID, GuestAction{Executable: "/usr/bin/node", WorkingDir: "/workspace",
			Args: []string{"/opt/runisle-browser/run.cjs", base64.RawURLEncoding.EncodeToString(encoded)}, TimeoutSeconds: seconds,
			Environment: map[string]string{"PLAYWRIGHT_BROWSERS_PATH": "/ms-playwright", "LANG": "C.UTF-8"}})
	}
	if err != nil {
		return nil, err
	}
	attempt.Executions = []string{valueOrEmpty(execution.ResourceID)}
	attempt.State = "running"
	job.setAttempt(*attempt)
	if err := s.writeTestJob(ctx, claim, run, *job); err != nil {
		return nil, err
	}
	if _, err := waitNativeTestChild(ctx, s, actor, execution); err != nil {
		return nil, err
	}
	exit, err := s.GetSandboxExecution(ctx, actor, sandbox.ID, attempt.Executions[0])
	if err != nil {
		return nil, err
	}
	attempt.ExitCode = exit.ExitCode
	if nativeBrowserDenied(exit) {
		return nil, conflicts("TARGET_ORIGIN_DENIED", "The Native runner blocked navigation outside its authorized test route.")
	}
	if exit.State != "exited" || exit.ExitCode == nil || *exit.ExitCode > 1 || *exit.ExitCode < 0 {
		return nil, conflicts("BROWSER_EXECUTION_FAILED", "The fixed browser runner did not finish a suite assertion.")
	}
	if err := s.transaction(ctx, func(tx pgx.Tx) error {
		current, err := currentActor(ctx, tx, claim.Command.Actor)
		if err != nil {
			return err
		}
		if err := requireAdmin(tx, current); err != nil {
			return err
		}
		if err := authorizeProjectWrite(ctx, tx, current, run.ProjectID); err != nil {
			return err
		}
		_, err = fixedTestTarget(ctx, tx, current.TenantID, run.ProjectID, cell.TargetID, cell.TargetVersion)
		return err
	}); err != nil {
		return nil, err
	}
	return s.collectNativeTestEvidence(ctx, actor, sandbox, input, browser, spec, attempt)
}

func (s *Service) nativeRunSpec(ctx context.Context, actor Actor, run *testRun, cell testCell, spec testPlanSpec, sandbox sandboxRecord, tag string) (nativeRunInput, int, nativeBrowserPlan, error) {
	var input nativeRunInput
	var browser nativeBrowserPlan
	var route nativeTestRoute
	config := s.configuredRuntime(actor.TenantID, sandbox.RuntimeInstanceID, sandbox.TemplateRevisionID)
	if cell.Route == nil || cell.Components[0].BrowserExecution == nil || json.Unmarshal(*cell.Route, &route) != nil ||
		json.Unmarshal(*cell.Components[0].BrowserExecution, &browser) != nil || len(browser.Evidence) == 0 ||
		config == nil || valueOrEmpty(cell.Components[0].RuntimeID) != config.InstanceID ||
		route.Policy != config.NativePlaywrightPolicy || browser.Browser.OS.Family != "linux" {
		return input, 0, browser, conflicts("PLAN_STALE", "The fixed browser plan or target route is no longer eligible.")
	}
	target, err := fixedTestTarget(ctx, s.pool, actor.TenantID, run.ProjectID, cell.TargetID, cell.TargetVersion)
	if err != nil {
		return input, 0, browser, err
	}
	if target.Digest != cell.TargetDigest || target.Spec.NetworkPolicy != route.Policy {
		return input, 0, browser, conflicts("PLAN_STALE", "The authorized target digest differs from the fixed preview.")
	}
	app, suite, seconds, err := s.fixedNativeSuitePaths(ctx, s.pool, actor, run.ProjectID, run.ProjectRevision, cell.Suite, spec.Components[0])
	if err != nil {
		return input, 0, browser, err
	}
	revision, err := readRevision(ctx, s.pool, actor.TenantID, run.ProjectID, run.ProjectRevision)
	if err != nil {
		return input, 0, browser, err
	}
	files, err := projectFiles(ctx, s.pool, actor.TenantID, revision)
	if err != nil {
		return input, 0, browser, err
	}
	manifest := fileIndex(files)
	settings, err := s.fixedNativeSuiteSettings(ctx, s.pool, actor, revision, spec.Components[0], cell, spec, target.Spec.HealthPath)
	if err != nil {
		return input, 0, browser, err
	}
	input = nativeRunInput{Tag: tag, App: app, Suite: suite, AppSHA: manifest[strings.TrimPrefix(app, "/workspace/")].SHA256,
		SuiteSHA: manifest[strings.TrimPrefix(suite, "/workspace/")].SHA256, Origin: route.BaseURL, Health: target.Spec.HealthPath,
		Engine: browser.Browser.Engine, Version: browser.Browser.Version, Framework: nativePlaywrightVersion, nativeSuiteSettings: settings,
		Capture: plannedNativeCapture(spec)}
	return input, seconds, browser, nil
}

func testChild(ctx context.Context, query queryRow, cmd *testRuntimeCommand, kind string) (Operation, error) {
	result, err := scanOperation(query.QueryRow(ctx, `SELECT `+operationFields+` FROM operations o WHERE o.tenant_id=$1
		AND o.parent_test_operation_id=$2 AND o.test_job_id=$3 AND o.kind=$4 AND COALESCE(o.test_component_key,'')=$5 AND o.test_attempt_id=$6`,
		cmd.claim.Command.Actor.TenantID, cmd.claim.ID, cmd.jobID, kind, cmd.component, cmd.attemptID))
	if sessionNotFound(err) {
		return result, pgx.ErrNoRows
	}
	return result, err
}

func (s *Service) cleanupNativeAttempt(ctx context.Context, claim *claim, run *testRun, job *testJob, attempt *testAttempt) ([]testArtifactData, error) {
	return s.cleanupNativeComponent(ctx, claim, run, job, attempt, &attempt.Workspaces[0], "")
}

func (s *Service) cleanupNativeComponent(ctx context.Context, claim *claim, run *testRun, job *testJob, attempt *testAttempt,
	work *testWorkspace, component string) ([]testArtifactData, error) {
	actor, cmd := claim.Command.Actor, claim.Command
	actor.Role = "admin"
	cmd.test = &testRuntimeCommand{claim: claim, jobID: job.ID, attemptID: attempt.ID, component: component}
	create, err := testChild(ctx, s.pool, cmd.test, "sandbox.create")
	if errors.Is(err, pgx.ErrNoRows) {
		attempt.Cleanup.State = "not_started"
		return nil, nil
	}
	if err != nil || create.ResourceID == nil {
		return nil, errors.Join(err, errors.New("missing Native test sandbox provenance"))
	}
	work.Sandbox = create.ResourceID
	for _, kind := range []string{"sandbox.exec", "sandbox.create"} {
		if err := s.settleNativeTestChild(ctx, actor, cmd.test, kind); err != nil {
			return nil, err
		}
	}
	var terminate Operation
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(ctx, tx, claim); err != nil {
			return err
		}
		terminate, err = testChild(ctx, tx, cmd.test, "sandbox.destroy")
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		b, err := readSandbox(ctx, tx, actor, *create.ResourceID, true)
		if err != nil {
			return err
		}
		if b.ProjectID != run.ProjectID || valueOrEmpty(b.ParentTestOperation) != claim.ID || b.ProviderKind != runtime.NativeKind ||
			valueOrEmpty(b.WorkspaceID) != work.Workspace {
			return Forbidden()
		}
		if err := runtimeBusy(ctx, tx, actor, b); err != nil {
			return err
		}
		terminate, err = enqueueRuntime(ctx, tx, actor, cmd, NewID("op"), b.ProjectID, b.ID, "sandbox.destroy", runtimeOperation{SandboxID: b.ID})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET active_operation_id=$3,version=version+1 WHERE tenant_id=$1 AND id=$2`,
			actor.TenantID, b.ID, terminate.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if _, err := waitNativeTestChild(ctx, s, actor, terminate); err != nil {
		return nil, err
	}
	b, err := readSandbox(ctx, s.pool, actor, *create.ResourceID, false)
	if err != nil {
		return nil, err
	}
	w, err := readWorkspace(ctx, s.pool, actor, work.Workspace, false)
	if err != nil {
		return nil, err
	}
	if b.State != "DELETED" || w.WriterID != nil || b.Readiness.WorkspaceReady {
		return nil, conflicts("CLEANUP_UNVERIFIED", "The Native sandbox or its workspace writer is still active.")
	}
	if b.ProviderID != nil {
		attempt.Cleanup.Sessions = append(attempt.Cleanup.Sessions, *b.ProviderID)
	}
	attempt.Cleanup.State = "completed"
	proof := map[string]any{"sandbox_id": b.ID, "provider_sandbox_id": b.ProviderID, "provider_state": b.ProviderState,
		"destroy_operation_id": terminate.ID, "sandbox_state": b.State, "workspace_id": w.ID, "writer_released": true}
	return []testArtifactData{newTestProof(proof, true)}, nil
}

func (s *Service) settleNativeTestChild(ctx context.Context, actor Actor, cmd *testRuntimeCommand, kind string) error {
	var child Operation
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(ctx, tx, cmd.claim); err != nil {
			return err
		}
		var err error
		child, err = testChild(ctx, tx, cmd, kind)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || terminalTestOperation(child.State) {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE operations SET status='cancel_requested',version=version+1
			WHERE tenant_id=$1 AND id=$2 AND status IN ('pending','running')`, actor.TenantID, child.ID)
		return err
	})
	if err != nil || child.ID == "" || terminalTestOperation(child.State) {
		return err
	}
	child, err = waitNativeTestChild(ctx, s, actor, child)
	if terminalTestOperation(child.State) {
		return nil
	}
	return err
}

func terminalTestOperation(state string) bool {
	return state == "succeeded" || state == "failed" || state == "cancelled"
}

func testOperationError(operation Operation) error {
	code := valueOrEmpty(operation.ErrorCode)
	if operation.State == "cancelled" {
		return context.Canceled
	}
	return &Error{Code: code, Message: "A Native test operation failed.", Status: http.StatusConflict}
}
