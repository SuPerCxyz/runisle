package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image/png"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/nativeguest"
)

type testArtifact struct {
	ID        string    `json:"artifact_id"`
	Project   string    `json:"project_id"`
	Run       string    `json:"test_run_id"`
	Job       string    `json:"job_id"`
	Cell      string    `json:"cell_id"`
	Attempt   string    `json:"attempt_id"`
	Kind      string    `json:"kind"`
	SHA256    string    `json:"sha256"`
	Size      int       `json:"size_bytes"`
	MediaType string    `json:"media_type"`
	URI       string    `json:"resource_uri"`
	Redaction string    `json:"redaction_state"`
	Created   time.Time `json:"created_at"`
	Expires   time.Time `json:"expires_at"`
}

type testArtifactData struct {
	id        string
	kind      string
	media     string
	body      []byte
	redaction string
	proof     any
	cleanup   bool
}

func newTestProof(proof any, cleanup bool) testArtifactData {
	return testArtifactData{id: NewID("test-artifact"), kind: "environment_proof", media: "application/json", proof: proof, cleanup: cleanup}
}

func artifactSHA(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (s *Service) collectNativeTestEvidence(ctx context.Context, actor Actor, b sandboxRecord, input nativeRunInput,
	browser nativeBrowserPlan, spec testPlanSpec, attempt *testAttempt) ([]testArtifactData, error) {
	files, err := s.filesFor(actor, b)
	if err != nil {
		return nil, err
	}
	path := "suite-" + input.Tag
	result, err := files.ReadFile(ctx, b.ref(), path+".json", 0, 16<<10)
	if err != nil {
		return nil, runtimeProblem(err)
	}
	var observed nativeRunResult
	if result.Path != path+".json" || result.Truncated || result.Size != int64(len(result.Content)) || result.SHA256 != artifactSHA(result.Content) ||
		json.Unmarshal(result.Content, &observed) != nil || observed.Tag != input.Tag || observed.Engine != input.Engine ||
		observed.Version != input.Version || observed.Framework != input.Framework || observed.UID != 1000 || observed.Arch != "x64" ||
		observed.Kernel != browser.Browser.OS.Version || observed.Origin != input.Origin || observed.AppSHA != input.AppSHA ||
		observed.SuiteSHA != input.SuiteSHA || observed.Passed == nil || *observed.Passed != (*attempt.ExitCode == 0) {
		return nil, conflicts("BROWSER_RESULT_UNVERIFIED", "The Guest result did not match the browser plan, workspace inputs and execution exit.")
	}
	screenshot, err := files.ReadFile(ctx, b.ref(), path+".png", 0, nativeguest.MaxFile)
	if err != nil {
		return nil, runtimeProblem(err)
	}
	config, parseErr := png.DecodeConfig(bytes.NewReader(screenshot.Content))
	if screenshot.Path != path+".png" || screenshot.Truncated || screenshot.Size != int64(len(screenshot.Content)) ||
		screenshot.SHA256 != artifactSHA(screenshot.Content) || observed.Screenshot != screenshot.SHA256 || parseErr != nil ||
		config.Width != browser.Context.Viewport["width"] || config.Height != browser.Context.Viewport["height"] {
		return nil, conflicts("BROWSER_ARTIFACT_UNVERIFIED", "The screenshot did not match the Guest result or fixed viewport.")
	}
	if _, err := png.Decode(bytes.NewReader(screenshot.Content)); err != nil {
		return nil, conflicts("BROWSER_ARTIFACT_UNVERIFIED", "The Guest did not return a complete PNG image.")
	}
	if err := measureNativeSuiteCoverage(input, observed, attempt); err != nil {
		return nil, err
	}
	captures, captureEvidence, captureErr := collectBrowserCaptures(ctx, files, b, input, observed, *attempt)
	// Never retain an untrusted receipt or the original trace or log digest.
	observed.Captures = nil
	proof := newTestProof(map[string]any{"guest_result": observed, "execution_id": attempt.Executions[0],
		"workspace_id": b.WorkspaceID, "workspace_generation": b.WorkspaceGeneration, "checkpoint_id": b.WorkspaceCheckpoint,
		"workspace_archive_sha256": b.WorkspaceArchiveDigest, "sandbox_id": b.ID, "incarnation_id": b.Readiness.IncarnationID,
		"build_marker_sha256": b.MarkerSHA256, "guest_agent_version": b.Readiness.GuestAgentVersion, "template_revision_id": b.TemplateRevisionID,
		"derived_environment_plan_id": b.PlanID, "verified_browser_image_probe_ids": browser.Evidence, "test_inventory_sha256": attempt.Coverage.Inventory,
		"shard": attempt.Coverage.Shard, "browser_captures": captureEvidence, "selected_cases": input.Cases}, false)
	attempt.AppOS, attempt.RunnerOS = &browser.Browser.OS, &browser.Browser.OS
	working := attempt.Workspaces[0]
	for _, candidate := range attempt.Workspaces {
		if candidate.Workspace == valueOrEmpty(b.WorkspaceID) {
			working = candidate
			break
		}
	}
	attempt.Components = []observedTestComponent{{Key: working.Key, Role: working.Role, Plan: *b.PlanID,
		Runtime: b.RuntimeInstanceID, Template: b.TemplateRevisionID, OS: browser.Browser.OS, Evidence: []string{proof.id}}}
	attempt.Browsers = []observedTestBrowser{{Location: "local", Framework: "playwright", Protocol: "playwright", Engine: observed.Engine,
		Brand: browser.Browser.Brand, Version: observed.Version, BrowserOS: browser.Browser.OS, Capabilities: browser.Evidence[0],
		Context: browser.Context, Evidence: []string{proof.id}, ObservedAt: time.Now().UTC()}}
	data := []testArtifactData{proof}
	if slices.Contains(spec.Artifacts.Kinds, "screenshot") && (spec.Artifacts.Collect == "always" || !*observed.Passed || attempt.Retries > 0) {
		data = append(data, testArtifactData{id: NewID("test-artifact"), kind: "screenshot", media: "image/png", body: screenshot.Content})
	}
	data, err = appendTestReports(data, spec, *attempt, observed.Cases, *observed.Passed)
	if err != nil {
		return data, conflicts("BROWSER_ARTIFACT_UNVERIFIED", "The test reports could not be generated from the verified result.")
	}
	data = append(data, captures...)
	if captureErr != nil && *observed.Passed {
		return data, captureErr
	}
	if !*observed.Passed {
		return data, conflicts("ASSERTION_FAILED", "The fixed browser suite reported a failed assertion.")
	}
	return data, nil
}

func (s *Service) saveTestAttempt(ctx context.Context, claim *claim, run *testRun, job *testJob, attempt *testAttempt,
	retention int, data []testArtifactData) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, claim)
		if err != nil {
			return err
		}
		if state == "cancel_requested" && attempt.Error == nil {
			attempt.Error = ptrTestString("CANCELLED")
			if attempt.State == "passed" {
				attempt.State = "cancelled"
			}
		}
		tenant := claim.Command.Actor.TenantID
		now := time.Now().UTC()
		if err := insertTestArtifacts(ctx, tx, tenant, run, job, attempt, data, now, now.Add(time.Duration(retention)*time.Second)); err != nil {
			return err
		}
		job.setAttempt(*attempt)
		return writeTestJobProjection(ctx, tx, tenant, run, *job, state)
	})
}

func insertTestArtifacts(ctx context.Context, tx pgx.Tx, tenant string, run *testRun, job *testJob, attempt *testAttempt, data []testArtifactData, now, expires time.Time) error {
	for _, item := range data {
		if item.proof != nil {
			if proof, ok := item.proof.(map[string]any); ok && proof["guest_result"] != nil && attempt.Coverage != nil && attempt.Coverage.Shard.Count > 1 {
				proof["source"] = sourceForReport(run, job, attempt, item.id)
			}
			var err error
			item.body, err = json.Marshal(item.proof)
			if err != nil {
				return err
			}
		}
		if item.redaction == "" {
			item.redaction = "not_required"
		}
		artifact := testArtifact{ID: item.id, Project: run.ProjectID, Run: run.ID, Job: job.ID, Cell: job.CellID, Attempt: attempt.ID,
			Kind: item.kind, MediaType: item.media, Size: len(item.body), SHA256: artifactSHA(item.body), Redaction: item.redaction,
			Created: now, Expires: expires, URI: "microvm://test-runs/" + run.ID + "/artifacts/" + item.id}
		if _, err := tx.Exec(ctx, `INSERT INTO test_artifacts(tenant_id,project_id,run_id,cell_id,id,result,expires_at,body)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, tenant, run.ProjectID, run.ID, job.CellID, artifact.ID, artifact, artifact.Expires, item.body); err != nil {
			return err
		}
		attempt.Artifacts = append(attempt.Artifacts, item.id)
		if item.cleanup {
			attempt.Cleanup.Evidence = append(attempt.Cleanup.Evidence, item.id)
		}
	}
	return nil
}

// ReadTestArtifact shares the retention, access and byte checks across REST and MCP.
func (s *Service) ReadTestArtifact(ctx context.Context, actor Actor, runID, id string) (string, []byte, error) {
	if !ValidID(runID) || !ValidID(id) {
		return "", nil, NotFound()
	}
	var artifact testArtifact
	var body []byte
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		return visibleError(tx.QueryRow(ctx, `SELECT a.result,a.body FROM test_artifacts a
            JOIN test_jobs j ON (j.tenant_id,j.project_id,j.run_id,j.cell_id)=(a.tenant_id,a.project_id,a.run_id,a.cell_id)
			JOIN projects p ON (p.tenant_id,p.id)=(a.tenant_id,a.project_id)
			WHERE a.tenant_id=$1 AND a.run_id=$4 AND a.id=$5 AND a.expires_at>clock_timestamp() AND a.body IS NOT NULL
			AND a.result->>'artifact_id'=a.id AND a.result->>'test_run_id'=a.run_id
            AND a.result->>'project_id'=a.project_id AND a.result->>'cell_id'=a.cell_id
            AND j.result->>'job_id'=a.result->>'job_id'
            AND EXISTS (SELECT 1 FROM jsonb_array_elements(j.result->'attempts') attempt
                WHERE attempt->>'attempt_id'=a.result->>'attempt_id' AND (attempt->'artifact_ids') ? a.id)
            AND `+readProjectPermission, actor.TenantID, actor.UserID, actor.Role, runID, id).Scan(&artifact, &body))
	})
	if err != nil {
		return "", nil, err
	}
	media := testArtifactMedia(artifact.Kind)
	if !artifact.Expires.After(time.Now()) {
		return "", nil, NotFound()
	}
	if media == "" || artifact.Size != len(body) || artifact.SHA256 != artifactSHA(body) || artifact.MediaType != media {
		return "", nil, conflicts("ARTIFACT_UNVERIFIED", "The artifact bytes no longer match their stored digest.")
	}
	return media, body, nil
}

func unsupportedRemoteTestArtifact(kind string) bool {
	return testArtifactMedia(kind) == "" || kind == "video" || kind == "trace"
}

func testArtifactMedia(kind string) string {
	switch kind {
	case "environment_proof", "coverage":
		return "application/json"
	case "screenshot":
		return "image/png"
	case "junit":
		return "application/xml"
	case "html_report":
		return "text/html; charset=utf-8"
	case "stdout", "stderr":
		return "text/plain; charset=utf-8"
	case "trace":
		return "application/zip"
	case "video":
		return "video/webm"
	default:
		return ""
	}
}

func (s *Service) cleanupExpiredTestArtifacts(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `WITH expired AS (
		SELECT tenant_id,project_id,run_id,id FROM test_artifacts WHERE expires_at<=clock_timestamp()
		ORDER BY expires_at LIMIT 128 FOR UPDATE SKIP LOCKED
	) DELETE FROM test_artifacts a USING expired e WHERE (a.tenant_id,a.project_id,a.run_id,a.id)=(e.tenant_id,e.project_id,e.run_id,e.id)`)
	return err
}
