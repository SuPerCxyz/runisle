package platform

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

type environmentResolveInput struct {
	Choice              *vmChoice
	Project             string
	Revision            string
	Context             EnvironmentContext
	Request             EnvironmentRequest
	Template            string
	Analysis            string
	Workspace           *workspaceRecord
	Target              *testTarget
	Tools               []EnvironmentToolRequirement
	CPUCount            int
	MemoryMB            int
	BindLockedWorkspace bool
	TargetSession       string `json:",omitempty"`
}

type environmentRunConstraints struct {
	VMRequirements       *VMRequirements `json:",omitempty"`
	Spec                 string
	BindingPolicy        environmentBindingPolicy
	BindingVersion       int
	Resources            map[string]int
	WorkingDirectory     string
	PackageInstallPolicy string
	TargetVersion        int
	TargetDigest         string
	TargetSession        string `json:",omitempty"`
	TargetProof          string `json:",omitempty"`
	SourcePlanID         string `json:",omitempty"`
	FactoryChoice        bool   `json:",omitempty"`
	E2BBuildDefaults     bool   `json:",omitempty"`
}

type environmentPlanRecord struct {
	ResolvedEnvironmentPlan
	ImageVersion    int
	ProbeID         string
	RuntimeIdentity string
	BuildRef        string
	Marker          string
	WorkspaceID     *string
	BindingVersion  *int
	Constraints     environmentRunConstraints
}

func readEnvironmentPlan(ctx context.Context, query queryRow, actor Actor, id string) (environmentPlanRecord, error) {
	var plan environmentPlanRecord
	err := query.QueryRow(ctx, `SELECT e.result,e.image_version,e.probe_id,e.runtime_identity,e.build_ref,e.marker_sha256,
		e.workspace_id,e.binding_version,e.constraints FROM resolved_environment_plans e
		JOIN projects p ON (p.tenant_id,p.id)=(e.tenant_id,e.project_id)
		LEFT JOIN workspaces w ON (w.tenant_id,w.id)=(e.tenant_id,e.workspace_id)
		WHERE e.tenant_id=$1 AND e.id=$4 AND p.state<>'deleted' AND `+readProjectPermission+` AND `+readPrivateWorkspace+` AND `+vmPlanAccess("$2", "$3"),
		actor.TenantID, actor.UserID, actor.Role, id).Scan(&plan.ResolvedEnvironmentPlan, &plan.ImageVersion, &plan.ProbeID,
		&plan.RuntimeIdentity, &plan.BuildRef, &plan.Marker, &plan.WorkspaceID, &plan.BindingVersion, &plan.Constraints)
	return plan, visibleError(err)
}

func (s *Service) resolveEnvironmentRequest(ctx context.Context, cmd Command, a environmentArgs) (EnvironmentResolutionResult, error) {
	intent, err := environmentDecode[EnvironmentContext](a, "environment_context")
	if err != nil {
		return EnvironmentResolutionResult{}, err
	}
	request, err := environmentDecode[EnvironmentRequest](a, "environment_request")
	if err != nil {
		return EnvironmentResolutionResult{}, err
	}
	input := environmentResolveInput{Project: a.text("project_id"), Revision: a.text("project_revision_manifest_id"),
		Context: intent, Request: request, Template: a.text("template_id"), Analysis: a.text("analysis_id")}
	return mutate(ctx, s, cmd, "environment.resolve", a.businessFields(), func(tx pgx.Tx, actor Actor) error {
		if err := sessionWriter(tx, actor); err != nil {
			return err
		}
		if intent.TargetID != "" {
			return lockProjectRead(ctx, tx, actor, input.Project)
		}
		return readEnvironmentProject(ctx, tx, actor, input.Project)
	}, func(tx pgx.Tx, actor Actor) (EnvironmentResolutionResult, error) {
		if version := a.int("expected_version"); version != nil {
			var current int
			if err := tx.QueryRow(ctx, `SELECT version FROM projects WHERE tenant_id=$1 AND id=$2 FOR SHARE`,
				actor.TenantID, input.Project).Scan(&current); err != nil {
				return EnvironmentResolutionResult{}, err
			}
			if current != *version {
				return EnvironmentResolutionResult{}, StaleVersion()
			}
		}
		var result EnvironmentResolutionResult
		var err error
		if intent.TargetID != "" {
			result, err = s.diagnoseBrowserEnvironment(ctx, tx, actor, input)
		} else {
			result, err = s.resolveEnvironment(ctx, tx, actor, input)
		}
		if err != nil {
			return result, err
		}
		return result, record(ctx, tx, cmd, &input.Project, nil, "environment.resolve", valueOrEmpty(result.Resolution.Selected), result.Resolution.Status)
	})
}

func (s *Service) resolveEnvironment(ctx context.Context, tx pgx.Tx, actor Actor, input environmentResolveInput) (EnvironmentResolutionResult, error) {
	if input.Context.TargetID != "" && (input.Target == nil || input.Context.TargetID != input.Target.ID ||
		input.Target.ProjectID != input.Project || input.Target.State != "active") {
		return environmentUnresolved("blocked", "provide_source", "An authorized TestTarget is required."), nil
	}
	var ws *workspaceRecord
	if input.Analysis != "" {
		var archived environmentAnalysis
		var wsID *string
		var generation *int
		if err := tx.QueryRow(ctx, `SELECT result,workspace_id,workspace_generation FROM environment_analyses
			WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, actor.TenantID, input.Project, input.Analysis).
			Scan(&archived, &wsID, &generation); err != nil {
			return EnvironmentResolutionResult{}, visibleError(err)
		}
		if archived.RevisionID != input.Revision || archived.Context != input.Context {
			return environmentUnresolved("needs_revalidation", "revalidate", "Analysis belongs to another source or task context."), nil
		}
		if wsID != nil {
			current, err := readWorkspace(ctx, tx, actor, *wsID, true)
			if err != nil {
				return EnvironmentResolutionResult{}, err
			}
			if generation == nil || current.CurrentGeneration != *generation {
				return environmentUnresolved("needs_revalidation", "revalidate", "The analyzed workspace generation has changed."), nil
			}
			ws = &current
		}
	}
	if input.Workspace != nil {
		ws = input.Workspace
	}
	analysis, err := s.computeEnvironmentAnalysis(ctx, tx, actor, input.Project, input.Revision, input.Context, ws)
	if err != nil {
		return EnvironmentResolutionResult{}, err
	}
	if input.Request.Mode == "locked_plan" {
		plan, err := readEnvironmentPlan(ctx, tx, actor, input.Request.PlanID)
		if err != nil {
			return EnvironmentResolutionResult{}, err
		}
		if plan.ProjectID != input.Project || plan.Context != input.Context || plan.Constraints.TargetSession != input.TargetSession {
			return environmentUnresolved("blocked", "provide_source", "The locked plan does not match this project or task."), nil
		}
		if plan.RevisionID != input.Revision || plan.DependencyFingerprint != analysis.Fingerprint ||
			ws != nil && ((plan.WorkspaceID == nil && !input.BindLockedWorkspace) ||
				plan.WorkspaceID != nil && (ws.ID != *plan.WorkspaceID || plan.Generation == nil || *plan.Generation != ws.CurrentGeneration)) {
			return environmentUnresolved("needs_revalidation", "revalidate", "The fixed source or dependency fingerprint changed."), nil
		}
		if _, err := s.validateEnvironmentPlan(ctx, tx, actor, plan, true, input.Target); err != nil {
			var domain *Error
			if errors.As(err, &domain) {
				return environmentUnresolved("needs_revalidation", "revalidate", domain.Message), nil
			}
			return EnvironmentResolutionResult{}, err
		}
		for _, req := range input.Tools {
			if req.Required && !slices.ContainsFunc(plan.Tools, func(tool selectedEnvironmentTool) bool {
				match, known := matchEnvironmentVersion(tool.Version, req.VersionConstraint)
				return known && match && tool.Name == req.Name
			}) {
				return environmentUnresolved("incompatible", "choose_candidate", "The locked plan does not satisfy a matrix tool requirement."), nil
			}
		}
		if plan.Origin == "locked_plan" && (ws == nil || plan.WorkspaceID != nil) {
			return resolvedEnvironmentResult(plan.ResolvedEnvironmentPlan, "Reused the immutable plan."), nil
		}
		detail := "Locked the authorized immutable plan."
		if ws != nil {
			detail = "Pinned the immutable plan to the selected workspace."
		}
		return deriveLockedEnvironmentPlan(ctx, tx, actor, plan, ws, detail)
	}
	if len(analysis.Uncertainty) > 0 {
		result := environmentUnresolved("needs_revalidation", "revalidate", "Static source requirements need review.")
		result.Resolution.Reasons = analysis.Uncertainty
		return result, nil
	}
	profile, binding, origin, unresolved, err := selectEnvironmentProfile(ctx, tx, actor, input)
	if err != nil || unresolved != nil {
		if unresolved != nil {
			return *unresolved, err
		}
		return EnvironmentResolutionResult{}, err
	}
	if input.TargetSession != "" && (binding == nil || input.Target == nil || valueOrEmpty(binding.TargetID) != input.Context.TargetID ||
		binding.Scope != input.Context.Scope || ws == nil || valueOrEmpty(ws.PrivateOwner) != actor.UserID || input.Request.Mode != "auto" && input.Request.Mode != "") {
		return environmentUnresolved("blocked", "select_profile", "Choose an exact target and source binding for a private runner workspace."), nil
	}
	var spec environmentProfileSpec
	constraints := environmentRunConstraints{FactoryChoice: input.Choice != nil, Resources: map[string]int{"vcpu": 1, "memory_mb": 512}}
	if input.Choice != nil && input.Choice.intent.VMRequirements != (VMRequirements{}) {
		constraints.VMRequirements = &input.Choice.intent.VMRequirements
	}
	if profile == nil && input.Target == nil {
		if input.CPUCount > 0 {
			constraints.Resources["vcpu"] = input.CPUCount
		}
		if input.MemoryMB > 0 {
			constraints.Resources["memory_mb"] = input.MemoryMB
		}
	}
	if input.Target != nil {
		constraints.TargetVersion, constraints.TargetDigest = input.Target.Version, input.Target.Digest
	}
	if profile != nil {
		if err := json.Unmarshal(profile.Spec, &spec); err != nil {
			return EnvironmentResolutionResult{}, err
		}
		constraints.Spec, constraints.Resources = profile.Digest, spec.Resources
		constraints.WorkingDirectory, constraints.PackageInstallPolicy = "/workspace", spec.PackageInstallPolicy
		if spec.Selection.Mode == "pinned_template" {
			input.Template = spec.Selection.Template
		}
	}
	if binding != nil {
		constraints.BindingPolicy, constraints.BindingVersion = binding.Policy, binding.Version
		if binding.Policy.RevalidateOnDependencyChange && binding.fingerprint != nil {
			bindingContext := EnvironmentContext{Scope: binding.Scope, TaskKind: binding.TaskKind, Role: binding.Role, TargetID: valueOrEmpty(binding.TargetID)}
			inputs := analysis
			if bindingContext != input.Context {
				inputs, err = s.computeEnvironmentAnalysis(ctx, tx, actor, input.Project, input.Revision, bindingContext, ws)
				if err != nil {
					return EnvironmentResolutionResult{}, err
				}
			}
			if *binding.fingerprint != inputs.Fingerprint {
				return environmentUnresolved("needs_revalidation", "revalidate", "The dependency fingerprint has changed since the binding was saved."), nil
			}
		}
	}
	if spec.WorkingDirectory != "" && spec.WorkingDirectory != "." {
		return environmentUnresolved("blocked", "configure_provider", "Verified Guest materialization is required for a profile subdirectory."), nil
	}
	if len(spec.Browser) > 0 || len(spec.Secrets) > 0 || spec.Network != "" || spec.Resources["disk_size_mb"] != 0 ||
		profile != nil && spec.PackageInstallPolicy != "allow_declared" {
		return environmentUnresolved("blocked", "configure_provider", "This runtime path cannot enforce one or more requested browser, secret, network, disk or package installation policies."), nil
	}
	requirements := append(slices.Clone(analysis.Requirements), spec.Requirements...)
	history := environmentHistorySelection{Origin: origin, Fingerprint: analysis.Fingerprint, Profile: profile, Binding: binding, Workspace: ws}
	selection, unresolved, err := s.selectRuntimeImage(ctx, tx, actor, input, spec, append(requirements, input.Tools...), history, constraints.Resources)
	if err != nil || unresolved != nil {
		if unresolved != nil {
			return *unresolved, err
		}
		return EnvironmentResolutionResult{}, err
	}
	config, image, caps, tools := selection.Config, selection.Image, selection.Capabilities, selection.Tools
	if input.TargetSession != "" {
		constraints.TargetSession, constraints.TargetProof = input.TargetSession, selection.TargetProof
	}
	if config.Provider.Kind() == runtime.E2BKind {
		constraints.Resources = map[string]int{"vcpu": selection.Compute.CPUCount, "memory_mb": selection.Compute.MemoryMB}
		constraints.E2BBuildDefaults = true
	}
	if profile == nil && input.Target != nil && input.Target.Spec.Kind == "sandbox_service" && input.Context.Role == "test_runner" &&
		config.NativePlaywrightPolicy != "" && input.Target.Spec.NetworkPolicy == config.NativePlaywrightPolicy {
		constraints.Resources["memory_mb"] = 1024
	}
	explanation := "Selected the pinned runtime build using current Guest evidence."
	imageEvidence := "Guest matched the pinned image and reported its platform."
	if selection.HistoryMatched {
		explanation = "Reused the most recently verified environment for this task, scope and dependency fingerprint."
		imageEvidence = "Current Guest evidence confirms the image and tools from the most recent compatible environment history."
	}
	if selection.Replica {
		explanation += " Selected an available Native Host with the same verified build."
		imageEvidence += " This Host accepted the placement check for an equivalent build. Capacity is checked again when starting."
	}
	plan := ResolvedEnvironmentPlan{ID: NewID("env-plan"), ProjectID: input.Project, RevisionID: input.Revision, Context: input.Context,
		TemplateRevisionID: image.Revision, RuntimeInstanceID: config.InstanceID, ProviderKind: config.Provider.Kind(),
		Artifact: image.RevisionData.Artifact, Tools: tools, DependencyFingerprint: analysis.Fingerprint, Observations: caps,
		CapabilityStatus: "supported", CreatedAt: time.Now().UTC(), RevalidateAfter: image.ExpiresAt, Origin: origin,
		Evidence: []environmentEvidence{{SourceType: "image_probe", Summary: imageEvidence,
			ArtifactID: *image.ProbeID, ObservedAt: image.ObservedAt}}}
	var workspaceID *string
	var bindingVersion *int
	if ws != nil {
		workspaceID, plan.Generation = &ws.ID, &ws.CurrentGeneration
	}
	if profile != nil {
		plan.ProfileID, plan.ProfileRevisionID = &profile.ID, &profile.RevisionID
	}
	if binding != nil {
		plan.BindingID, bindingVersion = &binding.ID, &binding.Version
		plan.Evidence = append(plan.Evidence, environmentEvidence{SourceType: "binding", Summary: "Selected the most specific authorized project binding."})
	}
	plan.Evidence = append(plan.Evidence, analysis.Evidence[:min(len(analysis.Evidence), 100-len(plan.Evidence))]...)
	stored := environmentPlanRecord{ResolvedEnvironmentPlan: plan, ImageVersion: image.Version, ProbeID: *image.ProbeID,
		RuntimeIdentity: config.Provider.Fingerprint(), BuildRef: config.BuildRef, Marker: config.BuildMarkerSHA256,
		WorkspaceID: workspaceID, BindingVersion: bindingVersion, Constraints: constraints}
	if err := insertResolvedEnvironmentPlan(ctx, tx, actor, &stored); err != nil {
		return EnvironmentResolutionResult{}, err
	}
	return resolvedEnvironmentResult(stored.ResolvedEnvironmentPlan, explanation), nil
}

type selectedRuntimeImage struct {
	Config         RuntimeBinding
	Image          environmentImageRecord
	Capabilities   []environmentObservation
	Tools          []selectedEnvironmentTool
	Compute        environmentCompute
	HistoryMatched bool
	Replica        bool
	TargetProof    string
}

func (s *Service) selectRuntimeImage(ctx context.Context, query pgx.Tx, actor Actor, input environmentResolveInput,
	spec environmentProfileSpec, requirements []EnvironmentToolRequirement, history environmentHistorySelection, resources map[string]int) (selectedRuntimeImage, *EnvironmentResolutionResult, error) {
	bindings := s.tenantRuntimes(actor.TenantID)
	if input.Choice != nil || strings.HasPrefix(input.Template, "vmimg_") {
		if input.Choice != nil && (input.CPUCount != 0 && input.CPUCount != resources["vcpu"] || input.MemoryMB != 0 && input.MemoryMB != resources["memory_mb"]) {
			u := environmentUnresolved("incompatible", "select_profile", "Project resource constraints differ from the request.")
			return selectedRuntimeImage{}, &u, nil
		}
		var err error
		bindings, err = s.vmCandidates(ctx, query, actor, input)
		if err != nil {
			return selectedRuntimeImage{}, nil, err
		}
	}
	if len(bindings) == 0 {
		result := environmentUnresolved("blocked", "configure_provider", "No runtime is configured for this tenant.")
		return selectedRuntimeImage{}, &result, nil
	}
	slices.SortFunc(bindings, func(a, b RuntimeBinding) int { return strings.Compare(a.TemplateRevisionID, b.TemplateRevisionID) })
	var selected []selectedRuntimeImage
	var unresolved *EnvironmentResolutionResult
	for _, config := range bindings {
		if input.Template != "" && input.Template != config.TemplateRevisionID ||
			len(spec.Runtimes) > 0 && !slices.Contains(spec.Runtimes, config.InstanceID) {
			continue
		}
		candidate, reason, err := checkRuntimeImage(ctx, query, actor, config, spec, requirements, input.CPUCount, input.MemoryMB)
		if err != nil {
			return selectedRuntimeImage{}, nil, err
		}
		if reason == nil && input.Choice != nil {
			if err = admitNativePlacementWithDisk(ctx, query, config, resources["vcpu"], resources["memory_mb"], resourceDiskMB(resources), true); err != nil {
				var unavailable *Error
				if !errors.As(err, &unavailable) {
					return selectedRuntimeImage{}, nil, err
				}
				denied := environmentUnresolved("blocked", "choose_candidate", unavailable.Message)
				reason = &denied
			}
		}
		if reason == nil && input.TargetSession != "" {
			var until time.Time
			if input.Target != nil && targetSessionImage(config, candidate.Image) {
				candidate.TargetProof, until, err = s.sessionTargetProof(ctx, query, actor.TenantID, *input.Target, config)
				if err != nil {
					return selectedRuntimeImage{}, nil, err
				}
			}
			if candidate.TargetProof == "" {
				denied := environmentUnresolved("blocked", "configure_provider", "Select an approved isolated workspace runtime for this target. Test execution requires a separate preview.")
				reason = &denied
			} else if !until.IsZero() && candidate.Image.ExpiresAt != nil && until.Before(*candidate.Image.ExpiresAt) {
				candidate.Image.ExpiresAt = &until
			}
		}
		if reason == nil {
			selected = append(selected, candidate)
		} else if unresolved == nil || unresolved.Resolution.Status == "incompatible" && reason.Resolution.Status == "needs_revalidation" {
			unresolved = reason
		}
	}
	if input.Choice != nil && len(selected) > 0 {
		return input.Choice.rank(ctx, query, actor, selected)
	}
	switch len(selected) {
	case 0:
		if unresolved == nil {
			result := environmentUnresolved("incompatible", "choose_candidate", "No configured runtime matches the selected template or the profile's allowed instances.")
			unresolved = &result
		}
		return selectedRuntimeImage{}, unresolved, nil
	case 1:
		return selected[0], nil, nil
	default:
		preferred := -1
		if input.Template == "" && (history.Origin == "automatic" || history.Origin == "binding") {
			index, err := preferredHistoryImage(ctx, query, actor, input, history, selected)
			if err != nil {
				return selectedRuntimeImage{}, nil, err
			}
			preferred = index
			if index >= 0 {
				selected[index].HistoryMatched = true
			}
		}
		if input.Template == "" {
			copy, err := placeVerifiedCopies(ctx, query, selected, preferred, resources)
			if err != nil {
				return selectedRuntimeImage{}, nil, err
			}
			if copy != nil {
				copy.Replica = true
				return *copy, nil, nil
			}
		}
		if preferred >= 0 {
			return selected[preferred], nil, nil
		}
		result := environmentUnresolved("needs_selection", "choose_candidate", "Several verified builds satisfy the current constraints.")
		for _, candidate := range selected {
			result.Resolution.Candidates = append(result.Resolution.Candidates, candidate.Image.Revision)
		}
		return selectedRuntimeImage{}, &result, nil
	}
}

func checkRuntimeImage(ctx context.Context, query sessionQuery, actor Actor, config RuntimeBinding, spec environmentProfileSpec,
	requirements []EnvironmentToolRequirement, cpus, memory int) (selectedRuntimeImage, *EnvironmentResolutionResult, error) {
	result := selectedRuntimeImage{Config: config}
	unresolved := func(status, action, reason string) *EnvironmentResolutionResult {
		value := environmentUnresolved(status, action, reason)
		return &value
	}
	image, err := readEnvironmentImage(ctx, query, actor, "", config.TemplateRevisionID)
	if sessionNotFound(err) {
		return result, unresolved("needs_revalidation", "revalidate", "The runtime's pinned image has no registered artifact and Guest evidence."), nil
	}
	if err != nil {
		return result, nil, err
	}
	if image.Status != "enabled" {
		return result, unresolved("blocked", "choose_candidate", "The image is not enabled for new execution."), nil
	}
	if image.RevisionData.VerificationState != "verified" || !runtimeImageMatches(&config, image) {
		failure := unresolved("needs_revalidation", "revalidate", "The configured build has no current verified Guest image probe.")
		failure.Resolution.Candidates = []string{image.Revision}
		return result, failure, nil
	}
	if !environmentPlatformMatches(spec.Platform, image.RevisionData.Platform) {
		return result, unresolved("incompatible", "choose_candidate", "The observed Guest platform does not satisfy the requested platform."), nil
	}
	if config.Provider.Kind() == runtime.E2BKind {
		result.Compute = image.e2bDefaultCompute()
		if !result.Compute.known() {
			failure := unresolved("needs_revalidation", "revalidate", "The E2B build's default CPU and memory have not been verified.")
			failure.Resolution.Candidates = []string{image.Revision}
			return result, failure, nil
		}
		if !result.Compute.satisfies(cpus, memory) || !result.Compute.satisfies(spec.Resources["vcpu"], spec.Resources["memory_mb"]) {
			return result, unresolved("incompatible", "choose_candidate", "The E2B build's verified CPU and memory differ from the requested resources."), nil
		}
	}
	capabilities := environmentProbeObservations(image)
	missing := []string{}
	for _, required := range spec.Capabilities {
		if !slices.ContainsFunc(capabilities, func(cap environmentObservation) bool { return cap.Name == required }) {
			missing = append(missing, required)
		}
	}
	if len(missing) > 0 {
		failure := unresolved("needs_revalidation", "revalidate", "Some required capabilities lack a trusted probe.")
		failure.Resolution.Missing = missing
		return result, failure, nil
	}
	tools, reason, uncertain := selectEnvironmentTools(image.RevisionData.MeasuredTools, requirements)
	if reason != "" {
		status := "incompatible"
		if uncertain {
			status = "needs_revalidation"
		}
		return result, unresolved(status, "revalidate", reason), nil
	}
	if !verifiedToolCombination(image, tools) {
		failure := unresolved("needs_revalidation", "revalidate", "Installed tools do not have a joint probe for these exact versions and paths. Verify this build or select a tested profile.")
		failure.Resolution.Candidates = []string{image.Revision}
		failure.Resolution.Evidence = []environmentEvidence{{SourceType: "image_probe", ArtifactID: *image.ProbeID, ObservedAt: image.ObservedAt, Summary: "The tool inventory does not certify this combination."}}
		return result, failure, nil
	}
	result.Image, result.Capabilities, result.Tools = image, capabilities, tools
	return result, nil, nil
}

func insertResolvedEnvironmentPlan(ctx context.Context, tx pgx.Tx, actor Actor, record *environmentPlanRecord) error {
	plan := &record.ResolvedEnvironmentPlan
	digest, err := contentDigest([]any{plan, record.Constraints, record.RuntimeIdentity, record.BuildRef, record.Marker, record.ImageVersion, record.ProbeID})
	if err != nil {
		return err
	}
	plan.Digest = digest
	tag, err := tx.Exec(ctx, `INSERT INTO resolved_environment_plans(tenant_id,project_id,id,revision_id,workspace_id,profile_id,profile_revision_id,
		template_revision_id,binding_id,binding_version,image_version,probe_id,runtime_identity,build_ref,marker_sha256,constraints,result)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17
        WHERE $18::timestamptz>clock_timestamp() AND EXISTS(SELECT 1`+imageJoins+`
         WHERE i.tenant_id=$1 AND i.template_revision_id=$8 AND i.version=$11 AND i.status='enabled'
          AND i.provider_identity=$13 AND i.build_ref=$14 AND i.marker_sha256=$15
          AND p.id=$12 AND p.outcome='verified' AND p.expires_at>clock_timestamp())`, actor.TenantID, plan.ProjectID, plan.ID, plan.RevisionID,
		record.WorkspaceID, plan.ProfileID, plan.ProfileRevisionID, plan.TemplateRevisionID, plan.BindingID, record.BindingVersion, record.ImageVersion, record.ProbeID,
		record.RuntimeIdentity, record.BuildRef, record.Marker, record.Constraints, plan, plan.RevalidateAfter)
	if err == nil && tag.RowsAffected() != 1 {
		return conflicts("PLAN_STALE", "The selected runtime evidence expired or changed while placing the environment.")
	}
	return err
}

func deriveLockedEnvironmentPlan(ctx context.Context, tx pgx.Tx, actor Actor, plan environmentPlanRecord,
	workspace *workspaceRecord, explanation string) (EnvironmentResolutionResult, error) {
	plan.Constraints.SourcePlanID = plan.ID
	plan.ID, plan.CreatedAt, plan.Digest, plan.Origin = NewID("env-plan"), time.Now().UTC(), "", "locked_plan"
	if workspace != nil {
		plan.WorkspaceID, plan.Generation = &workspace.ID, &workspace.CurrentGeneration
	}
	if err := insertResolvedEnvironmentPlan(ctx, tx, actor, &plan); err != nil {
		return EnvironmentResolutionResult{}, err
	}
	return resolvedEnvironmentResult(plan.ResolvedEnvironmentPlan, explanation), nil
}

func resolvedEnvironmentResult(plan ResolvedEnvironmentPlan, explanation string) EnvironmentResolutionResult {
	return EnvironmentResolutionResult{Plan: &plan, Resolution: EnvironmentResolution{Status: "resolved", Selected: &plan.ID,
		Candidates: []string{plan.TemplateRevisionID}, Reasons: []string{explanation}, Action: "none", Missing: []string{}, Evidence: plan.Evidence}}
}

func selectEnvironmentProfile(ctx context.Context, query sessionQuery, actor Actor, input environmentResolveInput) (
	*environmentProfile, *environmentBinding, string, *EnvironmentResolutionResult, error) {
	if input.Template != "" {
		return nil, nil, "legacy_template_override", nil, nil
	}
	if input.Request.Mode == "profile" {
		profile, err := readEnvironmentProfile(ctx, query, actor, input.Request.ProfileID, input.Request.ProfileRevisionID, " FOR SHARE OF p")
		if err != nil {
			return nil, nil, "", nil, err
		}
		if profile.State != "active" {
			result := environmentUnresolved("blocked", "select_profile", "The requested profile is archived.")
			return nil, nil, "", &result, nil
		}
		return &profile, nil, "profile", nil, nil
	}
	rows, err := query.Query(ctx, `SELECT `+environmentBindingFields+`,p.state='active' FROM project_environment_bindings b
		JOIN environment_profiles p ON (p.tenant_id,p.id)=(b.tenant_id,b.profile_id)
		WHERE b.tenant_id=$1 AND b.project_id=$2 AND b.task_kind=$3 AND b.role=$4 AND
		b.state='active' AND (b.target_id='' OR b.target_id=$5)`, actor.TenantID, input.Project,
		input.Context.TaskKind, input.Context.Role, input.Context.TargetID)
	if err != nil {
		return nil, nil, "", nil, err
	}
	defer rows.Close()
	var selected []environmentBinding
	score := -1
	archived := false
	for rows.Next() {
		var active bool
		binding, err := scanEnvironmentBinding(rows, &active)
		if err != nil {
			return nil, nil, "", nil, err
		}
		rank := environmentBindingRank(binding, input.Context)
		if rank < 0 {
			continue
		}
		if !active {
			archived = true
			continue
		}
		if rank < score {
			continue
		}
		if rank > score {
			score, selected = rank, selected[:0]
		}
		selected = append(selected, binding)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, "", nil, err
	}
	rows.Close()
	if len(selected) > 1 {
		result := environmentUnresolved("needs_selection", "select_profile", "Several active profiles match this task and scope equally.")
		return nil, nil, "", &result, nil
	}
	if len(selected) == 0 {
		if archived {
			result := environmentUnresolved("blocked", "select_profile", "The matching project bindings use archived profiles.")
			return nil, nil, "", &result, nil
		}
		return nil, nil, "automatic", nil, nil
	}
	binding := selected[0]
	revision := binding.ProfileRevisionID
	if binding.Policy.Selection == "follow_latest_compatible" {
		revision = ""
	}
	profile, err := readEnvironmentProfile(ctx, query, actor, binding.ProfileID, revision, " FOR SHARE OF p")
	if err == nil && profile.State != "active" {
		result := environmentUnresolved("blocked", "select_profile", "The selected profile has been archived.")
		return nil, nil, "", &result, nil
	}
	return &profile, &binding, "binding", nil, err
}

func runtimeImageMatches(config *RuntimeBinding, image environmentImageRecord) bool {
	return config != nil && config.InstanceID == valueOrEmpty(image.Runtime) && config.BuildRef == valueOrEmpty(image.BuildRef) &&
		config.BuildMarkerSHA256 == valueOrEmpty(image.Marker) && config.Provider.Fingerprint() == valueOrEmpty(image.Identity)
}

func environmentPlatformMatches(expected, actual EnvironmentPlatform) bool {
	return (expected.OS == "" || strings.EqualFold(expected.OS, actual.OS)) &&
		(expected.Architecture == "" || expected.Architecture == actual.Architecture) &&
		(expected.Distribution == "" || strings.EqualFold(expected.Distribution, actual.Distribution)) &&
		(expected.DistributionVersion == "" || expected.DistributionVersion == actual.DistributionVersion) &&
		(expected.Libc == "" || strings.EqualFold(expected.Libc, actual.Libc))
}

func environmentProbeObservations(image environmentImageRecord) []environmentObservation {
	items := make([]environmentObservation, 0, 3)
	for _, capability := range []string{"guest_readiness", "process_exec", "pinned_build"} {
		items = append(items, environmentObservation{Name: capability, Status: "supported", Reason: "Observed during the Guest image probe.",
			Evidence: []string{*image.ProbeID}, ObservedAt: image.ObservedAt, ExpiresAt: image.ExpiresAt})
	}
	return items
}

func (s *Service) validateExecutablePlan(ctx context.Context, query sessionQuery, actor Actor, plan environmentPlanRecord, rebuild bool) (environmentImageRecord, error) {
	if err := s.ensureVMBinding(ctx, query, actor.TenantID, plan.TemplateRevisionID); err != nil {
		return environmentImageRecord{}, err
	}
	var target *testTarget
	config := s.configuredRuntime(actor.TenantID, plan.RuntimeInstanceID, plan.TemplateRevisionID)
	if plan.Context.TargetID != "" && config != nil {
		statement := "SELECT " + testTargetFields + testTargetRevisions + " WHERE t.tenant_id=$1 AND t.project_id=$2 AND t.id=$3"
		if plan.Constraints.TargetSession != "" {
			statement += " FOR SHARE OF t"
		}
		value, err := scanTestTarget(query.QueryRow(ctx, statement, actor.TenantID, plan.ProjectID, plan.Context.TargetID))
		if err != nil {
			return environmentImageRecord{}, err
		}
		if plan.Constraints.TargetSession != "" {
			target = &value
		} else if value.Spec.Kind == "sandbox_service" && config.NativePlaywrightPolicy != "" && value.Spec.NetworkPolicy == config.NativePlaywrightPolicy ||
			s.authorizedRemoteTarget(actor.TenantID, value) {
			target = &value
		}
	}
	return s.validateEnvironmentPlan(ctx, query, actor, plan, rebuild, target)
}

func (s *Service) validateEnvironmentPlan(ctx context.Context, query sessionQuery, actor Actor, plan environmentPlanRecord, rebuild bool, target *testTarget) (environmentImageRecord, error) {
	invalid := func(msg string) (environmentImageRecord, error) {
		return environmentImageRecord{}, conflicts("PLAN_STALE", msg)
	}
	if plan.RevalidateAfter == nil || !plan.RevalidateAfter.After(time.Now()) ||
		plan.Context.TargetID != "" && (target == nil || target.ID != plan.Context.TargetID || target.ProjectID != plan.ProjectID ||
			target.Version != plan.Constraints.TargetVersion || target.Digest != plan.Constraints.TargetDigest || target.State != "active") {
		return invalid("The plan's runtime evidence expired or the target authorization must be revalidated.")
	}
	config := s.configuredRuntime(actor.TenantID, plan.RuntimeInstanceID, plan.TemplateRevisionID)
	if config == nil || config.Provider.Kind() != plan.ProviderKind || config.Provider.Fingerprint() != plan.RuntimeIdentity {
		return invalid("The authorized runtime instance has changed.")
	}
	var state string
	var current *string
	if err := query.QueryRow(ctx, `SELECT state,current_revision_id FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, plan.ProjectID).Scan(&state, &current); err != nil {
		return environmentImageRecord{}, err
	}
	if plan.Constraints.FactoryChoice {
		var active bool
		if err := query.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM vm_image_revisions WHERE tenant_id=$1 AND id=$2 AND current_release AND state='published')`, actor.TenantID, plan.TemplateRevisionID).Scan(&active); err != nil {
			return environmentImageRecord{}, err
		}
		if !active {
			return invalid("The current image release has changed.")
		}
	}
	if plan.Constraints.FactoryChoice && valueOrEmpty(current) != plan.RevisionID {
		return invalid("The project revision has changed.")
	}
	if state != "active" {
		return invalid("The project is no longer active.")
	}
	if plan.ProfileID != nil {
		profile, err := readEnvironmentProfile(ctx, query, actor, *plan.ProfileID, valueOrEmpty(plan.ProfileRevisionID), "")
		if err != nil {
			return environmentImageRecord{}, err
		}
		if profile.State != "active" || profile.Digest != plan.Constraints.Spec {
			return invalid("The profile is no longer authorized or its content does not match the plan.")
		}
	}
	if plan.BindingID != nil {
		binding, err := scanEnvironmentBinding(query.QueryRow(ctx, `SELECT `+environmentBindingFields+
			` FROM project_environment_bindings b WHERE b.tenant_id=$1 AND b.project_id=$2 AND b.id=$3`,
			actor.TenantID, plan.ProjectID, *plan.BindingID))
		if err != nil {
			return environmentImageRecord{}, err
		}
		if binding.State != "active" || plan.BindingVersion == nil || *plan.BindingVersion != binding.Version {
			return invalid("The selected environment binding has changed.")
		}
		if binding.Policy.Selection == "follow_latest_compatible" {
			profile, err := readEnvironmentProfile(ctx, query, actor, binding.ProfileID, "", "")
			if err != nil {
				return environmentImageRecord{}, err
			}
			if profile.RevisionID != valueOrEmpty(plan.ProfileRevisionID) {
				return invalid("The bound profile has a new revision.")
			}
		}
	}
	image, err := readEnvironmentImage(ctx, query, actor, "", plan.TemplateRevisionID)
	if sessionNotFound(err) && strings.HasPrefix(plan.TemplateRevisionID, "vmimg_") {
		return invalid("This image is no longer available.")
	}
	if err != nil {
		return environmentImageRecord{}, err
	}
	if image.Status != "enabled" || !runtimeImageMatches(config, image) || image.Version != plan.ImageVersion ||
		plan.BuildRef != valueOrEmpty(image.BuildRef) || plan.Marker != valueOrEmpty(image.Marker) ||
		image.RevisionData.VerificationState != "verified" || plan.ProbeID != valueOrEmpty(image.ProbeID) {
		return invalid("The image or runtime evidence is no longer eligible for execution.")
	}
	if req := plan.Constraints.VMRequirements; req != nil {
		v, e := readVM(ctx, query, actor.TenantID, plan.TemplateRevisionID, "")
		if e != nil {
			return environmentImageRecord{}, e
		}
		if !v.verified() || !v.visible(actor) || !req.accepts(v, image) {
			return invalid("The verified distribution or root disk no longer meets the fixed requirements.")
		}
	}
	if plan.Constraints.TargetSession != "" {
		if target == nil {
			return invalid("The target is unavailable.")
		}
		proof, _, err := s.sessionTargetProof(ctx, query, actor.TenantID, *target, *config)
		if err != nil {
			return environmentImageRecord{}, err
		}
		if proof == "" || plan.Constraints.TargetProof != proof {
			return invalid("The fixed target approval is unavailable.")
		}
		if !targetSessionImage(*config, image) {
			return invalid("The workspace runtime no longer satisfies the target constraints.")
		}
		if err := checkSessionTargetOwner(ctx, query, actor, plan, plan.Constraints.TargetSession, valueOrEmpty(plan.WorkspaceID)); err != nil {
			return environmentImageRecord{}, err
		}
	}
	if !verifiedToolCombination(image, plan.Tools) {
		return invalid("The fixed tool combination needs a matching joint probe.")
	}
	if config.Provider.Kind() == runtime.E2BKind {
		resources := plan.Constraints.Resources
		if !plan.Constraints.E2BBuildDefaults || !image.e2bDefaultCompute().satisfies(resources["vcpu"], resources["memory_mb"]) {
			return invalid("The E2B plan must use the image's verified default CPU and memory.")
		}
	}
	var ws *workspaceRecord
	if plan.WorkspaceID != nil {
		current, err := readWorkspace(ctx, query, actor, *plan.WorkspaceID, false)
		if err != nil {
			return environmentImageRecord{}, err
		}
		if plan.Generation == nil || current.CurrentGeneration != *plan.Generation || current.BaseRevisionID != plan.RevisionID {
			return invalid("The fixed workspace generation changed.")
		}
		ws = &current
	}
	if rebuild {
		recomputed, err := s.computeEnvironmentAnalysis(ctx, query, actor, plan.ProjectID, plan.RevisionID, plan.Context, ws)
		if err != nil {
			return environmentImageRecord{}, err
		}
		if plan.DependencyFingerprint != recomputed.Fingerprint {
			return invalid("The project's dependency fingerprint changed.")
		}
	}
	if plan.Constraints.TargetSession != "" && (!plan.RevalidateAfter.After(time.Now()) || image.ExpiresAt == nil || !image.ExpiresAt.After(time.Now())) {
		return invalid("The workspace runtime proof expired during validation.")
	}
	return image, nil
}

func selectEnvironmentTools(measured []measuredEnvironmentTool, requirements []EnvironmentToolRequirement) ([]selectedEnvironmentTool, string, bool) {
	selected := make([]selectedEnvironmentTool, 0)
	names := make([]string, 0, len(requirements))
	for _, req := range requirements {
		names = append(names, req.Name)
		if _, known := matchEnvironmentVersion("1.2.3", req.VersionConstraint); !known && req.Required {
			return nil, "An unsupported version constraint was found for " + req.Name + ".", true
		}
	}
	for _, name := range sortedEnvironmentValues(names) {
		var candidates []measuredEnvironmentTool
		var required bool
		for _, req := range requirements {
			required = required || (req.Name == name && req.Required)
		}
		for _, tool := range measured {
			if tool.Name != name {
				continue
			}
			matches := true
			for _, req := range requirements {
				if req.Name != name || (required && !req.Required) {
					continue
				}
				ok, known := matchEnvironmentVersion(tool.Version, req.VersionConstraint)
				matches = matches && ok && known
			}
			if matches {
				candidates = append(candidates, tool)
			}
		}
		if len(candidates) == 0 {
			if required {
				return nil, "No measured installation satisfies the requirement for " + name + ".", false
			}
			continue
		}
		slices.SortFunc(candidates, func(a, b measuredEnvironmentTool) int {
			av, _ := numericEnvironmentVersion(a.Version)
			bv, _ := numericEnvironmentVersion(b.Version)
			compare := slices.Compare(bv[:], av[:])
			if compare == 0 {
				return strings.Compare(a.Executable, b.Executable)
			}
			return compare
		})
		selected = append(selected, candidates[0].selectedEnvironmentTool)
	}
	return selected, "", false
}

var simpleEnvironmentConstraint = regexp.MustCompile(`^(>=|<=|>|<|==|=|\^|~)?\s*(v?[0-9]+(?:\.[0-9]+){0,2})$`)

func numericEnvironmentVersion(value string) ([3]int, bool) {
	var version [3]int
	if !exactEnvironmentVersion.MatchString(value) {
		return version, false
	}
	for i, text := range strings.Split(strings.TrimPrefix(value, "v"), ".") {
		n, err := strconv.Atoi(text)
		if err != nil {
			return version, false
		}
		version[i] = n
	}
	return version, true
}

func matchEnvironmentVersion(observed, wanted string) (bool, bool) {
	version, valid := numericEnvironmentVersion(observed)
	if !valid {
		return false, false
	}
	wanted = strings.TrimSpace(wanted)
	if wanted == "*" {
		return true, true
	}
	matches := true
	for _, branch := range strings.Split(wanted, ",") {
		constraint := simpleEnvironmentConstraint.FindStringSubmatch(strings.TrimSpace(branch))
		if len(constraint) != 3 {
			return false, false
		}
		base, valid := numericEnvironmentVersion(constraint[2])
		if !valid {
			return false, false
		}
		delta := slices.Compare(version[:], base[:])
		var ok bool
		switch constraint[1] {
		case ">=":
			ok = delta >= 0
		case "<=":
			ok = delta <= 0
		case ">":
			ok = delta > 0
		case "<":
			ok = delta < 0
		case "~":
			ok = delta >= 0 && version[0] == base[0] && (strings.Count(constraint[2], ".") == 0 || version[1] == base[1])
		case "^":
			ok = delta >= 0 && version[0] == base[0] &&
				(base[0] != 0 || version[1] == base[1] && (base[1] != 0 || version[2] == base[2]))
		default:
			ok = delta == 0
		}
		matches = matches && ok
	}
	return matches, true
}
