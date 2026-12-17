package platform

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

const testPreviewTTL = 15 * time.Minute
const testMatrixResolver = "runisle-matrix/2"

type testComponentPlan struct {
	Key              string                `json:"component_key"`
	Role             string                `json:"role"`
	PlanID           *string               `json:"plan_id"`
	Resolution       EnvironmentResolution `json:"environment_resolution"`
	Capability       string                `json:"capability_status"`
	Reasons          []string              `json:"reasons"`
	RuntimeID        *string               `json:"runtime_instance_id"`
	ProfileRevision  *string               `json:"profile_revision_id"`
	TemplateRevision *string               `json:"template_revision_id"`
	BrowserExecution *json.RawMessage      `json:"browser_execution"`
	Resources        map[string]int        `json:"resource_limits"`
	ServiceBindings  []json.RawMessage     `json:"service_bindings"`
	Evidence         []string              `json:"evidence_artifact_ids"`
}

type testCell struct {
	ID            string              `json:"cell_id"`
	PlanID        string              `json:"cell_plan_id"`
	Selections    []testSelection     `json:"selections"`
	Required      bool                `json:"required"`
	TargetID      string              `json:"target_id"`
	TargetVersion int                 `json:"target_version"`
	TargetDigest  string              `json:"target_spec_sha256"`
	Suite         testSuiteRef        `json:"suite"`
	RunnerKey     string              `json:"primary_runner_component_key"`
	RunnerPlan    *string             `json:"primary_runner_plan_id"`
	Route         *json.RawMessage    `json:"target_route"`
	Capability    string              `json:"capability_status"`
	Reasons       []string            `json:"reasons"`
	Components    []testComponentPlan `json:"environment_plans"`
}

type testPreview struct {
	// Retry provenance is stored in its own columns, outside the public contract.
	derivedFrom         string
	originalRequired    int
	ID                  string           `json:"preview_id"`
	ProjectID           string           `json:"project_id"`
	PlanID              string           `json:"test_plan_id"`
	PlanRevision        string           `json:"test_plan_revision_id"`
	PlanVersion         int              `json:"test_plan_version"`
	ProjectRevision     string           `json:"project_revision_manifest_id"`
	Fingerprint         string           `json:"dependency_fingerprint"`
	Cells               []testCell       `json:"cells"`
	RawCount            int              `json:"raw_combination_count"`
	CellCount           int              `json:"final_cell_count"`
	Excluded            []testMatrixRule `json:"excluded_combinations"`
	Resolver            string           `json:"resolver_version"`
	Catalog             string           `json:"catalog_revision"`
	Capabilities        string           `json:"capability_revision"`
	Budget              testBudget       `json:"budget"`
	RequiredSupported   int              `json:"required_supported"`
	RequiredUnsupported int              `json:"required_unsupported"`
	RequiredUnverified  int              `json:"required_unverified"`
	Hash                string           `json:"preview_sha256"`
	CreatedAt           time.Time        `json:"created_at"`
	ExpiresAt           time.Time        `json:"expires_at"`
}

type testComponentChoice struct {
	Environment EnvironmentRequest
	Browser     *testBrowser
	Tools       []EnvironmentToolRequirement
	Conflict    string
}

func chooseTestComponent(spec testPlanSpec, component testComponent, values []testAxisValue) testComponentChoice {
	choice := testComponentChoice{Environment: component.Environment}
	var browser testBrowser
	base := component.Browser
	if base == nil && component.Role == "test_runner" {
		base = spec.Browser
	}
	if base != nil {
		browser, choice.Browser = *base, &browser
	}
	seen := make(map[string]bool)
	var request *testBrowserRequest
	var os *testBrowserOS
	for _, value := range values {
		if value.Component != component.Key {
			continue
		}
		if seen[value.Kind] && value.Kind != "tool_version" {
			choice.Conflict = "The matrix selects multiple values of the same kind for this component."
		}
		seen[value.Kind] = true
		switch value.Kind {
		case "browser_execution":
			browser, choice.Browser = *value.Execution, &browser
		case "browser":
			request = value.Browser
		case "browser_os":
			os = value.BrowserOS
		case "profile":
			override := EnvironmentRequest{Mode: "profile", ProfileID: value.Profile, ProfileRevisionID: value.ProfileVersion}
			if component.Environment.Mode == "locked_plan" {
				choice.Conflict = "The matrix selects a profile that conflicts with the component's fixed environment request."
			} else {
				choice.Environment = override
			}
		case "tool_version":
			choice.Tools = append(choice.Tools, *value.Tool)
		}
	}
	if request != nil {
		if choice.Browser == nil {
			choice.Conflict = "A browser selection requires a component browser execution configuration."
		} else {
			browser.Request = *request
		}
	}
	if os != nil && choice.Browser != nil {
		browser.Request.OS = *os
	}
	return choice
}

func testBrowserCapability(choice *testBrowser) (string, string) {
	if choice == nil {
		return "supported", ""
	}
	brand, engine := choice.Request.Brand, choice.Request.Engine
	if (engine == "chromium" && brand != "chromium" && brand != "google_chrome" && brand != "microsoft_edge") ||
		(engine == "firefox" && brand != "playwright_firefox" && brand != "mozilla_firefox") ||
		(engine == "webkit" && brand != "playwright_webkit" && brand != "safari") ||
		(choice.Protocol == "playwright" && (brand == "safari" || brand == "mozilla_firefox")) ||
		(choice.Protocol == "webdriver" && (brand == "playwright_firefox" || brand == "playwright_webkit")) {
		return "unsupported", "The requested browser brand, engine and protocol are incompatible."
	}
	if (brand == "safari" && (choice.Request.OS.Family != "macos" || choice.Location != "remote")) ||
		(choice.Location == "local" && choice.Request.OS.Family != "linux") {
		return "unsupported", "The requested browser requires a different operating system or remote execution mode."
	}
	if choice.Location == "remote" {
		return "unverified", "This remote browser configuration has no authorized, observed execution endpoint."
	}
	return "unverified", "The exact local browser build and framework combination has no Guest verification."
}

func testCapability(a, b string) string {
	if a == "unsupported" || b == "unsupported" {
		return "unsupported"
	}
	if a == "unverified" || b == "unverified" {
		return "unverified"
	}
	return "supported"
}

type previewEnvironment struct {
	Result EnvironmentResolutionResult
	Record environmentPlanRecord
}

func (s *Service) matrixComponent(ctx context.Context, tx pgx.Tx, actor Actor, project, revision string,
	target testTarget, spec testPlanSpec, component testComponent, values []testAxisValue,
	cache map[string]previewEnvironment, pinned *testComponentPlan) (testComponentPlan, *time.Time, error) {
	choice := chooseTestComponent(spec, component, values)
	out := testComponentPlan{Key: component.Key, Role: component.Role, Reasons: []string{}, Evidence: []string{}, ServiceBindings: []json.RawMessage{}}
	if choice.Conflict != "" {
		out.Capability, out.Reasons = "unsupported", []string{choice.Conflict}
		out.Resolution = environmentUnresolved("incompatible", "choose_candidate", choice.Conflict).Resolution
		return out, nil, nil
	}
	input := environmentResolveInput{Project: project, Revision: revision, Target: &target, Request: choice.Environment, Tools: choice.Tools,
		Context: EnvironmentContext{Scope: component.Scope, TaskKind: "e2e", Role: component.Role, TargetID: target.ID}}
	key, err := contentDigest(input)
	if err != nil {
		return out, nil, err
	}
	if pinned != nil {
		key = valueOrEmpty(pinned.PlanID)
	}
	resolved, ok := cache[key]
	if !ok && pinned != nil {
		fixed, err := readEnvironmentPlan(ctx, tx, actor, key)
		if err != nil {
			return out, nil, err
		}
		if fixed.ProjectID != project || fixed.RevisionID != revision || fixed.Context != input.Context || valueOrEmpty(pinned.Resolution.Selected) != key {
			return out, nil, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "A legacy component plan no longer belongs to this project, revision or context.")
		}
		resolved = previewEnvironment{Result: EnvironmentResolutionResult{Resolution: pinned.Resolution, Plan: &fixed.ResolvedEnvironmentPlan}, Record: fixed}
		cache[key] = resolved
	} else if !ok {
		resolved.Result, err = s.resolveEnvironment(ctx, tx, actor, input)
		if err != nil {
			var domain *Error
			if !errors.As(err, &domain) || domain.Status >= 500 {
				return out, nil, err
			}
			resolved.Result = environmentUnresolved("blocked", "provide_source", domain.Message)
		}
		if plan := resolved.Result.Plan; plan != nil {
			resolved.Record, err = readEnvironmentPlan(ctx, tx, actor, plan.ID)
			if err != nil {
				return out, nil, err
			}
		}
		cache[key] = resolved
	}
	out.Resolution = resolved.Result.Resolution
	out.Reasons = append(out.Reasons, out.Resolution.Reasons...)
	out.Capability = "unverified"
	if out.Resolution.Status == "incompatible" {
		out.Capability = "unsupported"
	}
	var expires *time.Time
	if plan := resolved.Result.Plan; plan != nil {
		out.Capability = plan.CapabilityStatus
		out.PlanID, out.RuntimeID, out.ProfileRevision, out.TemplateRevision = &plan.ID, &plan.RuntimeInstanceID, plan.ProfileRevisionID, &plan.TemplateRevisionID
		out.Resources, expires = resolved.Record.Constraints.Resources, plan.RevalidateAfter
		out.Evidence = append(out.Evidence, resolved.Record.ProbeID)
	}
	status, reason := testBrowserCapability(choice.Browser)
	if status == "unverified" {
		out.BrowserExecution, err = s.verifiedNativeBrowser(ctx, tx, actor, resolved, choice.Browser)
		if err != nil {
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "UNSUPPORTED_CAPABILITY" {
				return out, nil, err
			}
			reason = domain.Message
		}
		if out.BrowserExecution != nil {
			status, reason = "supported", ""
		}
	}
	out.Capability = testCapability(out.Capability, status)
	if reason != "" {
		out.Reasons = append(out.Reasons, reason)
	}
	if len(component.SecretBindings) > 0 || len(component.ServiceBindings) > 0 {
		out.Capability = testCapability(out.Capability, "unverified")
		out.Reasons = append(out.Reasons, "Service and secret bindings require an authorized execution channel.")
	}
	return out, expires, nil
}

func (s *Service) previewTestMatrix(ctx context.Context, cmd Command, a environmentArgs) (testPreview, error) {
	project, id := a.text("project_id"), a.text("test_plan_id")
	return mutate(ctx, s, cmd, "test_matrix_preview", a.businessFields(), func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (testPreview, error) {
		if err := activeTestProject(ctx, tx, actor, project); err != nil {
			return testPreview{}, err
		}
		plan, err := readTestPlan(ctx, tx, actor.TenantID, project, id, a.text("test_plan_revision_id"))
		if err != nil {
			return testPreview{}, err
		}
		if a.num("expected_version", -1) != plan.Version {
			return testPreview{}, StaleVersion()
		}
		if plan.State != "active" {
			return testPreview{}, conflicts("INVALID_STATE", "An archived test plan cannot create new previews.")
		}
		revision, err := readRevision(ctx, tx, actor.TenantID, project, a.text("project_revision_manifest_id"))
		if err != nil {
			return testPreview{}, err
		}
		return s.persistTestPreview(ctx, tx, actor, cmd, plan, revision)
	})
}

func (s *Service) persistTestPreview(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, plan testPlan, revision ProjectRevision) (testPreview, error) {
	out, err := s.planTestPreview(ctx, tx, actor, plan, revision, nil)
	if err != nil {
		return testPreview{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO test_matrix_previews(tenant_id,project_id,id,plan_id,plan_revision_id,project_revision_id,result)
		VALUES($1,$2,$3,$4,$5,$6,$7)`, actor.TenantID, out.ProjectID, out.ID, out.PlanID, out.PlanRevision, out.ProjectRevision, out); err != nil {
		return testPreview{}, err
	}
	if err := out.checkExpiry(); err != nil {
		return testPreview{}, err
	}
	return out, record(ctx, tx, cmd, &out.ProjectID, nil, "test_matrix_preview", out.ID, "saved")
}

func (s *Service) planTestPreview(ctx context.Context, tx pgx.Tx, actor Actor, plan testPlan, revision ProjectRevision, retry *testPreview) (testPreview, error) {
	var spec testPlanSpec
	if err := json.Unmarshal(plan.Spec, &spec); err != nil {
		return testPreview{}, err
	}
	components, err := orderTestComponents(spec.Components)
	if err != nil {
		return testPreview{}, err
	}
	axes, err := matrixAxes(spec.Matrix, components)
	if err != nil {
		return testPreview{}, err
	}
	combinations, excluded, rawCount, err := matrixCombinations(spec.Matrix, axes)
	if err != nil {
		return testPreview{}, err
	}
	quota, err := readMatrixQuota(ctx, tx, actor.TenantID)
	if err != nil {
		return testPreview{}, err
	}
	var pinned map[string]testCell
	if retry != nil {
		if err := retry.checkCoverage(spec); err != nil {
			return testPreview{}, err
		}
		pinned = make(map[string]testCell, len(retry.Cells))
		for _, cell := range retry.Cells {
			pinned[testSelectionsKey(cell.Selections)] = cell
		}
		combinations = slices.DeleteFunc(combinations, func(combo testCombination) bool {
			_, keep := pinned[testSelectionsKey(combo.Selections)]
			return !keep
		})
		excluded, rawCount = []testMatrixRule{}, len(combinations)
	}
	budget, err := matrixBudget(spec, len(combinations), quota, retry != nil)
	if err != nil {
		return testPreview{}, err
	}
	if err := s.validateTestPlan(ctx, tx, actor.TenantID, plan.ProjectID, spec); err != nil {
		return testPreview{}, err
	}
	now := time.Now().UTC()
	out := testPreview{ID: NewID("preview"), ProjectID: plan.ProjectID, PlanID: plan.ID, PlanRevision: plan.Revision, PlanVersion: plan.Version,
		ProjectRevision: revision.ID, Cells: make([]testCell, 0, len(combinations)), RawCount: rawCount, CellCount: len(combinations),
		Excluded: excluded, Budget: budget, CreatedAt: now, ExpiresAt: now.Add(testPreviewTTL), Resolver: testMatrixResolver}
	cache := make(map[string]previewEnvironment)
	templates, probes, fingerprints := []string{}, []string{}, []string{revision.ManifestDigest, plan.Digest}
	for _, combo := range combinations {
		targetID, version, err := matrixTarget(spec, combo.Values)
		if err != nil {
			return testPreview{}, err
		}
		target, err := fixedTestTarget(ctx, tx, actor.TenantID, plan.ProjectID, targetID, version)
		if err != nil {
			return testPreview{}, err
		}
		if err := validateTestTargetComponent(target, components); err != nil {
			return testPreview{}, err
		}
		cellID, err := contentDigest([]any{plan.ProjectID, plan.ID, combo.Selections, targetID})
		if err != nil {
			return testPreview{}, err
		}
		cell := testCell{ID: "cell-" + cellID, Selections: combo.Selections, Required: combo.Required,
			TargetID: target.ID, TargetVersion: target.Version, TargetDigest: target.Digest, Suite: spec.Suite,
			Capability: "unverified", Reasons: []string{"The Guest workspace materialization path has not been verified."},
			Components: make([]testComponentPlan, 0, len(components))}
		if target.Spec.Kind == "external_url" {
			cell.Reasons = append(cell.Reasons, "The target ownership, network policy and credential access have no verified execution route.")
		} else if len(components) > 1 {
			cell.Reasons = append(cell.Reasons, disabledTestRoute)
		} else {
			cell.Reasons = append(cell.Reasons, "The application component has no verified isolated service route.")
		}
		previous, locked := pinned[testSelectionsKey(combo.Selections)]
		for i, component := range components {
			var fixed *testComponentPlan
			if locked {
				fixed = &previous.Components[i]
			}
			resolved, expires, err := s.matrixComponent(ctx, tx, actor, plan.ProjectID, revision.ID, target, spec, component, combo.Values, cache, fixed)
			if err != nil {
				return testPreview{}, err
			}
			out.boundExpiry(expires)
			if component.Role == "test_runner" && cell.RunnerKey == "" {
				cell.RunnerKey, cell.RunnerPlan = component.Key, resolved.PlanID
				if component.Suite != nil {
					cell.Suite = *component.Suite
				}
			}
			cell.Capability = testCapability(cell.Capability, resolved.Capability)
			cell.Components = append(cell.Components, resolved)
			if resolved.TemplateRevision != nil {
				templates = append(templates, *resolved.TemplateRevision)
			}
			probes = append(probes, resolved.Evidence...)
		}
		if len(components) == 1 && cell.Components[0].Capability == "supported" && cell.Components[0].BrowserExecution != nil {
			selected := cell.Components[0]
			config := s.configuredRuntime(actor.TenantID, valueOrEmpty(selected.RuntimeID), valueOrEmpty(selected.TemplateRevision))
			route := selectNativeTestRoute(config, spec, target, components[0], combo.Values)
			if route != nil {
				err := verifyNativeCapture(ctx, tx, actor, spec, valueOrEmpty(selected.TemplateRevision))
				if err == nil {
					_, _, _, err = s.fixedNativeSuitePaths(ctx, tx, actor, plan.ProjectID, revision.ID, cell.Suite, components[0])
				}
				if err == nil {
					_, err = s.fixedNativeSuiteSettings(ctx, tx, actor, revision, components[0], cell, spec, target.Spec.HealthPath)
				}
				if err != nil {
					if reason, visible := domainTestReason(err); visible {
						cell.Reasons = append(cell.Reasons, reason)
					} else {
						return testPreview{}, err
					}
				} else {
					data, err := json.Marshal(route)
					if err != nil {
						return testPreview{}, err
					}
					raw := json.RawMessage(data)
					cell.Route, cell.Capability, cell.Reasons = &raw, "supported", []string{}
				}
			}
		}
		if len(components) == 1 {
			choice := chooseTestComponent(spec, components[0], combo.Values)
			if choice.Conflict == "" && choice.Browser != nil && choice.Browser.Location == "remote" {
				status, _ := testBrowserCapability(choice.Browser)
				if target.Spec.Kind != "external_url" {
					cell.Capability, cell.Route, cell.Reasons = "unsupported", nil, []string{disabledRemoteLoopback}
				} else if status != "unsupported" {
					expires, err := s.prepareRemoteTestRoute(ctx, tx, actor, &cell, revision.ID, target, spec, components[0], choice)
					if err != nil {
						return testPreview{}, err
					}
					out.boundExpiry(expires)
					if cell.Capability == "supported" {
						probes = append(probes, cell.Components[0].Evidence...)
					}
				}
			}
		}
		if cell.disabledTopology() {
			cell.Capability, cell.Route, cell.Reasons = "unsupported", nil, []string{disabledTestRoute}
		}
		fingerprints = append(fingerprints, target.Digest)
		if locked {
			if err := checkLegacyCell(previous, cell, plan.Revision, revision.ID); err != nil {
				return testPreview{}, err
			}
		}
		cellDigest, err := contentDigest([]any{plan.Revision, revision.ID, cell})
		if err != nil {
			return testPreview{}, err
		}
		cell.PlanID = "cell-plan-" + cellDigest
		if cell.Required {
			switch cell.Capability {
			case "supported":
				out.RequiredSupported++
			case "unsupported":
				out.RequiredUnsupported++
			default:
				out.RequiredUnverified++
			}
		}
		out.Cells = append(out.Cells, cell)
	}
	if err := s.verifyMatrixCapacity(ctx, tx, actor.TenantID, out, ""); err != nil {
		return testPreview{}, err
	}
	for _, component := range cache {
		if plan := component.Result.Plan; plan != nil {
			fingerprints = append(fingerprints, plan.DependencyFingerprint)
		}
	}
	if !out.ExpiresAt.After(time.Now()) {
		return testPreview{}, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "A component's environment evidence expired during preflight.")
	}
	for _, input := range []struct {
		values []string
		output *string
	}{{fingerprints, &out.Fingerprint}, {templates, &out.Catalog}, {probes, &out.Capabilities}} {
		slices.Sort(input.values)
		*input.output, err = contentDigest(slices.Compact(input.values))
		if err != nil {
			return testPreview{}, err
		}
	}
	if retry != nil {
		out.derivedFrom, out.originalRequired = retry.derivedFrom, retry.originalRequired
		out.Fingerprint = retry.Fingerprint
	}
	out.Hash, err = out.digest()
	if err != nil {
		return testPreview{}, err
	}
	return out, nil
}
