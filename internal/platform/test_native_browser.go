package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const nativePlaywrightVersion = "1.62.0"
const nativeOriginGuard = "runisle-native-origin/1"
const missingOriginGuard = "Rebuild the pinned Native browser image with the per-context origin guard, register a new template revision, and rerun its image probe."

var nativePlaywrightEngines = []struct{ engine, brand, version string }{
	{"chromium", "chromium", "151.0.7922.34"},
	{"firefox", "playwright_firefox", "153.0"},
	{"webkit", "playwright_webkit", "26.5"},
}

type browserDeviceOS struct {
	Family  string `json:"family"`
	Version string `json:"version"`
	Arch    string `json:"architecture,omitempty"`
}

type browserImageProof struct {
	runtime.NativeBrowserProof
	Kernel string
}

func observeNativeImageBrowsers(ctx context.Context, config RuntimeBinding, sandbox sandboxRecord, probe *imageProbe) {
	guest, ok := config.Provider.(runtime.NativeBrowserGuest)
	if !ok || config.NativePlaywrightPolicy == "" || config.Provider.Kind() != runtime.NativeKind ||
		probe.Outcome != "verified" || probe.Platform == nil || probe.Platform.Architecture != "amd64" {
		return
	}
	kernel, _ := runImageProbe(ctx, config.Provider, sandbox.ref(), "/usr/bin/uname", "-r")
	if kernel == "" {
		return
	}
	if observed, _ := runImageProbe(ctx, config.Provider, sandbox.ref(), "/usr/bin/node", "/opt/runisle-browser/run.cjs", "--capabilities"); observed == nativeSuiteRunner {
		probe.Details["native_suite_runner"] = observed
	}
	if observed, _ := runImageProbe(ctx, config.Provider, sandbox.ref(), "/usr/bin/node", "/opt/runisle-browser/run.cjs", "--origin-capabilities"); observed == nativeOriginGuard {
		probe.Details["native_browser_origin"] = observed
	}
	if observed, _ := runImageProbe(ctx, config.Provider, sandbox.ref(), "/usr/bin/node", "/opt/runisle-browser/run.cjs", "--artifact-capabilities"); observed == nativeArtifactCapability {
		probe.Details["native_browser_artifacts"] = observed
	}
	for _, engine := range nativePlaywrightEngines {
		proof, err := runtime.ObserveNativeBrowser(ctx, guest, runtime.NativeBrowserFixtureSpec{
			Ref: sandbox.ref(), BuildMarkerSHA256: sandbox.MarkerSHA256,
			GuestAgentSHA256: strings.TrimPrefix(config.CatalogArtifact.GuestAgentDigest, "sha256:"),
			ExecutionTag:     NewID("browser"), Framework: nativePlaywrightVersion, Engine: engine.engine, Version: engine.version,
		})
		if err != nil {
			continue
		}
		encoded, err := json.Marshal(browserImageProof{NativeBrowserProof: proof, Kernel: kernel})
		if err == nil {
			probe.Details["browser:"+engine.engine] = string(encoded)
		}
	}
}

type nativeTestRoute struct {
	Kind       string     `json:"kind"`
	BaseURL    string     `json:"base_url"`
	Origins    []string   `json:"allowed_origins"`
	Policy     string     `json:"network_policy_id"`
	Tunnel     *string    `json:"tunnel_id"`
	Expiration *time.Time `json:"expires_at"`
}

func sameGuestTestComponent(spec testPlanSpec, target testTarget, component testComponent) bool {
	return len(spec.Components) == 1 && target.Spec.Kind == "sandbox_service" && component.Role == "test_runner" &&
		component.Key == target.Spec.ComponentKey && len(component.Ports) == 1 && component.Ports[0] >= 1024
}

func singleNativeTestCommands(component testComponent) (app, suite string, seconds int, err error) {
	var start, test GuestAction
	if json.Unmarshal(component.StartCommand, &start) != nil || json.Unmarshal(component.TestCommand, &test) != nil ||
		start.Executable != "/usr/bin/node" || start.WorkingDir != "/workspace" || len(start.Args) != 1 ||
		test.Executable != "/usr/bin/node" || test.WorkingDir != "/workspace" || len(test.Args) != 2 ||
		test.Args[0] != "/opt/runisle-browser/run.cjs" || len(start.Environment) != 0 || len(test.Environment) != 0 ||
		start.ExpectedVersion != nil || test.ExpectedVersion != nil {
		return "", "", 0, Unsupported("This Native baseline uses Node application and Playwright runner entrypoints in the same Guest.")
	}
	for _, name := range []string{start.Args[0], test.Args[1]} {
		if !strings.HasPrefix(name, "/workspace/") || !validManifestPath(strings.TrimPrefix(name, "/workspace/")) {
			return "", "", 0, Invalid("Both executable input files must be fixed workspace paths.")
		}
	}
	return start.Args[0], test.Args[1], test.TimeoutSeconds, nil
}

func selectNativeTestRoute(config *RuntimeBinding, spec testPlanSpec, target testTarget, component testComponent, values []testAxisValue) *nativeTestRoute {
	if config == nil || config.NativePlaywrightPolicy == "" || config.NativePlaywrightPolicy != target.Spec.NetworkPolicy ||
		!sameGuestTestComponent(spec, target, component) || len(target.Spec.Secrets) > 0 || len(target.Spec.Origins) != 1 ||
		len(component.SecretBindings) > 0 || len(component.ServiceBindings) > 0 || spec.Timeout < 45 || !spec.NativeIsolation() {
		return nil
	}
	for _, value := range values {
		switch value.Kind {
		case "browser", "browser_execution", "profile", "tool_version", "target", "shard":
		default:
			return nil
		}
	}
	if _, _, seconds, err := singleNativeTestCommands(component); err != nil || seconds < 25 {
		return nil
	}
	origin := "http://127.0.0.1:" + strconv.Itoa(component.Ports[0])
	o, err := url.Parse(target.Spec.Origins[0])
	if err != nil || (o.String() != origin && o.String() != origin+"/") {
		return nil
	}
	return &nativeTestRoute{Kind: "direct", BaseURL: origin, Origins: []string{origin}, Policy: target.Spec.NetworkPolicy}
}

func supportsNativeBrowserRequest(request *testBrowser, memory int) bool {
	return request != nil && memory >= 1024 && request.Location == "local" && request.Protocol == "playwright" &&
		request.Framework == "playwright" && request.Request.OS.Family == "linux" &&
		(request.Request.OS.Architecture == "" || request.Request.OS.Architecture == "amd64") &&
		request.Request.Channel == "" && len(request.Context) == 0
}

func (s *Service) verifiedNativeBrowser(ctx context.Context, tx pgx.Tx, actor Actor, resolved previewEnvironment,
	request *testBrowser) (*json.RawMessage, error) {
	plan := resolved.Result.Plan
	if plan == nil || plan.ProviderKind != runtime.NativeKind || !supportsNativeBrowserRequest(request, resolved.Record.Constraints.Resources["memory_mb"]) {
		return nil, nil
	}
	config := s.configuredRuntime(actor.TenantID, plan.RuntimeInstanceID, plan.TemplateRevisionID)
	if config == nil || config.NativePlaywrightPolicy == "" {
		return nil, nil
	}
	image, err := readEnvironmentImage(ctx, tx, actor, "", plan.TemplateRevisionID)
	if err != nil {
		return nil, err
	}
	if resolved.Record.ProbeID == "" || resolved.Record.ProbeID != valueOrEmpty(image.ProbeID) || image.RevisionData.VerificationState != "verified" {
		return nil, nil
	}
	if image.Details["native_browser_origin"] != nativeOriginGuard {
		return nil, Unsupported(missingOriginGuard)
	}
	return nativeBrowserEvidence(image, request)
}

func nativeBrowserEvidence(image environmentImageRecord, request *testBrowser) (*json.RawMessage, error) {
	if image.ProbeID == nil || image.RevisionData.VerificationState != "verified" || image.Details["native_browser_origin"] != nativeOriginGuard {
		return nil, nil
	}
	for _, engine := range nativePlaywrightEngines {
		if engine.engine != request.Request.Engine || engine.brand != request.Request.Brand || engine.version != request.Request.Version {
			continue
		}
		var proof browserImageProof
		if json.Unmarshal([]byte(image.Details["browser:"+engine.engine]), &proof) != nil || proof.Framework != nativePlaywrightVersion ||
			proof.Engine != engine.engine || proof.Version != engine.version || proof.Kernel == "" || !proof.Loopback ||
			proof.OS != "linux" || proof.Arch != "x64" || proof.Result != "passed" || proof.UID != 1000 || !digestPattern.MatchString(proof.ScreenshotSHA256) {
			return nil, nil
		}
		if request.Request.OS.VersionConstraint != "" {
			matches, understood := matchEnvironmentVersion(proof.Kernel, request.Request.OS.VersionConstraint)
			if !understood || !matches {
				return nil, nil
			}
		}
		browser := map[string]any{"engine": engine.engine, "brand": engine.brand, "version": engine.version,
			"os": browserDeviceOS{Family: "linux", Version: proof.Kernel, Arch: "amd64"}}
		configuration := map[string]any{"headless": true, "viewport": map[string]int{"width": 320, "height": 240}}
		browserOutput := map[string]any{"request": request, "provider": nil, "resolved_browser": browser,
			"resolved_context": configuration, "capability_status": "supported", "verification_artifact_ids": []string{*image.ProbeID}}
		hash, err := contentDigest(browserOutput)
		if err != nil {
			return nil, err
		}
		browserOutput["browser_plan_sha256"] = hash
		raw, err := json.Marshal(browserOutput)
		value := json.RawMessage(raw)
		return &value, err
	}
	return nil, nil
}

func (s *Service) fixedNativeSuitePaths(ctx context.Context, q sessionQuery, actor Actor, project, revision string,
	ref testSuiteRef, component testComponent) (app, suite string, seconds int, err error) {
	app, suite, seconds, err = singleNativeTestCommands(component)
	if err != nil {
		return
	}
	fixed, err := readRevision(ctx, q, actor.TenantID, project, revision)
	if err != nil {
		return
	}
	var sourceID, sourceRevision, scope string
	switch ref.Kind {
	case "test_suite":
		err = q.QueryRow(ctx, `SELECT source_id,source_revision_id FROM test_suite_revisions
			WHERE tenant_id=$1 AND project_id=$2 AND suite_id=$3 AND id=$4`,
			actor.TenantID, project, ref.SuiteID, ref.SuiteVersion).Scan(&sourceID, &sourceRevision)
	case "project_source":
		var baseline ProjectRevision
		baseline, err = readRevision(ctx, q, actor.TenantID, project, ref.RevisionID)
		for _, input := range baseline.Items {
			if input.InputID() == ref.SourceID {
				sourceID, sourceRevision, scope = input.InputID(), input.RevisionID, ref.Path
				break
			}
		}
	default:
		err = Unsupported("This runner requires a locally materializable suite.")
	}
	if err != nil {
		err = visibleError(err)
		return
	}
	suiteBelongs := false
	for _, input := range fixed.Items {
		if input.InputID() == sourceID && input.RevisionID == sourceRevision {
			prefix := path.Join("/workspace", input.MountPath, scope)
			suiteBelongs = suite == prefix || strings.HasPrefix(suite, prefix+"/")
			break
		}
	}
	if !suiteBelongs {
		err = conflicts("SUITE_SOURCE_MISMATCH", "The runner entrypoint is outside the fixed suite mount.")
		return
	}
	files, err := projectFiles(ctx, q, actor.TenantID, fixed)
	if err != nil {
		return
	}
	idx := fileIndex(files)
	for _, selected := range []string{app, suite} {
		if file, ok := idx[strings.TrimPrefix(selected, "/workspace/")]; !ok || file.LinkTarget != "" {
			err = conflicts("SUITE_SOURCE_MISSING", "A fixed application or runner entrypoint is unavailable.")
			return
		}
	}
	return
}

func domainTestReason(err error) (string, bool) {
	var problem *Error
	if errors.As(err, &problem) && problem.Status < 500 {
		return problem.Message, true
	}
	return "", false
}
