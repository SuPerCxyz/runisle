package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

type remoteBrowserPlan struct {
	Request  testBrowser         `json:"request"`
	Provider browserProviderView `json:"provider"`
	Browser  struct {
		Engine  string          `json:"engine"`
		Brand   string          `json:"brand"`
		Version string          `json:"version"`
		OS      browserDeviceOS `json:"os"`
	} `json:"resolved_browser"`
	Context    map[string]any `json:"resolved_context"`
	Capability string         `json:"capability_status"`
	Evidence   []string       `json:"verification_artifact_ids"`
	Hash       string         `json:"browser_plan_sha256"`
}

func (s *Service) verifyRemoteBrowserPlan(ctx context.Context, tx pgx.Tx, actor Actor, target testTarget,
	request *testBrowser) (remoteBrowserPlan, browserProvider, time.Time, error) {
	var plan remoteBrowserPlan
	var provider browserProvider
	if request == nil || request.Location != "remote" || request.Protocol != "webdriver" ||
		(request.Framework != "webdriver" && request.Framework != "selenium") ||
		len(request.Context) > 0 || len(request.Secrets) > 0 || request.Request.Channel != "" || request.Request.OS.Architecture != "" {
		return plan, provider, time.Time{}, Unsupported("This WebDriver adapter uses a provider's fixed browser, defaults and isolated profile.")
	}
	provider, ok := s.browserProviders[actor.TenantID+"/"+request.ProviderID]
	if !ok || provider.config.ProjectID != target.ProjectID ||
		(request.ProviderRevision != "" && request.ProviderRevision != provider.config.Driver.Revision) {
		return plan, provider, time.Time{}, conflicts("BROWSER_PROVIDER_UNAVAILABLE", "No registered provider revision is authorized for this project.")
	}
	config := provider.config
	if !provider.authorizes(target) {
		return plan, provider, time.Time{}, Forbidden()
	}
	wanted := request.Request
	if wanted.Engine != config.Engine || wanted.Brand != config.Brand || wanted.Version != config.BrowserVersion || wanted.OS.Family != config.OSFamily {
		return plan, provider, time.Time{}, Unsupported("The requested browser brand, engine, operating system or exact version differs from the provider registration.")
	}
	probe, err := readBrowserProbe(ctx, tx, provider)
	if err != nil {
		return plan, provider, time.Time{}, err
	}
	if probe.State != "verified" || !probe.ExpiresAt.After(time.Now()) {
		return plan, provider, time.Time{}, conflicts("BROWSER_PROVIDER_UNVERIFIED", "Probe the registered browser and verify session cleanup before planning a run.")
	}
	if wanted.OS.VersionConstraint != "" {
		matches, understood := matchEnvironmentVersion(probe.Observed.PlatformVersion, wanted.OS.VersionConstraint)
		if !matches || !understood {
			return plan, provider, time.Time{}, Unsupported("The observed browser OS version does not meet its constraint.")
		}
	}
	plan.Request, plan.Provider = *request, provider.view(probe)
	plan.Request.ProviderRevision = config.Driver.Revision
	plan.Browser.Engine, plan.Browser.Brand, plan.Browser.Version = wanted.Engine, wanted.Brand, probe.Observed.Version
	plan.Browser.OS = browserDeviceOS{Family: probe.Observed.Platform, Version: probe.Observed.PlatformVersion}
	plan.Context, plan.Capability, plan.Evidence = map[string]any{}, "supported", []string{probe.ID}
	plan.Hash, err = contentDigest([]any{plan, provider.digest, target.Digest})
	return plan, provider, probe.ExpiresAt, err
}

func (p browserProvider) authorizes(target testTarget) bool {
	config := p.config
	if target.ProjectID != config.ProjectID || target.Spec.Kind != "external_url" || target.Spec.NetworkPolicy != config.NetworkPolicy ||
		target.Spec.OwnershipRef != config.OwnershipProof || len(target.Spec.Secrets) > 0 || len(target.Spec.Origins) > len(config.Origins) {
		return false
	}
	for _, origin := range target.Spec.Origins {
		key, err := testURLOrigin(origin, true)
		if err != nil || !slices.ContainsFunc(config.Origins, func(approved string) bool {
			normalized, _ := testURLOrigin(approved, true)
			return key == normalized
		}) {
			return false
		}
	}
	return true
}

func (s *Service) authorizedRemoteTarget(tenant string, target testTarget) bool {
	for _, provider := range s.browserProviders {
		if provider.config.TenantID == tenant && provider.authorizes(target) {
			return true
		}
	}
	return false
}

func remoteCellPlan(cell testCell) (remoteBrowserPlan, bool) {
	var plan remoteBrowserPlan
	for _, component := range cell.Components {
		if component.Key == cell.RunnerKey && component.BrowserExecution != nil {
			err := json.Unmarshal(*component.BrowserExecution, &plan)
			return plan, err == nil && plan.Request.Location == "remote"
		}
	}
	return plan, false
}

func (s *Service) prepareRemoteTestRoute(ctx context.Context, tx pgx.Tx, actor Actor, cell *testCell,
	revision string, target testTarget, spec testPlanSpec, component testComponent, choice testComponentChoice) (*time.Time, error) {
	if choice.Browser == nil || choice.Browser.Location != "remote" {
		return nil, nil
	}
	shard, err := selectedNativeShard(spec.Matrix, *cell)
	if err != nil || shard.Count > 1 || spec.Retry != nil && spec.Retry.Framework > 0 {
		cell.Capability = "unverified"
		cell.Reasons = append(cell.Reasons, "Declarative WebDriver suites do not support sharding or browser framework retries.")
		return nil, nil
	}
	if len(spec.Components) != 1 || cell.RunnerPlan == nil ||
		len(component.StartCommand) > 0 || len(component.Dependencies) > 0 || len(component.Ports) > 0 ||
		len(component.SecretBindings) > 0 || len(component.ServiceBindings) > 0 || !spec.NativeIsolation() {
		cell.Capability = "unverified"
		cell.Reasons = append(cell.Reasons, "Remote WebDriver requires a verified Native runner for a fixed declarative suite and an independently registered target.")
		return nil, nil
	}
	if slices.ContainsFunc(spec.Artifacts.Kinds, unsupportedRemoteTestArtifact) {
		cell.Capability = "unverified"
		cell.Reasons = append(cell.Reasons, "WebDriver supports screenshots, JUnit, HTML and environment evidence. Console capture requires the Selenium browser log extension.")
		return nil, nil
	}
	fixed, err := readEnvironmentPlan(ctx, tx, actor, *cell.RunnerPlan)
	if err != nil {
		return nil, err
	}
	if fixed.ProviderKind != runtime.NativeKind || fixed.CapabilityStatus != "supported" {
		cell.Capability = "unverified"
		cell.Reasons = append(cell.Reasons, "The remote browser adapter has no verified runner for this runtime.")
		return nil, nil
	}
	plan, _, expires, err := s.verifyRemoteBrowserPlan(ctx, tx, actor, target, choice.Browser)
	if err == nil {
		_, _, err = s.readWebDriverSuite(ctx, tx, actor, target.ProjectID, revision, cell.Suite, component)
	}
	if err != nil {
		if reason, visible := domainTestReason(err); visible {
			cell.Capability = "unverified"
			cell.Reasons = append(cell.Reasons, reason)
			return nil, nil
		}
		return nil, err
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	route, err := json.Marshal(nativeTestRoute{Kind: "direct", BaseURL: target.Spec.BaseURL, Origins: target.Spec.Origins, Policy: target.Spec.NetworkPolicy})
	if err != nil {
		return nil, err
	}
	resolved, targetRoute := json.RawMessage(raw), json.RawMessage(route)
	cell.Components[0].BrowserExecution, cell.Components[0].Capability = &resolved, "supported"
	cell.Components[0].Reasons = []string{}
	cell.Components[0].Evidence = append(cell.Components[0].Evidence, plan.Evidence...)
	cell.Route, cell.Capability, cell.Reasons = &targetRoute, "supported", []string{}
	return &expires, nil
}

type webdriverSuite struct {
	Steps []struct {
		Action string `json:"action"`
		CSS    string `json:"css"`
		Text   string `json:"text,omitempty"`
	} `json:"steps"`
}

func (s *Service) readWebDriverSuite(ctx context.Context, q sessionQuery, actor Actor, project, revision string,
	ref testSuiteRef, component testComponent) (webdriverSuite, File, error) {
	var suite webdriverSuite
	var command GuestAction
	if json.Unmarshal(component.TestCommand, &command) != nil || command.Executable != "/usr/bin/sha256sum" ||
		len(command.Args) != 1 || command.WorkingDir != "/workspace" || len(command.Environment) != 0 || command.ExpectedVersion != nil ||
		!strings.HasPrefix(command.Args[0], "/workspace/") || ref.Kind != "project_source" || ref.RevisionID != revision {
		return suite, File{}, Unsupported("Use the SHA-256 runner command with one fixed JSON suite asset from the selected project revision.")
	}
	name := strings.TrimPrefix(command.Args[0], "/workspace/")
	baseline, err := readRevision(ctx, q, actor.TenantID, project, revision)
	if err != nil {
		return suite, File{}, err
	}
	sourceAllowed := false
	for _, item := range baseline.Items {
		if item.InputID() != ref.SourceID {
			continue
		}
		root := path.Join(item.MountPath, ref.Path)
		sourceAllowed = root == "." || name == root || strings.HasPrefix(name, root+"/")
		break
	}
	if !sourceAllowed || !validManifestPath(name) || !strings.HasSuffix(name, ".json") {
		return suite, File{}, Invalid("The WebDriver suite must be a JSON file in the selected source path.")
	}
	files, err := projectFiles(ctx, q, actor.TenantID, baseline)
	if err != nil {
		return suite, File{}, err
	}
	file := fileIndex(files)[name]
	if file.Size < 1 || file.Size > 64<<10 || file.LinkTarget != "" {
		return suite, File{}, Invalid("The WebDriver suite must be a regular JSON file of at most 64 KiB.")
	}
	store, err := s.objectStore()
	if err != nil {
		return suite, File{}, err
	}
	var buffer bytes.Buffer
	if err := store.readFile(ctx, actor.TenantID, file, &buffer); err != nil {
		return suite, File{}, err
	}
	decoder := json.NewDecoder(&buffer)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&suite); err != nil || decoder.Decode(new(any)) != io.EOF || len(suite.Steps) < 1 || len(suite.Steps) > 24 {
		return suite, File{}, Invalid("The WebDriver suite requires between 1 and 24 supported steps.")
	}
	assertions := 0
	for _, step := range suite.Steps {
		if len(step.CSS) == 0 || len(step.CSS) > 1024 || len(step.Text) > 4096 {
			return suite, File{}, Invalid("Invalid WebDriver assertion length.")
		}
		switch step.Action {
		case "click":
			if step.Text != "" {
				return suite, File{}, Invalid("A click step cannot contain expected text.")
			}
		case "assert_text":
			assertions++
		default:
			return suite, File{}, Invalid("Unsupported WebDriver suite step.")
		}
	}
	if assertions == 0 {
		return suite, File{}, Invalid("Include at least one WebDriver assertion.")
	}
	return suite, file, nil
}
