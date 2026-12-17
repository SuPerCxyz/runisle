//go:build linux && amd64

package runtime

import (
	"path"
	"regexp"
	"sort"
	"strings"
)

// Versions are never copied from guest output verbatim. Each parser has a
// fixed line grammar and the captured version must also match this bounded
// whitelist, shared by the API metadata validator.
var probeVersionPattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+){0,3}(?:_[0-9]+|p[0-9]+|[-+][0-9A-Za-z]+(?:\.[0-9A-Za-z]+)*)?$`)

var (
	javaVersionLine   = regexp.MustCompile(`^(?:openjdk|java) version "([0-9][0-9A-Za-z._+-]{0,63})"(?: .*)?$`)
	perlVersionLine   = regexp.MustCompile(`^This is perl 5, version [0-9]+, subversion [0-9]+ \(v([0-9][0-9A-Za-z._+-]{0,63})\)(?: .*)?$`)
	gccVersionLine    = regexp.MustCompile(`^gcc \([^()\r\n]{1,128}\) ([0-9][0-9A-Za-z._+-]{0,63})(?: .*)?$`)
	gxxVersionLine    = regexp.MustCompile(`^g\+\+ \([^()\r\n]{1,128}\) ([0-9][0-9A-Za-z._+-]{0,63})(?: .*)?$`)
	clangVersionLine  = regexp.MustCompile(`^(?:(?:Ubuntu|Debian) )?clang version ([0-9][0-9A-Za-z._+-]{0,63})(?: .*)?$`)
	makeVersionLine   = regexp.MustCompile(`^GNU Make ([0-9][0-9A-Za-z._+-]{0,63})(?: .*)?$`)
	cmakeVersionLine  = regexp.MustCompile(`^cmake version ([0-9][0-9A-Za-z._+-]{0,63})(?: .*)?$`)
	gdbVersionLine    = regexp.MustCompile(`^GNU gdb \([^()\r\n]{1,128}\) (?:[^0-9\r\n]{1,64} )?([0-9][0-9A-Za-z._+-]{0,63})(?: .*)?$`)
	wgetVersionLine   = regexp.MustCompile(`^GNU Wget ([0-9][0-9A-Za-z._+-]{0,63})(?: .*)?$`)
	opensslVersion    = regexp.MustCompile(`^OpenSSL ([0-9][0-9A-Za-z._+-]{0,63})(?: .*)?$`)
	sshVersionLine    = regexp.MustCompile(`^OpenSSH_([0-9][0-9A-Za-z._+-]{0,63})(?:[ ,].*)?$`)
	tarVersionLine    = regexp.MustCompile(`^tar \(GNU tar\) ([0-9][0-9A-Za-z._+-]{0,63})(?: .*)?$`)
	jqVersionLine     = regexp.MustCompile(`^jq-([0-9][0-9A-Za-z._+-]{0,63})$`)
	apkVersionLine    = regexp.MustCompile(`^apk-tools ([0-9][0-9A-Za-z._+-]{0,63})(?:,.*)?$`)
	playwrightDigits  = regexp.MustCompile(`^[0-9]{1,16}$`)
	homeDirectoryName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)
)

func validProbeVersion(version string) string {
	if len(version) == 0 || len(version) > 64 || !probeVersionPattern.MatchString(version) {
		return ""
	}
	return version
}

func probeOutputLines(stdout, stderr string) []string {
	lines := []string{}
	for _, text := range []string{stdout, stderr} {
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || len(line) > 1024 {
				continue
			}
			lines = append(lines, line)
			if len(lines) >= 128 {
				return lines
			}
		}
	}
	return lines
}

func regexVersion(line string, pattern *regexp.Regexp) string {
	match := pattern.FindStringSubmatch(line)
	if len(match) != 2 {
		return ""
	}
	return validProbeVersion(match[1])
}

func singleVersionField(line string) string {
	fields := strings.Fields(line)
	if len(fields) != 1 {
		return ""
	}
	return validProbeVersion(fields[0])
}

func parseProbeToolVersion(name, stdout, stderr string) string {
	for _, line := range probeOutputLines(stdout, stderr) {
		if version := parseProbeToolLine(name, line); version != "" {
			return version
		}
	}
	return ""
}

func parseProbeToolLine(name, line string) string {
	fields := strings.Fields(line)
	switch name {
	case "busybox":
		if len(fields) >= 2 && fields[0] == "BusyBox" && strings.HasPrefix(fields[1], "v") {
			return validProbeVersion(strings.TrimPrefix(fields[1], "v"))
		}
	case "go":
		if len(fields) >= 3 && fields[0] == "go" && fields[1] == "version" && strings.HasPrefix(fields[2], "go") {
			return validProbeVersion(strings.TrimPrefix(fields[2], "go"))
		}
	case "python3":
		if len(fields) >= 2 && fields[0] == "Python" {
			return validProbeVersion(fields[1])
		}
	case "node":
		if len(fields) == 1 && strings.HasPrefix(fields[0], "v") {
			return validProbeVersion(strings.TrimPrefix(fields[0], "v"))
		}
	case "pnpm", "npm", "dotnet", "ninja", "dnf":
		return singleVersionField(line)
	case "git":
		if len(fields) >= 3 && fields[0] == "git" && fields[1] == "version" {
			return validProbeVersion(fields[2])
		}
	case "pip3":
		if len(fields) >= 2 && fields[0] == "pip" {
			return validProbeVersion(fields[1])
		}
	case "php":
		if len(fields) >= 2 && fields[0] == "PHP" {
			return validProbeVersion(fields[1])
		}
	case "ruby":
		if len(fields) >= 2 && fields[0] == "ruby" {
			return validProbeVersion(fields[1])
		}
		if len(fields) == 1 {
			return validProbeVersion(strings.TrimPrefix(fields[0], "v"))
		}
	case "java":
		return regexVersion(line, javaVersionLine)
	case "rustc":
		if len(fields) >= 2 && fields[0] == "rustc" {
			return validProbeVersion(fields[1])
		}
	case "cargo":
		if len(fields) >= 2 && fields[0] == "cargo" {
			return validProbeVersion(fields[1])
		}
	case "perl":
		if version := regexVersion(line, perlVersionLine); version != "" {
			return version
		}
		if len(fields) == 1 {
			return validProbeVersion(strings.TrimPrefix(fields[0], "v"))
		}
	case "gcc":
		return regexVersion(line, gccVersionLine)
	case "g++":
		return regexVersion(line, gxxVersionLine)
	case "clang", "clang++":
		return regexVersion(line, clangVersionLine)
	case "make":
		return regexVersion(line, makeVersionLine)
	case "cmake":
		return regexVersion(line, cmakeVersionLine)
	case "gdb":
		return regexVersion(line, gdbVersionLine)
	case "curl":
		if len(fields) >= 2 && fields[0] == "curl" {
			return validProbeVersion(fields[1])
		}
	case "wget":
		return regexVersion(line, wgetVersionLine)
	case "openssl":
		return regexVersion(line, opensslVersion)
	case "ssh":
		return regexVersion(line, sshVersionLine)
	case "tar":
		return regexVersion(line, tarVersionLine)
	case "jq":
		return regexVersion(line, jqVersionLine)
	case "apt-get":
		if len(fields) >= 2 && fields[0] == "apt" {
			return validProbeVersion(fields[1])
		}
	case "apk":
		return regexVersion(line, apkVersionLine)
	case "zypper":
		if len(fields) >= 2 && fields[0] == "zypper" {
			return validProbeVersion(fields[1])
		}
	}
	return ""
}

func parseBrowserVersion(name, stdout, stderr string) string {
	var prefixes []string
	switch name {
	case "chrome":
		prefixes = []string{"Google Chrome "}
	case "chromium":
		prefixes = []string{"Chromium "}
	case "chromium-headless-shell":
		prefixes = []string{"Chromium ", "Google Chrome Headless Shell ", "HeadlessChrome/"}
	case "firefox":
		prefixes = []string{"Mozilla Firefox ", "Firefox "}
	case "edge":
		prefixes = []string{"Microsoft Edge "}
	default:
		return ""
	}
	for _, line := range probeOutputLines(stdout, stderr) {
		for _, prefix := range prefixes {
			if !strings.HasPrefix(line, prefix) {
				continue
			}
			fields := strings.Fields(strings.TrimSpace(strings.TrimPrefix(line, prefix)))
			if len(fields) == 0 {
				continue
			}
			if version := validProbeVersion(fields[0]); version != "" {
				return version
			}
		}
	}
	return ""
}

type desktopEnvironmentSpec struct {
	ID    string
	Paths []string
}

var desktopEnvironmentSpecs = []desktopEnvironmentSpec{
	{"gnome", []string{
		"/usr/bin/gnome-shell", "/usr/bin/gnome-session",
		"/usr/share/xsessions/gnome.desktop", "/usr/share/xsessions/gnome-xorg.desktop",
		"/usr/share/wayland-sessions/gnome.desktop", "/usr/share/wayland-sessions/gnome-wayland.desktop",
	}},
	{"kde", []string{
		"/usr/bin/startplasma-x11", "/usr/bin/startplasma-wayland", "/usr/bin/plasmashell", "/usr/bin/startkde",
		"/usr/share/xsessions/plasma.desktop", "/usr/share/wayland-sessions/plasma.desktop",
	}},
	{"xfce", []string{"/usr/bin/xfce4-session", "/usr/bin/xfwm4", "/usr/share/xsessions/xfce.desktop"}},
	{"lxde", []string{"/usr/bin/startlxde", "/usr/bin/lxsession", "/usr/bin/lxpanel", "/usr/share/xsessions/lxde.desktop"}},
	{"mate", []string{"/usr/bin/mate-session", "/usr/bin/marco", "/usr/share/xsessions/mate.desktop"}},
	{"cinnamon", []string{
		"/usr/bin/cinnamon", "/usr/bin/cinnamon-session",
		"/usr/share/xsessions/cinnamon.desktop", "/usr/share/xsessions/cinnamon2d.desktop",
	}},
	{"budgie", []string{
		"/usr/bin/budgie-desktop", "/usr/bin/budgie-session", "/usr/bin/budgie-panel",
		"/usr/share/xsessions/budgie-desktop.desktop",
	}},
	{"sway", []string{"/usr/bin/sway", "/usr/share/wayland-sessions/sway.desktop"}},
	{"i3", []string{"/usr/bin/i3", "/usr/share/xsessions/i3.desktop"}},
	{"openbox", []string{"/usr/bin/openbox", "/usr/bin/openbox-session", "/usr/share/xsessions/openbox.desktop"}},
}

// Xvfb is deliberately absent: a virtual framebuffer is not a desktop.
var desktopDisplayEvidence = []struct {
	ID    string
	Paths []string
}{
	{"x11", []string{
		"/usr/bin/Xorg", "/usr/bin/X", "/usr/lib/xorg/Xorg", "/usr/lib/xorg/X",
		"/usr/share/xsessions/gnome.desktop", "/usr/share/xsessions/gnome-xorg.desktop",
		"/usr/share/xsessions/plasma.desktop", "/usr/share/xsessions/xfce.desktop",
		"/usr/share/xsessions/lxde.desktop", "/usr/share/xsessions/mate.desktop",
		"/usr/share/xsessions/cinnamon.desktop", "/usr/share/xsessions/cinnamon2d.desktop",
		"/usr/share/xsessions/budgie-desktop.desktop", "/usr/share/xsessions/i3.desktop",
		"/usr/share/xsessions/openbox.desktop",
	}},
	{"wayland", []string{
		"/usr/bin/weston", "/usr/bin/sway", "/usr/bin/gnome-shell", "/usr/bin/startplasma-wayland",
		"/usr/share/wayland-sessions/gnome.desktop", "/usr/share/wayland-sessions/gnome-wayland.desktop",
		"/usr/share/wayland-sessions/plasma.desktop", "/usr/share/wayland-sessions/sway.desktop",
		"/usr/share/wayland-sessions/weston.desktop",
	}},
}

func anyProbePath(has func(string) bool, paths []string) bool {
	for _, item := range paths {
		if has(item) {
			return true
		}
	}
	return false
}

func detectImageDesktop(has func(string) bool) *ImageDesktop {
	desktop := &ImageDesktop{Environments: []string{}, DisplayServers: []string{}}
	for _, spec := range desktopEnvironmentSpecs {
		if anyProbePath(has, spec.Paths) {
			desktop.Environments = append(desktop.Environments, spec.ID)
		}
	}
	for _, spec := range desktopDisplayEvidence {
		if anyProbePath(has, spec.Paths) {
			desktop.DisplayServers = append(desktop.DisplayServers, spec.ID)
		}
	}
	desktop.Available = len(desktop.Environments) > 0
	return desktop
}

func desktopProbePaths() []string {
	paths := []string{}
	for _, spec := range desktopEnvironmentSpecs {
		paths = append(paths, spec.Paths...)
	}
	for _, spec := range desktopDisplayEvidence {
		paths = append(paths, spec.Paths...)
	}
	return uniqueProbePaths(paths)
}

type systemBrowserSpec struct {
	Name  string
	Paths []string
}

var systemBrowserSpecs = []systemBrowserSpec{
	{"chrome", []string{"/usr/bin/google-chrome", "/usr/bin/google-chrome-stable", "/opt/google/chrome/chrome", "/usr/local/bin/google-chrome"}},
	{"chromium", []string{"/usr/bin/chromium", "/usr/bin/chromium-browser", "/usr/lib/chromium/chromium", "/usr/local/bin/chromium", "/snap/bin/chromium"}},
	{"firefox", []string{"/usr/bin/firefox", "/usr/bin/firefox-esr", "/usr/lib/firefox/firefox", "/opt/firefox/firefox", "/usr/local/bin/firefox", "/snap/bin/firefox"}},
	{"edge", []string{"/usr/bin/microsoft-edge", "/usr/bin/microsoft-edge-stable", "/opt/microsoft/msedge/msedge", "/usr/local/bin/microsoft-edge"}},
}

func systemBrowserProbePaths() []string {
	paths := []string{}
	for _, spec := range systemBrowserSpecs {
		paths = append(paths, spec.Paths...)
	}
	return uniqueProbePaths(paths)
}

func detectSystemBrowsers(has func(string) bool, version func(name, executable string) string) []ImageBrowser {
	items := []ImageBrowser{}
	for _, spec := range systemBrowserSpecs {
		for _, executable := range spec.Paths {
			if !has(executable) {
				continue
			}
			items = append(items, ImageBrowser{Name: spec.Name, Source: "system", Version: version(spec.Name, executable), Executable: executable})
			break
		}
	}
	return items
}

var playwrightRoots = []string{"/root/.cache/ms-playwright", "/ms-playwright", "/opt/ms-playwright"}

const (
	maxPlaywrightBundles = 32
	maxProbeBrowsers     = 32
)

var playwrightBundleSpecs = []struct {
	Prefix string
	Name   string
}{
	{"chromium_headless_shell-", "chromium-headless-shell"},
	{"chromium-", "chromium"},
	{"firefox-", "firefox"},
	{"webkit-", "webkit"},
}

var playwrightExecutablePaths = map[string][]string{
	"chromium":                {"chrome-linux/chrome", "chrome-linux64/chrome"},
	"chromium-headless-shell": {"chrome-linux/headless_shell", "chrome-linux64/headless_shell", "chrome-headless-shell-linux64/chrome-headless-shell"},
	"firefox":                 {"firefox/firefox"},
	"webkit":                  {"pw_run.sh", "minibrowser-gtk/MiniBrowser", "minibrowser-wpe/MiniBrowser"},
}

func parsePlaywrightBundle(entry string) (name, revision string, ok bool) {
	for _, spec := range playwrightBundleSpecs {
		rest, found := strings.CutPrefix(entry, spec.Prefix)
		if !found {
			continue
		}
		if !playwrightDigits.MatchString(rest) {
			return "", "", false
		}
		return spec.Name, rest, true
	}
	return "", "", false
}

type playwrightBundle struct {
	Root, Entry    string
	Name, Revision string
}

func collectPlaywrightBundles(roots []string, entries map[string][]string) []playwrightBundle {
	bundles := []playwrightBundle{}
	seenRoots := map[string]bool{}
	for _, root := range roots {
		if !path.IsAbs(root) || path.Clean(root) != root || seenRoots[root] {
			continue
		}
		seenRoots[root] = true
		names := append([]string{}, entries[root]...)
		sort.Strings(names)
		for _, entry := range names {
			name, revision, ok := parsePlaywrightBundle(entry)
			if !ok {
				continue
			}
			bundles = append(bundles, playwrightBundle{Root: root, Entry: entry, Name: name, Revision: revision})
			if len(bundles) >= maxPlaywrightBundles {
				return bundles
			}
		}
	}
	return bundles
}

func playwrightBundleExecutablePaths(bundles []playwrightBundle) []string {
	paths := []string{}
	seen := map[string]bool{}
	for _, bundle := range bundles {
		for _, relative := range playwrightExecutablePaths[bundle.Name] {
			candidate := path.Join(bundle.Root, bundle.Entry, relative)
			if !seen[candidate] {
				seen[candidate] = true
				paths = append(paths, candidate)
			}
		}
	}
	return paths
}

func selectPlaywrightBrowsers(bundles []playwrightBundle, has func(string) bool, version func(name, executable string) string) []ImageBrowser {
	items := []ImageBrowser{}
	seen := map[string]bool{}
	for _, bundle := range bundles {
		for _, relative := range playwrightExecutablePaths[bundle.Name] {
			executable := path.Join(bundle.Root, bundle.Entry, relative)
			if !has(executable) {
				continue
			}
			if !seen[executable] {
				seen[executable] = true
				items = append(items, ImageBrowser{
					Name: bundle.Name, Source: "playwright", Version: version(bundle.Name, executable),
					BundleRevision: bundle.Revision, Executable: executable,
				})
			}
			break
		}
		if len(items) >= maxProbeBrowsers {
			break
		}
	}
	return items
}

func buildImageBrowsers(system, playwrightBrowsers []ImageBrowser) *ImageBrowsers {
	items := []ImageBrowser{}
	items = append(items, system...)
	remaining := maxProbeBrowsers - len(items)
	if remaining < 0 {
		remaining = 0
	}
	if len(playwrightBrowsers) > remaining {
		playwrightBrowsers = playwrightBrowsers[:remaining]
	}
	items = append(items, playwrightBrowsers...)
	return &ImageBrowsers{Supported: len(items) > 0, Items: items}
}

func uniqueProbePaths(paths []string) []string {
	result := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, item := range paths {
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		result = append(result, item)
	}
	return result
}

func validHomeDirectoryName(name string) bool {
	return homeDirectoryName.MatchString(name)
}
