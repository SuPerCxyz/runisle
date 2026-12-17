package platform

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/webdriver"
)

type BrowserProviderConfig struct {
	Driver         webdriver.Config `json:"driver"`
	TenantID       string           `json:"tenant_id"`
	ProjectID      string           `json:"project_id"`
	DisplayName    string           `json:"display_name"`
	EndpointRef    string           `json:"endpoint_ref"`
	NetworkPolicy  string           `json:"network_policy_id"`
	OwnershipProof string           `json:"ownership_proof_ref"`
	Origins        []string         `json:"allowed_origins"`
	Engine         string           `json:"engine"`
	Brand          string           `json:"brand"`
	BrowserVersion string           `json:"browser_version"`
	OSFamily       string           `json:"os_family"`
	OSVersion      string           `json:"os_version,omitempty"`
}

type browserProvider struct {
	config BrowserProviderConfig
	digest string
	driver *webdriver.Client
}

type browserProbe struct {
	ID         string                 `json:"probe_id"`
	State      string                 `json:"state"`
	Reason     string                 `json:"reason,omitempty"`
	Observed   webdriver.Capabilities `json:"observed"`
	ObservedAt time.Time              `json:"observed_at"`
	ExpiresAt  time.Time              `json:"expires_at"`
}

type browserProviderView struct {
	ID          string                   `json:"provider_id"`
	Revision    string                   `json:"provider_revision_id"`
	Display     string                   `json:"display_name"`
	Adapter     string                   `json:"adapter_kind"`
	Protocols   []string                 `json:"protocols"`
	State       string                   `json:"state"`
	Endpoint    string                   `json:"endpoint_ref"`
	Credentials []string                 `json:"credential_secret_refs"`
	Policy      string                   `json:"network_policy_id"`
	Capability  []environmentObservation `json:"capabilities"`
	Version     int                      `json:"version"`
}

func webdriverBrowserName(brand string) string {
	return map[string]string{"google_chrome": "chrome", "microsoft_edge": "MicrosoftEdge", "mozilla_firefox": "firefox",
		"safari": "safari", "chromium": "chromium"}[brand]
}

func (s *Service) ConfigureBrowserProviders(settings []BrowserProviderConfig, credential webdriver.CredentialResolver) error {
	if len(settings) > 100 {
		return Invalid("Too many registered browser providers.")
	}
	providers := make(map[string]browserProvider, len(settings))
	for _, config := range settings {
		if !ValidID(config.TenantID) || !ValidID(config.ProjectID) || !ValidID(config.EndpointRef) || !ValidID(config.NetworkPolicy) ||
			!ValidID(config.OwnershipProof) || !validName(config.DisplayName, 256) || len(config.Origins) < 1 || len(config.Origins) > 24 ||
			webdriverBrowserName(config.Brand) == "" || config.BrowserVersion == "" {
			return Invalid("Invalid browser provider registration.")
		}
		request := &testBrowser{Location: "remote", Framework: "webdriver", Protocol: "webdriver", Request: testBrowserRequest{
			Engine: config.Engine, Brand: config.Brand, Version: config.BrowserVersion, OS: testBrowserOS{Family: config.OSFamily}}}
		if status, _ := testBrowserCapability(request); status == "unsupported" {
			return Invalid("The provider configuration has an incompatible browser and operating system.")
		}
		keys := make(map[string]bool, len(config.Origins))
		for _, origin := range config.Origins {
			normalized, err := testURLOrigin(origin, true)
			if err != nil || keys[normalized] {
				return Invalid("The provider's allowed target origins must be valid and unique.")
			}
			keys[normalized] = true
		}
		values := append([]string{}, config.Origins...)
		slices.Sort(values)
		config.Origins = values
		driver, err := webdriver.New(config.Driver, credential)
		if err != nil {
			return Invalid("The browser driver endpoint or credential reference is invalid.")
		}
		if err := webdriver.ValidateRequest(browserProvider{config: config}.request()); err != nil {
			return Invalid("The browser version and platform must be fixed WebDriver values.")
		}
		digest, err := contentDigest(config)
		if err != nil {
			return err
		}
		key := config.TenantID + "/" + config.Driver.ID
		if _, exists := providers[key]; exists {
			return Invalid("Duplicate browser provider registration.")
		}
		providers[key] = browserProvider{config: config, digest: digest, driver: driver}
	}
	s.browserProviders = providers
	return nil
}

func (p browserProvider) request() webdriver.Request {
	return webdriver.Request{Browser: webdriverBrowserName(p.config.Brand), Version: p.config.BrowserVersion,
		Platform: p.config.OSFamily, PlatformVersion: p.config.OSVersion, AllowedOrigins: p.config.Origins}
}

func readBrowserProbe(ctx context.Context, q queryRow, provider browserProvider) (browserProbe, error) {
	return currentBrowserProbe(ctx, q, provider, false)
}

func currentBrowserProbe(ctx context.Context, q queryRow, provider browserProvider, lock bool) (browserProbe, error) {
	var out browserProbe
	statement := `SELECT result FROM browser_provider_probes WHERE tenant_id=$1 AND provider_id=$2
		AND provider_revision_id=$3 AND configuration_sha256=$4`
	if lock {
		statement += " FOR SHARE"
	}
	err := q.QueryRow(ctx, statement, provider.config.TenantID, provider.config.Driver.ID,
		provider.config.Driver.Revision, provider.digest).Scan(&out)
	if errors.Is(err, pgx.ErrNoRows) {
		return browserProbe{}, nil
	}
	return out, err
}

func (p browserProvider) view(probe browserProbe) browserProviderView {
	out := browserProviderView{ID: p.config.Driver.ID, Revision: p.config.Driver.Revision, Display: p.config.DisplayName,
		Adapter: "generic_webdriver", Protocols: []string{"webdriver"}, State: "enabled", Endpoint: p.config.EndpointRef,
		Credentials: []string{}, Policy: p.config.NetworkPolicy, Capability: []environmentObservation{}, Version: 1}
	if p.config.Driver.CredentialRef != "" {
		out.Credentials = append(out.Credentials, p.config.Driver.CredentialRef)
	}
	if probe.ID != "" {
		status := "unverified"
		if probe.State == "verified" && probe.ExpiresAt.After(time.Now()) {
			status = "supported"
		}
		out.Capability = append(out.Capability, environmentObservation{Name: "webdriver", Status: status, Reason: probe.Reason,
			Evidence: []string{probe.ID}, ObservedAt: &probe.ObservedAt, ExpiresAt: &probe.ExpiresAt})
		if probe.State == "unavailable" {
			out.State = "degraded"
		}
	}
	return out
}

type browserProviderListItem struct {
	browserProviderView
	Project string       `json:"project_id"`
	Probe   browserProbe `json:"probe"`
}

func (s *Service) ReadBrowserProvider(ctx context.Context, actor Actor, id string) (browserProviderListItem, error) {
	if actor.Role != "admin" {
		return browserProviderListItem{}, Forbidden()
	}
	item, ok := s.browserProviders[actor.TenantID+"/"+id]
	if !ok {
		return browserProviderListItem{}, NotFound()
	}
	return s.browserProviderItem(ctx, actor, item)
}

func (s *Service) browserProviderItem(ctx context.Context, actor Actor, provider browserProvider) (browserProviderListItem, error) {
	if _, err := s.GetProject(ctx, actor, provider.config.ProjectID); err != nil {
		return browserProviderListItem{}, err
	}
	probe, err := readBrowserProbe(ctx, s.pool, provider)
	return browserProviderListItem{browserProviderView: provider.view(probe), Project: provider.config.ProjectID, Probe: probe}, err
}

func (s *Service) BrowserProviders(ctx context.Context, actor Actor) ([]browserProviderListItem, error) {
	if actor.Role != "admin" {
		return nil, Forbidden()
	}
	items := []browserProviderListItem{}
	for _, provider := range s.browserProviders {
		if provider.config.TenantID != actor.TenantID {
			continue
		}
		item, err := s.browserProviderItem(ctx, actor, provider)
		var problem *Error
		if errors.As(err, &problem) && problem.Status == 404 {
			continue
		}
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b browserProviderListItem) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		default:
			return 0
		}
	})
	return items, nil
}

func (s *Service) ProbeBrowserProvider(ctx context.Context, cmd Command, id string) (any, error) {
	var provider browserProvider
	return mutate(ctx, s, cmd, "browser_provider_probe", id, func(tx pgx.Tx, actor Actor) error {
		if err := requireAdmin(tx, actor); err != nil {
			return err
		}
		var found bool
		provider, found = s.browserProviders[actor.TenantID+"/"+id]
		if !found {
			return NotFound()
		}
		return authorizeProjectWrite(ctx, tx, actor, provider.config.ProjectID)
	}, func(tx pgx.Tx, actor Actor) (browserProbe, error) {
		bounded, cancel := context.WithTimeout(ctx, 18*time.Second)
		defer cancel()
		var measured webdriver.Result
		err := provider.driver.Probe(bounded)
		if err == nil {
			measured, err = provider.driver.ProbeBrowser(bounded, provider.request())
		}
		probe := browserProbe{ID: NewID("browser-probe"), State: "verified", Observed: measured.Observed, ObservedAt: time.Now().UTC()}
		probe.ExpiresAt = probe.ObservedAt.Add(30 * time.Minute)
		if err != nil || !measured.CleanupConfirmed || measured.Observed.PlatformVersion == "" {
			probe.State, probe.Reason = "unavailable", "BROWSER_CAPABILITIES_UNVERIFIED"
			var adapter *webdriver.Error
			if errors.As(err, &adapter) {
				probe.Reason = adapter.Code
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO browser_provider_probes(tenant_id,provider_id,provider_revision_id,configuration_sha256,result)
			VALUES($1,$2,$3,$4,$5) ON CONFLICT (tenant_id,provider_id,provider_revision_id,configuration_sha256)
			DO UPDATE SET result=excluded.result`, actor.TenantID, id, provider.config.Driver.Revision, provider.digest, probe)
		if err != nil {
			return browserProbe{}, err
		}
		return probe, record(ctx, tx, cmd, &provider.config.ProjectID, nil, "browser_provider_probe", id, probe.State)
	})
}
