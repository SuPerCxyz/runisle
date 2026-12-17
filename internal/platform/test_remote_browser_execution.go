package platform

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/webdriver"
)

type webdriverSessionRecord struct {
	Provider string
	Revision string
	Digest   string
	ID       *string
	State    string
}

func testWebDriverSession(ctx context.Context, query queryRow, tenant string, run *testRun, job *testJob, attempt testAttempt) (webdriverSessionRecord, error) {
	var item webdriverSessionRecord
	err := query.QueryRow(ctx, `SELECT provider_id,provider_revision_id,configuration_sha256,provider_session_id,state
		FROM test_webdriver_sessions WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND cell_id=$4 AND attempt_id=$5`,
		tenant, run.ProjectID, run.ID, job.CellID, attempt.ID).Scan(&item.Provider, &item.Revision, &item.Digest, &item.ID, &item.State)
	return item, err
}

func (s *Service) writeWebDriverSession(ctx context.Context, claim *claim, run *testRun, job *testJob, attempt testAttempt,
	sessionID, state string) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(ctx, tx, claim); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE test_webdriver_sessions SET provider_session_id=COALESCE(NULLIF($6,''),provider_session_id),state=$7
			WHERE tenant_id=$1 AND project_id=$2 AND run_id=$3 AND cell_id=$4 AND attempt_id=$5 AND state<>'closed'`,
			claim.Command.Actor.TenantID, run.ProjectID, run.ID, job.CellID, attempt.ID, sessionID, state)
		if err == nil && tag.RowsAffected() != 1 {
			return conflicts("BROWSER_SESSION_CHANGED", "The browser session state changed before it could be recorded.")
		}
		return err
	})
}

func (s *Service) reconcileTestWebDriverSession(ctx context.Context, claim *claim, run *testRun, job *testJob, attempt testAttempt) error {
	tenant := claim.Command.Actor.TenantID
	record, err := testWebDriverSession(ctx, s.pool, tenant, run, job, attempt)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && record.State == "closed" {
		return nil
	}
	if err != nil {
		return err
	}
	provider, ok := s.browserProviders[tenant+"/"+record.Provider]
	if !ok || provider.config.Driver.Revision != record.Revision || provider.digest != record.Digest || record.ID == nil {
		return conflicts("BROWSER_CLEANUP_UNVERIFIED", "The exact provider or session is unavailable for cleanup.")
	}
	if err := provider.driver.CloseSession(ctx, *record.ID); err != nil {
		return err
	}
	return s.writeWebDriverSession(ctx, claim, run, job, attempt, "", "closed")
}

func (s *Service) executeWebDriverTest(ctx context.Context, claim *claim, actor Actor, run *testRun, job *testJob, cell testCell,
	spec testPlanSpec, sandbox sandboxRecord, attempt *testAttempt, fixed remoteBrowserPlan) ([]testArtifactData, error) {
	target, err := fixedTestTarget(ctx, s.pool, actor.TenantID, run.ProjectID, cell.TargetID, cell.TargetVersion)
	if err != nil {
		return nil, err
	}
	component := spec.Components[0]
	suite, file, err := s.readWebDriverSuite(ctx, s.pool, actor, run.ProjectID, run.ProjectRevision, cell.Suite, component)
	if err != nil {
		return nil, err
	}
	if err := s.verifyWebDriverSuiteInGuest(ctx, claim, actor, run, job, sandbox, attempt, component, file.SHA256); err != nil {
		return nil, err
	}
	runtimeProvider, err := s.providerFor(actor, sandbox)
	if err != nil {
		return nil, err
	}
	kernel, _ := runImageProbe(ctx, runtimeProvider, sandbox.ref(), "/usr/bin/uname", "-r")
	if kernel == "" {
		return nil, conflicts("BROWSER_RUNNER_UNVERIFIED", "The Guest did not confirm the runner kernel.")
	}
	attempt.RunnerOS = &browserDeviceOS{Family: "linux", Version: kernel}
	provider, err := s.registerWebDriverAttempt(ctx, claim, actor, run, job, cell, target, *attempt, fixed)
	if err != nil {
		return nil, err
	}
	setBrowserState := func(id, state string) error {
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
		defer cancel()
		return s.writeWebDriverSession(save, claim, run, job, *attempt, id, state)
	}
	request := provider.request()
	request.AllowedOrigins = target.Spec.Origins
	request.CaptureConsole = slices.Contains(spec.Artifacts.Kinds, "stdout") || slices.Contains(spec.Artifacts.Kinds, "stderr")
	request.PlatformVersion = fixed.Browser.OS.Version
	result, problem := provider.driver.RunRecorded(ctx, request, func(id string) error {
		return setBrowserState(id, "open")
	}, func(ctx context.Context, session *webdriver.Session) error {
		return suite.run(ctx, session, target.Spec.BaseURL)
	})
	state := "unknown"
	var driverError *webdriver.Error
	errors.As(problem, &driverError)
	if result.CleanupConfirmed || result.SessionID == "" && driverError != nil &&
		(driverError.Code == "SESSION_REJECTED" || driverError.Code == "CREDENTIAL_UNAVAILABLE") {
		state = "closed"
	}
	if err := setBrowserState(result.SessionID, state); err != nil {
		return nil, err
	}
	if state == "unknown" {
		return nil, conflicts("BROWSER_CLEANUP_UNVERIFIED", "The provider did not confirm browser session cleanup.")
	}
	if driverError != nil {
		return nil, conflicts(driverError.Code, "The fixed WebDriver command or session could not be verified.")
	}
	if problem != nil && !isTestAssertion(problem) {
		return nil, problem
	}
	if len(result.Screenshot) == 0 {
		return nil, conflicts("BROWSER_ARTIFACT_UNVERIFIED", "The browser returned no validated screenshot.")
	}
	evidence := webDriverEvidence(run, job, spec, sandbox, attempt, fixed, file.SHA256, result, problem)
	evidence, err = appendTestReports(evidence, spec, *attempt, nil, problem == nil)
	if err != nil {
		return evidence, conflicts("BROWSER_ARTIFACT_UNVERIFIED", "The WebDriver reports could not be generated from the verified result.")
	}
	return evidence, problem
}

func (s *Service) registerWebDriverAttempt(ctx context.Context, claim *claim, actor Actor, run *testRun, job *testJob,
	cell testCell, target testTarget, attempt testAttempt, fixed remoteBrowserPlan) (browserProvider, error) {
	var provider browserProvider
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, claim)
		if err != nil {
			return err
		}
		if state == "cancel_requested" {
			return errTestRunCancelled
		}
		actor, err = currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if err := requireAdmin(tx, actor); err != nil {
			return err
		}
		if err := authorizeProjectWrite(ctx, tx, actor, run.ProjectID); err != nil {
			return err
		}
		target, err = fixedTestTarget(ctx, tx, actor.TenantID, run.ProjectID, cell.TargetID, cell.TargetVersion)
		if err != nil {
			return err
		}
		current, matched, _, err := s.verifyRemoteBrowserPlan(ctx, tx, actor, target, &fixed.Request)
		if err != nil {
			return err
		}
		if current.Hash != fixed.Hash {
			return conflicts("PLAN_STALE", "The WebDriver endpoint, target or capability proof changed.")
		}
		provider = matched
		tag, err := tx.Exec(ctx, `INSERT INTO test_webdriver_sessions (tenant_id,project_id,run_id,cell_id,attempt_id,
			provider_id,provider_revision_id,configuration_sha256,state) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'opening') ON CONFLICT DO NOTHING`,
			actor.TenantID, run.ProjectID, run.ID, job.CellID, attempt.ID, provider.config.Driver.ID, provider.config.Driver.Revision, provider.digest)
		if err == nil && tag.RowsAffected() != 1 {
			return conflicts("BROWSER_SESSION_REPLAY_BLOCKED", "An earlier dispatch must be reconciled before starting a new browser session.")
		}
		return err
	})
	return provider, err
}

func (s *Service) verifyWebDriverSuiteInGuest(ctx context.Context, claim *claim, actor Actor, run *testRun, job *testJob,
	sandbox sandboxRecord, attempt *testAttempt, component testComponent, digest string) error {
	cmd := claim.Command
	cmd.test = &testRuntimeCommand{claim: claim, jobID: job.ID, attemptID: attempt.ID}
	op, err := testChild(ctx, s.pool, cmd.test, "sandbox.exec")
	if errors.Is(err, pgx.ErrNoRows) {
		var command GuestAction
		if err := json.Unmarshal(component.TestCommand, &command); err != nil {
			return err
		}
		cmd.Key = attempt.ID + "/exec"
		op, err = s.QueueExecution(ctx, cmd, sandbox.ID, command)
	}
	if err != nil {
		return err
	}
	attempt.Executions = []string{valueOrEmpty(op.ResourceID)}
	attempt.State = "running"
	job.setAttempt(*attempt)
	if err := s.writeTestJob(ctx, claim, run, *job); err != nil {
		return err
	}
	if _, err := waitNativeTestChild(ctx, s, actor, op); err != nil {
		return err
	}
	exit, err := s.GetSandboxExecution(ctx, actor, sandbox.ID, attempt.Executions[0])
	if err != nil {
		return err
	}
	var command GuestAction
	if err := json.Unmarshal(component.TestCommand, &command); err != nil {
		return err
	}
	guest, err := s.filesFor(actor, sandbox)
	if err != nil {
		return err
	}
	path := strings.TrimPrefix(command.Args[0], "/workspace/")
	file, err := guest.ReadFile(ctx, sandbox.ref(), path, 0, 64<<10)
	if err != nil {
		return runtimeProblem(err)
	}
	if exit.State != "exited" || exit.ExitCode == nil || *exit.ExitCode != 0 || file.Truncated ||
		file.Path != path || file.SHA256 != digest || artifactSHA(file.Content) != digest {
		return conflicts("BROWSER_SUITE_UNVERIFIED", "The Guest did not confirm the fixed JSON suite digest.")
	}
	return nil
}

func (s webdriverSuite) run(ctx context.Context, session *webdriver.Session, target string) error {
	if err := session.Navigate(ctx, target); err != nil {
		return err
	}
	for _, step := range s.Steps {
		if step.Action == "click" {
			if err := session.Click(ctx, step.CSS); err != nil {
				return err
			}
			continue
		}
		observed, err := session.Text(ctx, step.CSS)
		if err != nil {
			return err
		}
		if observed != step.Text {
			return conflicts("ASSERTION_FAILED", "The fixed browser suite reported a failed text assertion.")
		}
	}
	return nil
}

func isTestAssertion(err error) bool {
	var problem *Error
	return errors.As(err, &problem) && problem.Code == "ASSERTION_FAILED"
}

func webDriverEvidence(run *testRun, job *testJob, spec testPlanSpec, sandbox sandboxRecord, attempt *testAttempt,
	fixed remoteBrowserPlan, suiteDigest string, result webdriver.Result, outcome error) []testArtifactData {
	pass := outcome == nil
	exitCode := 0
	attempt.Counts.Total = 1
	if pass {
		attempt.Counts.Passed = 1
	} else {
		attempt.Counts.Failed = 1
		exitCode = 1
	}
	attempt.ExitCode = &exitCode
	attempt.Coverage = &testCoverage{Inventory: suiteDigest, Complete: true, FrameworkVersion: "1"}
	attempt.Coverage.Shard.Index, attempt.Coverage.Shard.Count = 1, 1
	logs, observations := collectDriverLogs(spec, result, pass)
	proof := newTestProof(map[string]any{"browser_captures": observations, "provider_session_id": result.SessionID, "provider_id": result.Provider,
		"provider_revision_id": result.Revision, "observed": result.Observed, "cleanup_confirmed": result.CleanupConfirmed,
		"test_run_id": run.ID, "cell_id": job.CellID, "suite_sha256": suiteDigest, "screenshot_sha256": artifactSHA(result.Screenshot),
		"runner_sandbox_id": sandbox.ID, "workspace_archive_sha256": sandbox.WorkspaceArchiveDigest, "exit_code": exitCode}, false)
	attempt.Components = []observedTestComponent{{Key: attempt.Workspaces[0].Key, Role: attempt.Workspaces[0].Role, Plan: *sandbox.PlanID,
		Runtime: sandbox.RuntimeInstanceID, Template: sandbox.TemplateRevisionID, OS: *attempt.RunnerOS, Evidence: []string{proof.id}}}
	attempt.Browsers = []observedTestBrowser{{Location: "remote", Framework: fixed.Request.Framework, Protocol: "webdriver",
		Engine: fixed.Browser.Engine, Brand: fixed.Browser.Brand, Version: result.Observed.Version,
		BrowserOS: browserDeviceOS{Family: result.Observed.Platform, Version: result.Observed.PlatformVersion}, Provider: &result.Provider,
		ProviderRevision: &result.Revision, ProviderSession: &result.SessionID, Capabilities: proof.id, Evidence: []string{proof.id},
		Context: fixed.Context, ObservedAt: time.Now().UTC()}}
	attempt.Cleanup.Sessions = append(attempt.Cleanup.Sessions, result.SessionID)
	data := append([]testArtifactData{proof}, logs...)
	if slices.Contains(spec.Artifacts.Kinds, "screenshot") && (spec.Artifacts.Collect == "always" || !pass) {
		data = append(data, testArtifactData{id: NewID("test-artifact"), kind: "screenshot", media: "image/png", body: result.Screenshot})
	}
	return data
}

func collectDriverLogs(spec testPlanSpec, result webdriver.Result, passed bool) ([]testArtifactData, []browserCaptureReceipt) {
	if spec.Artifacts.Collect == "failure" && passed {
		return nil, nil
	}
	var output []testArtifactData
	var observations []browserCaptureReceipt
	for _, kind := range []string{"stdout", "stderr"} {
		if !slices.Contains(spec.Artifacts.Kinds, kind) {
			continue
		}
		receipt := browserCaptureReceipt{Kind: kind, Reason: result.ConsoleUnavailable}
		var log []byte
		for _, entry := range result.Console {
			warning := entry.Level == "WARN" || entry.Level == "WARNING" || entry.Level == "ERROR" || entry.Level == "SEVERE"
			if warning != (kind == "stderr") {
				continue
			}
			message, _ := json.Marshal(entry.Message)
			log = append(log, "["+entry.Level+"] "...)
			log = append(log, message...)
			log = append(log, '\n')
			if len(log) > browserLogLimit {
				receipt.Reason = "ARTIFACT_SIZE_LIMIT"
				break
			}
		}
		if receipt.Reason == "" {
			body := redactCapturedLog(log)
			switch {
			case len(body) == 0:
				receipt.Reason = "NO_BROWSER_OUTPUT"
			case len(body) > browserLogLimit:
				receipt.Reason = "ARTIFACT_SIZE_LIMIT"
			default:
				receipt.Digest, receipt.Size = artifactSHA(body), len(body)
				output = append(output, testArtifactData{id: NewID("test-artifact"), kind: kind, media: testArtifactMedia(kind), body: body, redaction: "redacted"})
			}
		}
		observations = append(observations, receipt)
	}
	return output, observations
}
