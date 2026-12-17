package platform

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

// An explicit environment.resolve can explain the missing browser evidence.
// Only a matrix preview binds routes, execution authority and a runnable plan.
// Keep this path independent of session.open and the dispatch-time revalidation.
func (s *Service) diagnoseBrowserEnvironment(ctx context.Context, tx pgx.Tx, actor Actor, input environmentResolveInput) (EnvironmentResolutionResult, error) {
	blocked := environmentUnresolved("blocked", "provide_source", "An authorized TestTarget is required.")
	if input.Template != "" || input.Analysis != "" || input.Request.Mode == "locked_plan" {
		return blocked, nil
	}
	target, err := sessionTarget(ctx, tx, actor, input.Project, input.Context)
	if err != nil || target == nil {
		return blocked, err
	}
	if err = activeTestProject(ctx, tx, actor, input.Project); err != nil {
		return blocked, err
	}
	profile, _, _, unresolved, err := selectEnvironmentProfile(ctx, tx, actor, input)
	if unresolved != nil {
		return *unresolved, err
	}
	if err != nil || profile == nil {
		return blocked, err
	}
	var spec environmentProfileSpec
	if err = json.Unmarshal(profile.Spec, &spec); err != nil {
		return blocked, err
	}
	if len(spec.Browser) == 0 || len(spec.Secrets) != 0 {
		return blocked, nil
	}
	var request testBrowser
	if err = json.Unmarshal(spec.Browser, &request); err != nil {
		return blocked, err
	}
	if len(request.Secrets) != 0 {
		return blocked, nil
	}
	// Reject foreign source scopes or revisions before inspecting capabilities.
	if _, err = s.computeEnvironmentAnalysis(ctx, tx, actor, input.Project, input.Revision, input.Context, nil); err != nil {
		return blocked, err
	}
	if capability, reason := testBrowserCapability(&request); capability == "unsupported" {
		return environmentUnresolved("incompatible", "choose_candidate", reason), nil
	}
	useMatrix := environmentUnresolved("blocked", "provide_source", "Use a TestPlan preview to verify the runner, target route and browser together.")
	if request.Location == "remote" {
		provider, ok := s.browserProviders[actor.TenantID+"/"+request.ProviderID]
		if !ok || !provider.authorizes(*target) || request.ProviderRevision != "" && request.ProviderRevision != provider.config.Driver.Revision ||
			request.Request.Engine != provider.config.Engine || request.Request.Brand != provider.config.Brand ||
			request.Request.OS.Family != provider.config.OSFamily || request.Request.Version != provider.config.BrowserVersion {
			result := environmentUnresolved("blocked", "configure_provider", "No configured browser endpoint is authorized for this target, brand, OS and version. Local browser engines cannot substitute for a remote browser.")
			result.Resolution.Missing = []string{"BROWSER_ENDPOINT_NOT_CONFIGURED"}
			return result, nil
		}
		return useMatrix, nil
	}
	if !supportsNativeBrowserRequest(&request, spec.Resources["memory_mb"]) || request.Request.OS.VersionConstraint != "" ||
		spec.Selection.Mode != "pinned_template" || spec.Selection.Template == "" || target.Spec.Kind != "sandbox_service" {
		return useMatrix, nil
	}
	supported := false
	for _, engine := range nativePlaywrightEngines {
		if request.Request.Engine == engine.engine && request.Request.Brand == engine.brand && request.Request.Version == engine.version {
			supported = true
			break
		}
	}
	if !supported {
		return useMatrix, nil
	}
	image, err := readEnvironmentImage(ctx, tx, actor, "", spec.Selection.Template)
	if err != nil {
		return blocked, err
	}
	binding := s.configuredRuntime(actor.TenantID, valueOrEmpty(image.Runtime), image.Revision)
	if !runtimeImageMatches(binding, image) || binding.Provider.Kind() != runtime.NativeKind || image.Status != "enabled" ||
		binding.NativePlaywrightPolicy == "" || binding.NativePlaywrightPolicy != target.Spec.NetworkPolicy ||
		len(spec.Runtimes) > 0 && !slices.Contains(spec.Runtimes, binding.InstanceID) ||
		!environmentPlatformMatches(spec.Platform, image.RevisionData.Platform) {
		return useMatrix, nil
	}
	evidence, err := nativeBrowserEvidence(image, &request)
	if err != nil || evidence != nil {
		return useMatrix, err
	}
	result := environmentUnresolved("needs_revalidation", "revalidate", "Run the pinned image's browser probe. The requested browser binary and Playwright runner have no matching current proof.")
	result.Resolution.Missing = []string{"BROWSER_RUNNER_COMPATIBILITY"}
	result.Resolution.Candidates = []string{image.Revision}
	if image.ProbeID != nil {
		result.Resolution.Evidence = []environmentEvidence{{SourceType: "image_probe", ArtifactID: *image.ProbeID, ObservedAt: image.ObservedAt, Summary: "The pinned Guest probe does not certify this browser and runner combination."}}
	}
	return result, nil
}
