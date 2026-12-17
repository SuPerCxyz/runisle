//go:build linux && amd64

package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestImageProbeToolVersionParsing(t *testing.T) {
	for _, tc := range []struct {
		name, stdout, stderr, want string
	}{
		{"busybox", "BusyBox v1.37.0 (2023-01-01) multi-call binary.", "", "1.37.0"},
		{"go", "go version go1.25.0 linux/amd64", "", "1.25.0"},
		{"python3", "Python 3.12.16", "", "3.12.16"},
		{"node", "v22.11.0", "", "22.11.0"},
		{"pnpm", "9.0.0", "", "9.0.0"},
		{"git", "git version 2.43.0", "", "2.43.0"},
		{"npm", "10.9.0", "", "10.9.0"},
		{"pip3", "pip 24.0 from /usr/lib/python3/dist-packages/pip (python 3.12)", "", "24.0"},
		{"php", "PHP 8.2.1 (cli) (built: Nov 2 2023 12:00:00) (NTS)", "", "8.2.1"},
		{"ruby", "ruby 3.1.2p20 (2022-04-12 revision 4491bb740a) [x86_64-linux-gnu]", "", "3.1.2p20"},
		{"ruby", "3.1.2\n", "", "3.1.2"},
		{"java", "", "Picked up JAVA_TOOL_OPTIONS: -Xmx\nopenjdk version \"17.0.1\" 2021-10-19\nOpenJDK Runtime Environment", "17.0.1"},
		{"java", "", "java version \"1.8.0_392\"\nJava(TM) SE Runtime Environment", "1.8.0_392"},
		{"rustc", "rustc 1.75.0 (82e1608df 2023-12-21)", "", "1.75.0"},
		{"cargo", "cargo 1.75.0 (1d8b05cdd 2023-11-20)", "", "1.75.0"},
		{"dotnet", "8.0.100", "", "8.0.100"},
		{"perl", "This is perl 5, version 36, subversion 0 (v5.36.0) built for x86_64-linux-gnu", "", "5.36.0"},
		{"perl", "v5.38.2", "", "5.38.2"},
		{"gcc", "gcc (GCC) 11.4.1 20210621 (Red Hat 11.4.1-2)", "", "11.4.1"},
		{"gcc", "gcc (Ubuntu 13.2.0-23ubuntu4) 13.2.0", "", "13.2.0"},
		{"g++", "g++ (GCC) 11.4.1 20210621 (Red Hat 11.4.1-2)", "", "11.4.1"},
		{"clang", "clang version 14.0.6 (https://github.com/llvm/llvm-project)", "", "14.0.6"},
		{"clang", "Ubuntu clang version 18.1.3 (1ubuntu1)", "", "18.1.3"},
		{"clang++", "clang version 17.0.6", "", "17.0.6"},
		{"make", "GNU Make 4.4.1", "", "4.4.1"},
		{"cmake", "cmake version 3.28.3", "", "3.28.3"},
		{"ninja", "1.11.1", "", "1.11.1"},
		{"gdb", "GNU gdb (GDB) 12.1", "", "12.1"},
		{"gdb", "GNU gdb (Ubuntu 12.1-0ubuntu1~22.04) 12.1", "", "12.1"},
		{"gdb", "GNU gdb (GDB) Red Hat Enterprise Linux 8.2-19.el8", "", "8.2-19.el8"},
		{"curl", "curl 8.5.0 (x86_64-pc-linux-gnu) libcurl/8.5.0 OpenSSL/3.0.7", "", "8.5.0"},
		{"wget", "GNU Wget 1.21.4 built on linux-gnu.", "", "1.21.4"},
		{"openssl", "OpenSSL 3.0.7 1 Nov 2022 (Library: OpenSSL 3.0.7 1 Nov 2022)", "", "3.0.7"},
		{"ssh", "", "OpenSSH_8.9p1 Ubuntu-3ubuntu0.10, OpenSSL 3.0.2 15 Mar 2022", "8.9p1"},
		{"tar", "tar (GNU tar) 1.35", "", "1.35"},
		{"jq", "jq-1.7.1", "", "1.7.1"},
		{"dnf", "4.14.0", "", "4.14.0"},
		{"apt-get", "apt 2.4.11 (amd64)", "", "2.4.11"},
		{"apk", "apk-tools 2.12.14, compiled for x86_64.", "", "2.12.14"},
		{"zypper", "zypper 1.14.68", "", "1.14.68"},
	} {
		t.Run(tc.name+"/"+tc.want, func(t *testing.T) {
			if got := parseProbeToolVersion(tc.name, tc.stdout, tc.stderr); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	for _, tc := range []struct{ name, stdout, stderr string }{
		{"gcc", "gcc (GCC) private-sentinel", ""},
		{"java", "", `java version "private-sentinel"`},
		{"java", "", `openjdk version "17.0.1; echo x"`},
		{"node", "not-a-version", ""},
		{"npm", "1.2.3.4.5", ""},
		{"python3", "private-sentinel 9.9.9", ""},
		{"ruby", "ruby 3.1.2p20; private-sentinel", ""},
		{"docker", "Docker version 27.0.1", ""},
		{"gcc", "gcc (GCC) " + strings.Repeat("1", 80), ""},
	} {
		if got := parseProbeToolVersion(tc.name, tc.stdout, tc.stderr); got != "" {
			t.Fatalf("%s accepted invalid output %q", tc.name, got)
		}
	}
}

func TestImageProbeBrowserVersionParsing(t *testing.T) {
	for _, tc := range []struct{ name, stdout, stderr, want string }{
		{"chrome", "Google Chrome 141.0.7390.122\n", "", "141.0.7390.122"},
		{"chromium", "Chromium 141.0.7390.122\n", "", "141.0.7390.122"},
		{"chromium-headless-shell", "Chromium 141.0.7390.122\n", "", "141.0.7390.122"},
		{"chromium-headless-shell", "HeadlessChrome/141.0.7390.122\n", "", "141.0.7390.122"},
		{"firefox", "Mozilla Firefox 133.0\n", "", "133.0"},
		{"edge", "Microsoft Edge 141.0.7390.122\n", "", "141.0.7390.122"},
	} {
		if got := parseBrowserVersion(tc.name, tc.stdout, tc.stderr); got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct{ name, stdout string }{
		{"chrome", "Chromium 141.0.7390.122"},
		{"chromium", "Google Chrome 141.0.7390.122"},
		{"chrome", "Google Chrome private-sentinel"},
		{"firefox", "Mozilla Firefox 1.2.3.4.5"},
		{"webkit", "WebKit 26.5"},
		{"safari", "Safari 18.0"},
	} {
		if got := parseBrowserVersion(tc.name, tc.stdout, ""); got != "" {
			t.Fatalf("%s accepted %q: %q", tc.name, tc.stdout, got)
		}
	}
}

func TestImageProbeDesktopDetection(t *testing.T) {
	empty := detectImageDesktop(func(string) bool { return false })
	if empty == nil || empty.Available || len(empty.Environments) != 0 || len(empty.DisplayServers) != 0 || empty.Environments == nil || empty.DisplayServers == nil {
		t.Fatal("empty desktop detection must keep non-nil empty arrays")
	}
	encoded, err := json.Marshal(empty)
	if err != nil || strings.Contains(string(encoded), "null") || !strings.Contains(string(encoded), `"environments":[]`) || !strings.Contains(string(encoded), `"display_servers":[]`) {
		t.Fatalf("empty desktop JSON: %s %v", encoded, err)
	}

	gnome := detectImageDesktop(func(path string) bool { return path == "/usr/bin/gnome-shell" })
	if !gnome.Available || !slices.Equal(gnome.Environments, []string{"gnome"}) || !slices.Equal(gnome.DisplayServers, []string{"wayland"}) {
		t.Fatalf("gnome detection: %+v", gnome)
	}
	xfce := detectImageDesktop(func(path string) bool {
		return path == "/usr/share/xsessions/xfce.desktop" || path == "/usr/bin/Xorg"
	})
	if !xfce.Available || !slices.Equal(xfce.Environments, []string{"xfce"}) || !slices.Equal(xfce.DisplayServers, []string{"x11"}) {
		t.Fatalf("xfce detection: %+v", xfce)
	}
	mixed := detectImageDesktop(func(path string) bool { return path == "/usr/bin/openbox" || path == "/usr/bin/sway" })
	if !slices.Equal(mixed.Environments, []string{"sway", "openbox"}) || !slices.Equal(mixed.DisplayServers, []string{"wayland"}) {
		t.Fatalf("canonical order: %+v", mixed)
	}
	xvfb := detectImageDesktop(func(path string) bool { return path == "/usr/bin/Xvfb" })
	if xvfb.Available || len(xvfb.Environments) != 0 || len(xvfb.DisplayServers) != 0 {
		t.Fatalf("Xvfb counted as desktop: %+v", xvfb)
	}
	x11Only := detectImageDesktop(func(path string) bool { return path == "/usr/bin/Xorg" })
	if x11Only.Available || len(x11Only.Environments) != 0 || !slices.Equal(x11Only.DisplayServers, []string{"x11"}) {
		t.Fatalf("X11 server detection: %+v", x11Only)
	}
}

func TestImageProbePlaywrightAndSystemBrowsers(t *testing.T) {
	for _, tc := range []struct {
		entry, name, revision string
		ok                    bool
	}{
		{"chromium-1200", "chromium", "1200", true},
		{"chromium_headless_shell-1199", "chromium-headless-shell", "1199", true},
		{"firefox-1490", "firefox", "1490", true},
		{"webkit-2130", "webkit", "2130", true},
		{"chromium-abc", "", "", false},
		{"safari-1200", "", "", false},
		{"chrome-1200", "", "", false},
		{"chromium-", "", "", false},
		{"webkit-12345678901234567", "", "", false},
	} {
		name, revision, ok := parsePlaywrightBundle(tc.entry)
		if ok != tc.ok || name != tc.name || revision != tc.revision {
			t.Fatalf("%s: got %q %q %v", tc.entry, name, revision, ok)
		}
	}

	root := "/root/.cache/ms-playwright"
	entries := map[string][]string{root: {"webkit-2130", "notes.txt", "firefox-1490", "chromium-1200", "chromium_headless_shell-1199"}}
	bundles := collectPlaywrightBundles([]string{root}, entries)
	if len(bundles) != 4 || bundles[0].Entry != "chromium-1200" || bundles[1].Entry != "chromium_headless_shell-1199" {
		t.Fatalf("bundle ordering: %+v", bundles)
	}
	present := map[string]bool{
		root + "/chromium-1200/chrome-linux/chrome":                          true,
		root + "/chromium_headless_shell-1199/chrome-linux64/headless_shell": true,
		root + "/firefox-1490/firefox/firefox":                               true,
		root + "/webkit-2130/minibrowser-gtk/MiniBrowser":                    true,
	}
	versions := map[string]string{
		root + "/chromium-1200/chrome-linux/chrome":                          "141.0.7390.122",
		root + "/chromium_headless_shell-1199/chrome-linux64/headless_shell": "141.0.7390.122",
		root + "/firefox-1490/firefox/firefox":                               "133.0",
	}
	items := selectPlaywrightBrowsers(bundles, func(path string) bool { return present[path] }, func(name, executable string) string {
		return versions[executable]
	})
	if len(items) != 4 {
		t.Fatalf("playwright items: %+v", items)
	}
	want := []ImageBrowser{
		{Name: "chromium", Source: "playwright", Version: "141.0.7390.122", BundleRevision: "1200", Executable: root + "/chromium-1200/chrome-linux/chrome"},
		{Name: "chromium-headless-shell", Source: "playwright", Version: "141.0.7390.122", BundleRevision: "1199", Executable: root + "/chromium_headless_shell-1199/chrome-linux64/headless_shell"},
		{Name: "firefox", Source: "playwright", Version: "133.0", BundleRevision: "1490", Executable: root + "/firefox-1490/firefox/firefox"},
		{Name: "webkit", Source: "playwright", BundleRevision: "2130", Executable: root + "/webkit-2130/minibrowser-gtk/MiniBrowser"},
	}
	for i := range want {
		if items[i] != want[i] {
			t.Fatalf("item %d: got %+v, want %+v", i, items[i], want[i])
		}
	}
	for _, item := range items {
		if item.Name == "safari" || item.Name == "chrome" {
			t.Fatalf("misclassified playwright browser: %+v", item)
		}
	}

	system := detectSystemBrowsers(func(path string) bool {
		return path == "/usr/bin/google-chrome" || path == "/usr/bin/chromium" || path == "/usr/bin/chromium-browser"
	}, func(name, executable string) string {
		if name == "chrome" {
			return "141.0.7390.122"
		}
		return "141.0.7390.122"
	})
	if len(system) != 2 || system[0].Name != "chrome" || system[0].Executable != "/usr/bin/google-chrome" ||
		system[1].Name != "chromium" || system[1].Executable != "/usr/bin/chromium" ||
		system[0].Source != "system" || system[0].BundleRevision != "" {
		t.Fatalf("system browsers: %+v", system)
	}

	combined := buildImageBrowsers(system, items)
	if !combined.Supported || len(combined.Items) != 6 {
		t.Fatalf("combined browsers: %+v", combined)
	}
	empty := buildImageBrowsers(nil, nil)
	if empty == nil || empty.Supported || empty.Items == nil || len(empty.Items) != 0 {
		t.Fatal("empty browsers must keep non-nil empty items")
	}
	encoded, err := json.Marshal(empty)
	if err != nil || strings.Contains(string(encoded), "null") || !strings.Contains(string(encoded), `"items":[]`) {
		t.Fatalf("empty browsers JSON: %s %v", encoded, err)
	}
}

func TestImageProbeCheckInventory(t *testing.T) {
	required := []string{
		"busybox", "go", "python3", "node", "pnpm", "git",
		"npm", "pip3", "php", "ruby", "java", "rustc", "cargo", "dotnet", "perl",
		"gcc", "g++", "clang", "clang++", "make", "cmake", "ninja", "gdb",
		"curl", "wget", "openssl", "ssh", "tar", "jq", "dnf", "apt-get", "apk", "zypper",
	}
	seen := map[string]bool{}
	paths := map[string]bool{}
	for _, spec := range imageChecks {
		seen[spec.name] = true
		if !filepath.IsAbs(spec.path) || filepath.Clean(spec.path) != spec.path {
			t.Fatalf("non-canonical tool path %q", spec.path)
		}
		key := spec.name + "\x00" + spec.path
		if paths[key] {
			t.Fatalf("duplicate tool check %s %s", spec.name, spec.path)
		}
		paths[key] = true
	}
	for _, name := range required {
		if !seen[name] {
			t.Fatalf("missing tool probe %s", name)
		}
	}
	for _, name := range []string{"chrome", "chromium", "firefox", "edge"} {
		found := false
		for _, spec := range systemBrowserSpecs {
			found = found || spec.Name == name && len(spec.Paths) > 0
		}
		if !found {
			t.Fatalf("missing system browser %s", name)
		}
	}
}

func TestImageReceiptProbeContentCompatibility(t *testing.T) {
	digest := strings.Repeat("a", 64)
	type legacyReceipt struct {
		BuildRef, MarkerSHA256, RootFSSHA256, KernelSHA256, GuestAgentSHA256 string
		SizeBytes                                                            int64
		MeasuredTools                                                        []ImageTool
		Distribution, DistributionVersion, Libc, GuestKernel, ProbeSHA256    string
		ColdBoots                                                            int
		VerifiedAt                                                           time.Time
		NodePNPM                                                             bool
		KernelSizeBytes                                                      int64 `json:",omitempty"`
	}
	base := ImageReceipt{
		BuildRef: "sha256:" + digest, MarkerSHA256: digest, RootFSSHA256: digest, KernelSHA256: digest, GuestAgentSHA256: digest,
		SizeBytes: 2, ColdBoots: 2, Distribution: "fixture", DistributionVersion: "1", Libc: "glibc", GuestKernel: "6.1",
	}
	legacyJSON, err := json.Marshal(legacyReceipt{
		BuildRef: base.BuildRef, MarkerSHA256: base.MarkerSHA256, RootFSSHA256: base.RootFSSHA256, KernelSHA256: base.KernelSHA256,
		GuestAgentSHA256: base.GuestAgentSHA256, SizeBytes: base.SizeBytes, Distribution: base.Distribution,
		DistributionVersion: base.DistributionVersion, Libc: base.Libc, GuestKernel: base.GuestKernel, ColdBoots: base.ColdBoots,
	})
	if err != nil {
		t.Fatal(err)
	}
	currentJSON, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if string(legacyJSON) != string(currentJSON) {
		t.Fatalf("legacy receipt encoding changed: %s != %s", currentJSON, legacyJSON)
	}
	var decoded ImageReceipt
	if err := json.Unmarshal(legacyJSON, &decoded); err != nil || decoded.Desktop != nil || decoded.Browsers != nil {
		t.Fatalf("legacy receipt did not decode as undetected: %+v %v", decoded, err)
	}

	newReceipt := base
	newReceipt.Desktop = &ImageDesktop{Available: false, Environments: []string{}, DisplayServers: []string{}}
	newReceipt.Browsers = &ImageBrowsers{Supported: true, Items: []ImageBrowser{{Name: "chromium", Source: "system", Version: "141.0.7390.122", Executable: "/usr/bin/chromium"}}}
	if imageDigest(newReceipt) == imageDigest(base) {
		t.Fatal("new probe content did not change the receipt digest")
	}
	noDesktop := base
	noDesktop.Browsers = newReceipt.Browsers
	if imageDigest(noDesktop) == imageDigest(base) {
		t.Fatal("browsers did not participate in the receipt digest")
	}
	noBrowsers := base
	noBrowsers.Desktop = newReceipt.Desktop
	if imageDigest(noBrowsers) == imageDigest(base) {
		t.Fatal("desktop did not participate in the receipt digest")
	}
	encoded, err := json.Marshal(newReceipt)
	if err != nil || !strings.Contains(string(encoded), `"Desktop":{"available":false,"environments":[],"display_servers":[]}`) ||
		!strings.Contains(string(encoded), `"Browsers":{"supported":true,"items":[`) {
		t.Fatalf("new receipt JSON: %s %v", encoded, err)
	}

	// Sealed receipts must remain readable for old records, validate new
	// content, and reject tampering with either new field.
	n := Native{cfg: NativeConfig{Root: t.TempDir(), ImageFactory: &NativeImageConfig{TenantID: "studio", GuestAgentSHA256: digest}, Kernel: NativeAsset{SHA256: digest}}, fingerprint: digest, build: "sha256:" + digest}
	job := "vmimg_probe"
	dir := filepath.Join(n.imagesDir(), job)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "root.ext4"), []byte("ok"), 0400); err != nil {
		t.Fatal(err)
	}
	seal := func(r ImageReceipt) sealedImage {
		r.BuildRef = n.imageBuildRef(r)
		r.ProbeSHA256 = imageDigest(r)
		return sealedImage{TenantID: "studio", JobID: job, RequestDigest: imageDigest(ImageRequest{TenantID: "studio", JobID: job}), Host: n.fingerprint, Receipt: r}
	}

	old := base
	if err := saveSealedImage(dir, seal(old)); err != nil {
		t.Fatal(err)
	}
	if _, err := n.readImage(job); err != nil {
		t.Fatalf("legacy sealed receipt rejected: %v", err)
	}

	if err := saveSealedImage(dir, seal(newReceipt)); err != nil {
		t.Fatal(err)
	}
	if _, err := n.readImage(job); err != nil {
		t.Fatalf("new sealed receipt rejected: %v", err)
	}

	tamperedDesktop := seal(newReceipt)
	tamperedDesktop.Receipt.Desktop.Available = true
	if err := saveSealedImage(dir, tamperedDesktop); err != nil {
		t.Fatal(err)
	}
	if _, err := n.readImage(job); err == nil {
		t.Fatal("tampered desktop digest accepted")
	}

	tamperedBrowsers := seal(newReceipt)
	tamperedBrowsers.Receipt.Browsers.Items[0].Version = "999.0.0.0"
	if err := saveSealedImage(dir, tamperedBrowsers); err != nil {
		t.Fatal(err)
	}
	if _, err := n.readImage(job); err == nil {
		t.Fatal("tampered browser digest accepted")
	}
}
