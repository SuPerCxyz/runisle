//go:build linux

package platform

import (
	"runisle/internal/runtime"
	"testing"
)

func TestTargetSessionUnaffectedByBrowserRunner(t *testing.T) {
	plain := RuntimeBinding{Provider: &runtime.NativeClient{}, CatalogArtifact: PinnedEnvironmentArtifact{Kind: "firecracker"}}
	image := environmentImageRecord{}
	if !targetSessionImage(plain, image) {
		t.Fatal("ordinary disabled-network guest not available")
	}
	for _, capability := range []string{"native_suite_runner", "browser:chromium", "native_browser_artifacts", "native_browser_origin"} {
		if targetSessionImage(plain, environmentImageRecord{Details: map[string]string{capability: "observed"}}) {
			t.Fatal("allowed dedicated test image", capability)
		}
	}
	plain.managedImage = true
	if targetSessionImage(plain, image) {
		t.Fatal("admitted separately controlled builder slot")
	}
	for _, origin := range []string{"https://example.test", "http://127.0.0.1:1023", "http://127.0.0.1:65536", "http://127.0.0.1:1111?extra", "http://127.0.0.1:1111/path", "http://127.0.0.1:03197"} {
		if isolatedTargetOrigin(origin) {
			t.Fatal("allowed unsupported target origin")
		}
	}
	if !isolatedTargetOrigin("http://127.0.0.1:3197") {
		t.Fatal("isolated origin rejected")
	}
}
