package platform

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"runisle/internal/runtime"
)

func validProbeDesktop() *runtime.ImageDesktop {
	return &runtime.ImageDesktop{Available: true, Environments: []string{"gnome", "sway"}, DisplayServers: []string{"x11", "wayland"}}
}

func validProbeBrowsers() *runtime.ImageBrowsers {
	return &runtime.ImageBrowsers{Supported: true, Items: []runtime.ImageBrowser{
		{Name: "chrome", Source: "system", Version: "141.0.7390.122", Executable: "/usr/bin/google-chrome"},
		{Name: "chromium", Source: "system", Version: "141.0.7390.122", Executable: "/usr/bin/chromium"},
		{Name: "chromium", Source: "playwright", BundleRevision: "1200", Executable: "/root/.cache/ms-playwright/chromium-1200/chrome-linux/chrome"},
		{Name: "chromium-headless-shell", Source: "playwright", BundleRevision: "1199", Executable: "/root/.cache/ms-playwright/chromium_headless_shell-1199/chrome-linux/headless_shell"},
		{Name: "firefox", Source: "playwright", Version: "133.0", BundleRevision: "1490", Executable: "/root/.cache/ms-playwright/firefox-1490/firefox/firefox"},
		{Name: "webkit", Source: "playwright", BundleRevision: "2130", Executable: "/root/.cache/ms-playwright/webkit-2130/pw_run.sh"},
		{Name: "edge", Source: "system", Version: "141.0.7390.122", Executable: "/usr/bin/microsoft-edge"},
	}}
}

func TestVMProbeContentValidation(t *testing.T) {
	for _, desktop := range []*runtime.ImageDesktop{
		nil,
		{Available: false, Environments: []string{}, DisplayServers: []string{}},
		validProbeDesktop(),
	} {
		if !validVMDesktop(desktop) {
			t.Fatalf("valid desktop rejected: %+v", desktop)
		}
	}
	for _, desktop := range []*runtime.ImageDesktop{
		{Available: true},
		{Available: true, Environments: []string{"gnome", "gnome"}, DisplayServers: []string{}},
		{Available: true, Environments: []string{"unknown"}, DisplayServers: []string{}},
		{Available: true, Environments: []string{"gnome"}, DisplayServers: []string{"x11", "x11"}},
		{Available: true, Environments: []string{"gnome"}, DisplayServers: []string{"mir"}},
	} {
		if validVMDesktop(desktop) {
			t.Fatalf("invalid desktop accepted: %+v", desktop)
		}
	}
	for _, browsers := range []*runtime.ImageBrowsers{
		nil,
		{Supported: false, Items: []runtime.ImageBrowser{}},
		validProbeBrowsers(),
	} {
		if !validVMImageBrowsers(browsers) {
			t.Fatalf("valid browsers rejected: %+v", browsers)
		}
	}
	many := []runtime.ImageBrowser{}
	for i := 0; i < 33; i++ {
		many = append(many, runtime.ImageBrowser{Name: "chromium", Source: "playwright", BundleRevision: "1200", Executable: "/opt/ms-playwright/chromium-1200/chrome-linux/chrome"})
	}
	for name, browsers := range map[string]*runtime.ImageBrowsers{
		"nil-items":      {Supported: false},
		"unsupported":    {Supported: false, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "system", Executable: "/usr/bin/chromium"}}},
		"missing-items":  {Supported: true, Items: []runtime.ImageBrowser{}},
		"too-many":       {Supported: true, Items: many},
		"unknown-name":   {Supported: true, Items: []runtime.ImageBrowser{{Name: "safari", Source: "playwright", BundleRevision: "1", Executable: "/opt/ms-playwright/webkit-1/pw_run.sh"}}},
		"unknown-source": {Supported: true, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "snap", Executable: "/usr/bin/chromium"}}},
		"bad-version":    {Supported: true, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "system", Version: "private-sentinel", Executable: "/usr/bin/chromium"}}},
		"five-part":      {Supported: true, Items: []runtime.ImageBrowser{{Name: "chrome", Source: "system", Version: "1.2.3.4.5", Executable: "/usr/bin/google-chrome"}}},
		"bad-revision":   {Supported: true, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "playwright", BundleRevision: "12a0", Executable: "/opt/ms-playwright/chromium-1200/chrome-linux/chrome"}}},
		"long-revision":  {Supported: true, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "playwright", BundleRevision: "12345678901234567", Executable: "/opt/ms-playwright/chromium-1200/chrome-linux/chrome"}}},
		"relative-path":  {Supported: true, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "system", Executable: "usr/bin/chromium"}}},
		"unclean-path":   {Supported: true, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "system", Executable: "/usr/bin/../bin/chromium"}}},
		"dir-path":       {Supported: true, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "system", Executable: "/usr/bin/chromium/"}}},
		"root-path":      {Supported: true, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "system", Executable: "/"}}},
		"newline-path":   {Supported: true, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "system", Executable: "/usr/bin/chromium\n"}}},
	} {
		if validVMImageBrowsers(browsers) {
			t.Fatalf("invalid browsers accepted: %s", name)
		}
	}
	// Version whitelist covers the documented four-part, Java and Ruby forms.
	for _, version := range []string{"141.0.7390.122", "1.8.0_392", "3.1.2p20", "14.0.0-1ubuntu1.1", "3.0.7"} {
		item := []runtime.ImageBrowser{{Name: "chromium", Source: "system", Version: version, Executable: "/usr/bin/chromium"}}
		if !validVMImageBrowsers(&runtime.ImageBrowsers{Supported: true, Items: item}) {
			t.Fatalf("valid version rejected: %s", version)
		}
	}
}

func probeMetadataFixture(t *testing.T) (VMImage, runtime.ImageReceipt, vmEvidence, time.Time, time.Time) {
	t.Helper()
	now := time.Now().UTC()
	end := now.Add(time.Hour)
	desktop := &VMDesktop{Available: true, Environments: []string{"gnome", "sway"}, DisplayServers: []string{"x11", "wayland"}}
	browsers := imageBrowsersToVM(validProbeBrowsers())
	v := VMImage{
		Kind: "base", State: "published", Current: true, Size: 16 << 20, VerifiedAt: &now, ValidUntil: &end,
		RootSHA: "disk", KernelSHA: "kernel", ProbeSHA: "probe", Desktop: desktop, Browsers: browsers,
	}
	r := runtime.ImageReceipt{
		SizeBytes: v.Size, VerifiedAt: now, ColdBoots: 2, RootFSSHA256: v.RootSHA, KernelSHA256: v.KernelSHA,
		ProbeSHA256: v.ProbeSHA, GuestKernel: "linux",
		MeasuredTools: []runtime.ImageTool{{Name: "go", Version: "1.2", Executable: "/bin/go"}},
		Desktop:       validProbeDesktop(), Browsers: validProbeBrowsers(),
	}
	e := vmEvidence{Enabled: true, Verified: true, Expires: &end, Tools: []measuredEnvironmentTool{{
		selectedEnvironmentTool: selectedEnvironmentTool{Name: "go", Version: "1.2", Executable: "/bin/go"}, ProbeID: "probe",
	}}}
	return v, r, e, now, end
}

func TestVMMetadataProbeContentCopyAndEvidence(t *testing.T) {
	v, r, e, _, _ := probeMetadataFixture(t)
	m := v.metadata(&r, e)
	if m.Verification != "verified" || m.Desktop == nil || m.Browsers == nil {
		t.Fatalf("verified metadata missing probe content: %+v", m)
	}
	if !slices.Equal(m.Desktop.Environments, []string{"gnome", "sway"}) || !slices.Equal(m.Desktop.DisplayServers, []string{"x11", "wayland"}) {
		t.Fatalf("desktop projection: %+v", m.Desktop)
	}
	if !m.Browsers.Supported || len(m.Browsers.Items) != len(validProbeBrowsers().Items) {
		t.Fatalf("browsers projection: %+v", m.Browsers)
	}
	metaJSON, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(metaJSON), "executable_path") || strings.Contains(string(metaJSON), "/usr/bin/chromium") {
		t.Fatalf("shared metadata leaked executable path: %s", metaJSON)
	}
	if !strings.Contains(string(metaJSON), `"desktop":{`) || !strings.Contains(string(metaJSON), `"browsers":{`) {
		t.Fatalf("shared metadata omitted probe content: %s", metaJSON)
	}
	imageJSON, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(imageJSON), `"executable_path":"/usr/bin/chromium"`) {
		t.Fatalf("management image omitted executable path: %s", imageJSON)
	}

	// Old receipts have nil fields and must remain "not detected".
	oldV, oldR, oldE, _, _ := probeMetadataFixture(t)
	oldV.Desktop, oldV.Browsers = nil, nil
	oldR.Desktop, oldR.Browsers = nil, nil
	oldMeta := oldV.metadata(&oldR, oldE)
	if oldMeta.Verification != "verified" || oldMeta.Desktop != nil || oldMeta.Browsers != nil {
		t.Fatalf("legacy receipt invented content: %+v", oldMeta)
	}
	oldJSON, _ := json.Marshal(oldMeta)
	if strings.Contains(string(oldJSON), `"desktop"`) || strings.Contains(string(oldJSON), `"browsers"`) {
		t.Fatalf("legacy metadata emitted missing fields: %s", oldJSON)
	}

	// Any contradiction between stored document and receipt, or an invalid
	// proof field, must not expose the mutable content as verified.
	for name, mutate := range map[string]func(*VMImage, *runtime.ImageReceipt){
		"desktop-mismatch": func(v *VMImage, r *runtime.ImageReceipt) { v.Desktop.Available = false },
		"browser-mismatch": func(v *VMImage, r *runtime.ImageReceipt) { v.Browsers.Items[0].Executable = "/usr/bin/other" },
		"invalid-desktop":  func(v *VMImage, r *runtime.ImageReceipt) { r.Desktop.Environments = []string{"unknown"} },
		"invalid-browser":  func(v *VMImage, r *runtime.ImageReceipt) { r.Browsers.Items[0].Version = "not a version" },
		"missing-receipt":  func(v *VMImage, r *runtime.ImageReceipt) { r.Desktop, r.Browsers = nil, nil },
	} {
		variantV, variantR, variantE, _, _ := probeMetadataFixture(t)
		mutate(&variantV, &variantR)
		meta := variantV.metadata(&variantR, variantE)
		if meta.Verification == "verified" || meta.Desktop != nil || meta.Browsers != nil {
			t.Fatalf("%s exposed metadata: %+v", name, meta)
		}
	}
	if meta := v.metadata(&r, vmEvidence{}); meta.Verification == "verified" || meta.Desktop != nil || meta.Browsers != nil {
		t.Fatalf("unverified evidence exposed metadata: %+v", meta)
	}
}

func TestVMProbeContentCopyIsNonNilAndIndependent(t *testing.T) {
	emptyDesktop := imageDesktopToVM(&runtime.ImageDesktop{Available: false, Environments: []string{}, DisplayServers: []string{}})
	emptyBrowsers := imageBrowsersToVM(&runtime.ImageBrowsers{Supported: false, Items: []runtime.ImageBrowser{}})
	if emptyDesktop.Environments == nil || emptyDesktop.DisplayServers == nil || emptyBrowsers.Items == nil {
		t.Fatal("empty copied arrays lost non-nil shape")
	}
	encoded, _ := json.Marshal(struct {
		Desktop  *VMDesktop        `json:"desktop"`
		Browsers *VMBrowserSupport `json:"browsers"`
	}{emptyDesktop, emptyBrowsers})
	if strings.Contains(string(encoded), "null") {
		t.Fatalf("empty copied arrays encoded as null: %s", encoded)
	}
	source := validProbeBrowsers()
	copied := imageBrowsersToVM(source)
	source.Items[0].Executable = "/usr/bin/changed"
	if copied.Items[0].Executable == "/usr/bin/changed" {
		t.Fatal("copy aliases receipt slice")
	}
	shared := metadataBrowserSupport(source)
	if len(shared.Items) != len(source.Items) || shared.Items[0].Name != source.Items[0].Name {
		t.Fatal("missing shared browser projection")
	}
}

func TestRecordProofRejectsInvalidProbeContent(t *testing.T) {
	digest := strings.Repeat("b", 64)
	now := time.Now().UTC()
	cfg := RuntimeBinding{CatalogArtifact: PinnedEnvironmentArtifact{
		Kind: "firecracker", KernelDigest: "sha256:" + digest, GuestAgentDigest: "sha256:" + digest,
	}}
	v := vmRow{VMImage: VMImage{Kind: "base", State: "queued", Minimum: 1, KernelSource: "platform"}, reservation: 64}
	r := runtime.ImageReceipt{
		BuildRef: "sha256:" + digest, MarkerSHA256: digest, RootFSSHA256: digest, KernelSHA256: digest, GuestAgentSHA256: digest,
		ProbeSHA256: digest, SizeBytes: 16, GuestKernel: "6.1", ColdBoots: 2, VerifiedAt: now,
		Desktop: validProbeDesktop(), Browsers: validProbeBrowsers(),
	}
	if !v.validProof(cfg, r) {
		t.Fatal("valid proof rejected")
	}
	for name, mutate := range map[string]func(*runtime.ImageReceipt){
		"desktop": func(r *runtime.ImageReceipt) { r.Desktop.Environments = []string{"gnome", "gnome"} },
		"browsers": func(r *runtime.ImageReceipt) {
			r.Browsers = &runtime.ImageBrowsers{Supported: true, Items: []runtime.ImageBrowser{{Name: "chromium", Source: "system", Version: "bad text", Executable: "/usr/bin/chromium"}}}
		},
		"browser-path": func(r *runtime.ImageReceipt) { r.Browsers.Items[0].Executable = "/usr/bin/../bin/chromium" },
		"browser-null": func(r *runtime.ImageReceipt) { r.Browsers = &runtime.ImageBrowsers{Supported: false} },
	} {
		bad := r
		bad.Desktop = validProbeDesktop()
		bad.Browsers = validProbeBrowsers()
		mutate(&bad)
		if v.validProof(cfg, bad) {
			t.Fatalf("invalid %s content passed validProof", name)
		}
		err := v.recordProof(context.Background(), nil, cfg, bad)
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "INVALID_PROOF" {
			t.Fatalf("invalid %s content returned %v", name, err)
		}
	}
}
