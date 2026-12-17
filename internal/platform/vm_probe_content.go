package platform

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"runisle/internal/runtime"
)

type VMDesktop struct {
	Available      bool     `json:"available"`
	Environments   []string `json:"environments"`
	DisplayServers []string `json:"display_servers"`
}

type VMBrowser struct {
	Name           string `json:"name"`
	Source         string `json:"source"`
	Version        string `json:"version,omitempty"`
	BundleRevision string `json:"bundle_revision,omitempty"`
	Executable     string `json:"executable_path"`
}

type VMBrowserSupport struct {
	Supported bool        `json:"supported"`
	Items     []VMBrowser `json:"items"`
}

// MetadataBrowser drops the management-only executable path before a browser
// entry is placed in the shared VMMetadata projection.
type MetadataBrowser struct {
	Name           string `json:"name"`
	Source         string `json:"source"`
	Version        string `json:"version,omitempty"`
	BundleRevision string `json:"bundle_revision,omitempty"`
}

type MetadataBrowserSupport struct {
	Supported bool              `json:"supported"`
	Items     []MetadataBrowser `json:"items"`
}

const (
	maxVMBrowserItems   = 32
	maxVMExecutableSize = 4096
)

var (
	vmProbeVersionPattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+){0,3}(?:_[0-9]+|p[0-9]+|[-+][0-9A-Za-z]+(?:\.[0-9A-Za-z]+)*)?$`)
	vmBundleRevision      = regexp.MustCompile(`^[0-9]{1,16}$`)

	vmDesktopEnvironments   = []string{"gnome", "kde", "xfce", "lxde", "mate", "cinnamon", "budgie", "sway", "i3", "openbox"}
	vmDesktopDisplayServers = []string{"x11", "wayland"}
	vmBrowserNames          = []string{"chrome", "chromium", "chromium-headless-shell", "firefox", "webkit", "edge"}
	vmBrowserSources        = []string{"system", "playwright"}
)

func validVMDesktopValues(environments, displayServers []string) bool {
	if environments == nil || displayServers == nil || len(environments) > len(vmDesktopEnvironments) || len(displayServers) > len(vmDesktopDisplayServers) {
		return false
	}
	seen := map[string]bool{}
	for _, value := range environments {
		if !slices.Contains(vmDesktopEnvironments, value) || seen[value] {
			return false
		}
		seen[value] = true
	}
	seen = map[string]bool{}
	for _, value := range displayServers {
		if !slices.Contains(vmDesktopDisplayServers, value) || seen[value] {
			return false
		}
		seen[value] = true
	}
	return true
}

func validVMDesktop(desktop *runtime.ImageDesktop) bool {
	if desktop == nil {
		return true
	}
	return validVMDesktopValues(desktop.Environments, desktop.DisplayServers)
}

func validStoredVMDesktop(desktop *VMDesktop) bool {
	if desktop == nil {
		return true
	}
	return validVMDesktopValues(desktop.Environments, desktop.DisplayServers)
}

func validVMExecutablePath(value string) bool {
	return value != "" && value != "/" && len(value) <= maxVMExecutableSize &&
		!strings.ContainsAny(value, "\x00\r\n") && path.IsAbs(value) && path.Clean(value) == value
}

func validVMBrowserFields(name, source, version, revision, executable string) bool {
	if !slices.Contains(vmBrowserNames, name) || !slices.Contains(vmBrowserSources, source) {
		return false
	}
	if version != "" && (len(version) > 64 || !vmProbeVersionPattern.MatchString(version)) {
		return false
	}
	if revision != "" && !vmBundleRevision.MatchString(revision) {
		return false
	}
	return validVMExecutablePath(executable)
}

func validVMImageBrowsers(browsers *runtime.ImageBrowsers) bool {
	if browsers == nil {
		return true
	}
	if browsers.Items == nil || browsers.Supported != (len(browsers.Items) > 0) || len(browsers.Items) > maxVMBrowserItems {
		return false
	}
	for _, item := range browsers.Items {
		if !validVMBrowserFields(item.Name, item.Source, item.Version, item.BundleRevision, item.Executable) {
			return false
		}
	}
	return true
}

func validStoredVMBrowsers(browsers *VMBrowserSupport) bool {
	if browsers == nil {
		return true
	}
	if browsers.Items == nil || browsers.Supported != (len(browsers.Items) > 0) || len(browsers.Items) > maxVMBrowserItems {
		return false
	}
	for _, item := range browsers.Items {
		if !validVMBrowserFields(item.Name, item.Source, item.Version, item.BundleRevision, item.Executable) {
			return false
		}
	}
	return true
}

func imageDesktopToVM(desktop *runtime.ImageDesktop) *VMDesktop {
	if desktop == nil {
		return nil
	}
	return &VMDesktop{
		Available:      desktop.Available,
		Environments:   append([]string{}, desktop.Environments...),
		DisplayServers: append([]string{}, desktop.DisplayServers...),
	}
}

func imageBrowsersToVM(browsers *runtime.ImageBrowsers) *VMBrowserSupport {
	if browsers == nil {
		return nil
	}
	items := make([]VMBrowser, 0, len(browsers.Items))
	for _, item := range browsers.Items {
		items = append(items, VMBrowser{
			Name: item.Name, Source: item.Source, Version: item.Version,
			BundleRevision: item.BundleRevision, Executable: item.Executable,
		})
	}
	return &VMBrowserSupport{Supported: browsers.Supported, Items: items}
}

func metadataBrowserSupport(browsers *runtime.ImageBrowsers) *MetadataBrowserSupport {
	if browsers == nil {
		return nil
	}
	items := make([]MetadataBrowser, 0, len(browsers.Items))
	for _, item := range browsers.Items {
		items = append(items, MetadataBrowser{
			Name: item.Name, Source: item.Source, Version: item.Version, BundleRevision: item.BundleRevision,
		})
	}
	return &MetadataBrowserSupport{Supported: browsers.Supported, Items: items}
}

func sameVMDesktop(stored *VMDesktop, receipt *runtime.ImageDesktop) bool {
	if stored == nil || receipt == nil {
		return stored == nil && receipt == nil
	}
	return stored.Available == receipt.Available &&
		slices.Equal(stored.Environments, receipt.Environments) &&
		slices.Equal(stored.DisplayServers, receipt.DisplayServers)
}

func sameVMBrowsers(stored *VMBrowserSupport, receipt *runtime.ImageBrowsers) bool {
	if stored == nil || receipt == nil {
		return stored == nil && receipt == nil
	}
	if stored.Supported != receipt.Supported || len(stored.Items) != len(receipt.Items) {
		return false
	}
	for i := range stored.Items {
		left, right := stored.Items[i], receipt.Items[i]
		if left.Name != right.Name || left.Source != right.Source || left.Version != right.Version ||
			left.BundleRevision != right.BundleRevision || left.Executable != right.Executable {
			return false
		}
	}
	return true
}

func (v VMImage) matchesReceiptProbeContent(r *runtime.ImageReceipt) bool {
	if !validStoredVMDesktop(v.Desktop) || !validStoredVMBrowsers(v.Browsers) ||
		!validVMDesktop(r.Desktop) || !validVMImageBrowsers(r.Browsers) {
		return false
	}
	return sameVMDesktop(v.Desktop, r.Desktop) && sameVMBrowsers(v.Browsers, r.Browsers)
}
