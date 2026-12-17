//go:build linux && amd64

package runtime

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Values are retained only from commands with a known executable, fixed
// arguments, version grammar and successful exit. No package-controlled output
// enters host logs or API values without parsing.
var releaseValue = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$")

type imageToolCheck struct {
	name, path string
	args       []string
}

var imageChecks = []imageToolCheck{
	{"busybox", "/bin/busybox", nil},
	{"go", "/usr/local/go/bin/go", []string{"version"}},
	{"go", "/usr/bin/go", []string{"version"}},
	{"python3", "/usr/bin/python3", []string{"--version"}},
	{"python3", "/usr/local/bin/python3", []string{"--version"}},
	{"node", "/usr/bin/node", []string{"--version"}},
	{"pnpm", "/usr/bin/pnpm", []string{"--version"}},
	{"git", "/usr/bin/git", []string{"--version"}},
	{"npm", "/usr/bin/npm", []string{"--version"}},
	{"npm", "/usr/local/bin/npm", []string{"--version"}},
	{"pip3", "/usr/bin/pip3", []string{"--version"}},
	{"pip3", "/usr/local/bin/pip3", []string{"--version"}},
	{"php", "/usr/bin/php", []string{"--version"}},
	{"php", "/usr/local/bin/php", []string{"--version"}},
	{"ruby", "/usr/bin/ruby", []string{"--version"}},
	{"ruby", "/usr/local/bin/ruby", []string{"--version"}},
	{"java", "/usr/bin/java", []string{"-version"}},
	{"java", "/usr/local/bin/java", []string{"-version"}},
	{"rustc", "/usr/bin/rustc", []string{"--version"}},
	{"rustc", "/usr/local/bin/rustc", []string{"--version"}},
	{"rustc", "/usr/local/cargo/bin/rustc", []string{"--version"}},
	{"cargo", "/usr/bin/cargo", []string{"--version"}},
	{"cargo", "/usr/local/bin/cargo", []string{"--version"}},
	{"cargo", "/usr/local/cargo/bin/cargo", []string{"--version"}},
	{"dotnet", "/usr/bin/dotnet", []string{"--version"}},
	{"dotnet", "/usr/local/bin/dotnet", []string{"--version"}},
	{"dotnet", "/usr/share/dotnet/dotnet", []string{"--version"}},
	{"perl", "/usr/bin/perl", []string{"-v"}},
	{"perl", "/usr/local/bin/perl", []string{"-v"}},
	{"gcc", "/usr/bin/gcc", []string{"--version"}},
	{"gcc", "/usr/local/bin/gcc", []string{"--version"}},
	{"g++", "/usr/bin/g++", []string{"--version"}},
	{"g++", "/usr/local/bin/g++", []string{"--version"}},
	{"clang", "/usr/bin/clang", []string{"--version"}},
	{"clang", "/usr/local/bin/clang", []string{"--version"}},
	{"clang++", "/usr/bin/clang++", []string{"--version"}},
	{"clang++", "/usr/local/bin/clang++", []string{"--version"}},
	{"make", "/usr/bin/make", []string{"--version"}},
	{"make", "/usr/local/bin/make", []string{"--version"}},
	{"cmake", "/usr/bin/cmake", []string{"--version"}},
	{"cmake", "/usr/local/bin/cmake", []string{"--version"}},
	{"ninja", "/usr/bin/ninja", []string{"--version"}},
	{"ninja", "/usr/local/bin/ninja", []string{"--version"}},
	{"gdb", "/usr/bin/gdb", []string{"--version"}},
	{"gdb", "/usr/local/bin/gdb", []string{"--version"}},
	{"curl", "/usr/bin/curl", []string{"--version"}},
	{"curl", "/usr/local/bin/curl", []string{"--version"}},
	{"wget", "/usr/bin/wget", []string{"--version"}},
	{"wget", "/usr/local/bin/wget", []string{"--version"}},
	{"openssl", "/usr/bin/openssl", []string{"version"}},
	{"openssl", "/usr/local/bin/openssl", []string{"version"}},
	{"ssh", "/usr/bin/ssh", []string{"-V"}},
	{"ssh", "/usr/local/bin/ssh", []string{"-V"}},
	{"tar", "/usr/bin/tar", []string{"--version"}},
	{"tar", "/usr/local/bin/tar", []string{"--version"}},
	{"jq", "/usr/bin/jq", []string{"--version"}},
	{"jq", "/usr/local/bin/jq", []string{"--version"}},
	{"dnf", "/usr/bin/dnf", []string{"--version"}},
	{"dnf", "/usr/local/bin/dnf", []string{"--version"}},
	{"apt-get", "/usr/bin/apt-get", []string{"--version"}},
	{"apt-get", "/usr/local/bin/apt-get", []string{"--version"}},
	{"apk", "/sbin/apk", []string{"--version"}},
	{"apk", "/usr/sbin/apk", []string{"--version"}},
	{"apk", "/usr/bin/apk", []string{"--version"}},
	{"zypper", "/usr/bin/zypper", []string{"--version"}},
	{"zypper", "/usr/sbin/zypper", []string{"--version"}},
}

func (n *Native) verifyImage(ctx context.Context, dir string, rec ImageReceipt) (ImageReceipt, error) {
	rec.ColdBoots = 0
	rec.ProbeSHA256 = ""
	rec.VerifiedAt = time.Time{}
	for i := 0; i < 2; i++ {
		if !n.roomForImages(rec.SizeBytes + 768<<20) {
			return rec, imageCapacity()
		}
		measured, e := n.coldImage(ctx, dir, rec)
		if e != nil {
			return rec, e
		}
		if i == 1 && imageDigest(measured) != imageDigest(rec) {
			return rec, nativeProblem("IMAGE_PROBE_CHANGED", "The measured installation changed between clean cold boots.", 409)
		}
		rec = measured
		rec.ColdBoots++
	}
	rec.VerifiedAt = time.Now().UTC()
	rec.ProbeSHA256 = imageDigest(rec)
	return rec, nil
}

func (n *Native) coldImage(parent context.Context, dir string, rec ImageReceipt) (out ImageReceipt, err error) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Minute)
	defer cancel()
	image := n.sealedRevision(dir, rec)
	key := imageKey()
	ref := Ref{ID: key, CreationKey: key}
	limits := n.limitsSnapshot()
	_, err = n.createImage(ctx, CreateRequest{BuildRef: image.build, CreationKey: key, Timeout: 2 * time.Minute, CPUCount: 1, MemoryMB: min(512, limits.MaxMemoryMB)}, n.cfg.Scratch, image, true)
	if err != nil {
		return out, err
	}
	defer func() {
		if err != nil {
			if e := n.cleanupImageVM(ref); e != nil {
				err = e
			}
		}
	}()
	probe, stop := context.WithTimeout(ctx, 30*time.Second)
	ready, err := n.Probe(probe, ref, image.marker)
	stop()
	if err != nil {
		return out, err
	}
	if !ready.GuestAgentReady || !ready.BuildVerified || ready.GuestAgentSHA256 != rec.GuestAgentSHA256 || !releaseValue.MatchString(strings.TrimSuffix(ready.GuestKernel, "+")) {
		return out, nativeProblem("IMAGE_AGENT_MISMATCH", "The booted image did not report the expected Guest Agent.", 422)
	}
	rec.GuestKernel = ready.GuestKernel
	probeEnv := map[string]string{
		"HOME": "/sys/runisle-probe", "XDG_CONFIG_HOME": "/sys/runisle-probe",
		"XDG_CACHE_HOME": "/sys/runisle-probe", "XDG_DATA_HOME": "/sys/runisle-probe",
		"XDG_STATE_HOME": "/sys/runisle-probe", "GOTOOLCHAIN": "local", "LANG": "C",
		"GOENV": "off", "GOWORK": "off", "DOTNET_CLI_TELEMETRY_OPTOUT": "1", "DOTNET_NOLOGO": "1",
	}
	execCommand := func(executable string, args ...string) (Exit, bool) {
		result, e := n.Exec(ctx, ref, Command{Executable: executable, Args: args, Directory: "/workspace", Tag: imageKey(), Timeout: 3 * time.Second, Env: probeEnv})
		if e != nil || result.Code != 0 || result.Truncated || result.Cancelled || result.TimedOut || len(result.Stdout) > 16384 || len(result.Stderr) > 16384 {
			return Exit{}, false
		}
		return result, true
	}
	run := func(executable string, args ...string) string {
		result, ok := execCommand(executable, args...)
		if !ok {
			return ""
		}
		return strings.TrimSpace(result.Stdout)
	}
	versionRun := func(executable string, args ...string) (string, string, bool) {
		result, ok := execCommand(executable, args...)
		if !ok {
			return "", "", false
		}
		return strings.TrimSpace(result.Stdout), strings.TrimSpace(result.Stderr), true
	}
	probePresent := func(paths []string, executable bool) map[string]bool {
		result := map[string]bool{}
		if len(paths) == 0 {
			return result
		}
		script := `for p do if [ -e "$p" ]; then printf '%s\n' "$p"; fi; done; exit 0`
		if executable {
			script = `for p do if [ -f "$p" ] && [ -x "$p" ]; then printf '%s\n' "$p"; fi; done; exit 0`
		}
		exit, ok := execCommand("/bin/sh", append([]string{"-ec", script, "runisle-probe"}, paths...)...)
		if !ok {
			exit, ok = execCommand("/bin/busybox", append([]string{"sh", "-ec", script, "runisle-probe"}, paths...)...)
		}
		if !ok {
			return result
		}
		allowed := make(map[string]bool, len(paths))
		for _, item := range paths {
			allowed[item] = true
		}
		for _, line := range strings.Split(exit.Stdout, "\n") {
			line = strings.TrimSuffix(line, "\r")
			if allowed[line] {
				result[line] = true
			}
		}
		return result
	}
	listDirectory := func(dir string) []string {
		exit, ok := execCommand("/bin/ls", "-1", dir)
		if !ok {
			exit, ok = execCommand("/bin/busybox", "ls", "-1", dir)
		}
		if !ok {
			return nil
		}
		entries := []string{}
		for _, line := range strings.Split(exit.Stdout, "\n") {
			line = strings.TrimSuffix(line, "\r")
			if line != "" {
				entries = append(entries, line)
			}
		}
		return entries
	}
	// Leave a canary on the scratch drive. A second boot must never see it.
	smoke := "test ! -e /workspace/.ri-image-test && echo clean > /workspace/.ri-image-test && test ! -w /usr && echo ok"
	ok := run("/bin/sh", "-ec", smoke)
	if ok == "" {
		ok = run("/bin/busybox", "sh", "-ec", smoke)
	}
	if ok != "ok" {
		return out, nativeProblem("IMAGE_SMOKE_FAILED", "Guest command or scratch isolation check failed.", 422)
	}
	arch := run("/usr/bin/uname", "-m")
	if arch == "" {
		arch = run("/bin/busybox", "uname", "-m")
	}
	if arch != "x86_64" {
		return out, nativeProblem("IMAGE_PLATFORM_MISMATCH", "The booted image could not confirm Linux x86_64.", 422)
	}
	rec.MeasuredTools = []ImageTool{}
	resolvedPaths := map[string]string{}
	for _, spec := range imageChecks {
		stdout, stderr, ok := versionRun(spec.path, spec.args...)
		if !ok {
			continue
		}
		version := parseProbeToolVersion(spec.name, stdout, stderr)
		if version == "" {
			continue
		}
		resolved, seen := resolvedPaths[spec.name]
		if !seen {
			resolved = run("/bin/busybox", "which", spec.name)
			if resolved == "" {
				resolved = run("/usr/bin/which", spec.name)
			}
			resolvedPaths[spec.name] = resolved
		}
		rec.MeasuredTools = append(rec.MeasuredTools, ImageTool{Name: spec.name, Executable: spec.path, Version: version, Default: resolved == spec.path})
	}
	desktopPresent := probePresent(desktopProbePaths(), false)
	rec.Desktop = detectImageDesktop(func(path string) bool { return desktopPresent[path] })
	systemPresent := probePresent(systemBrowserProbePaths(), true)
	roots := append([]string{}, playwrightRoots...)
	homeNames := []string{}
	for _, name := range listDirectory("/home") {
		if validHomeDirectoryName(name) {
			homeNames = append(homeNames, name)
		}
	}
	sort.Strings(homeNames)
	if len(homeNames) > 16 {
		homeNames = homeNames[:16]
	}
	for _, name := range homeNames {
		roots = append(roots, "/home/"+name+"/.cache/ms-playwright")
	}
	playwrightEntries := map[string][]string{}
	for _, root := range roots {
		if entries := listDirectory(root); len(entries) > 0 {
			playwrightEntries[root] = entries
		}
	}
	bundles := collectPlaywrightBundles(roots, playwrightEntries)
	playwrightPresent := probePresent(playwrightBundleExecutablePaths(bundles), true)
	browserVersion := func(name, executable string) string {
		if name == "webkit" {
			return ""
		}
		stdout, stderr, ok := versionRun(executable, "--version")
		if !ok {
			return ""
		}
		return parseBrowserVersion(name, stdout, stderr)
	}
	systemBrowsers := detectSystemBrowsers(func(path string) bool { return systemPresent[path] }, browserVersion)
	playwrightBrowsers := selectPlaywrightBrowsers(bundles, func(path string) bool { return playwrightPresent[path] }, browserVersion)
	rec.Browsers = buildImageBrowsers(systemBrowsers, playwrightBrowsers)
	rec.Distribution, rec.DistributionVersion, rec.Libc = "", "", ""
	osRelease := run("/bin/cat", "/etc/os-release")
	if osRelease == "" {
		osRelease = run("/bin/busybox", "cat", "/etc/os-release")
	}
	for _, line := range strings.Split(osRelease, "\n") {
		key, val, _ := strings.Cut(line, "=")
		val = strings.Trim(val, "\"")
		if !releaseValue.MatchString(val) {
			continue
		}
		if key == "ID" {
			rec.Distribution = val
		}
		if key == "VERSION_ID" {
			rec.DistributionVersion = val
		}
	}
	if strings.HasPrefix(run("/usr/bin/getconf", "GNU_LIBC_VERSION"), "glibc ") {
		rec.Libc = "glibc"
	}
	if err = n.GracefulStop(ctx, ref); err != nil {
		return out, err
	}
	return rec, nil
}
