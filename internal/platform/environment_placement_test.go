package platform

import (
	"context"
	"testing"

	"runisle/internal/runtime"
)

type placementRuntime struct{ historyRuntimeFixture }

func (p *placementRuntime) ObserveNativeHost(context.Context) (runtime.NativeHostStatus, error) {
	return runtime.NativeHostStatus{}, nil
}

func TestSameNativeEnvironment(t *testing.T) {
	image := func(owner string) selectedRuntimeImage {
		provider := &placementRuntime{historyRuntimeFixture{identity: owner}}
		artifact := PinnedEnvironmentArtifact{Kind: "firecracker", GuestAgentDigest: "guest", RootFSDigest: "root", KernelDigest: "kernel", FirecrackerVersion: "1"}
		tool := selectedEnvironmentTool{Name: "go", Version: "1.25", Executable: "/usr/bin/go", ProbeArtifact: owner}
		data := environmentImageRevision{Artifact: artifact, Platform: EnvironmentPlatform{Architecture: "amd64", OS: "linux"},
			MeasuredTools: []measuredEnvironmentTool{{selectedEnvironmentTool: tool, Default: true, ProbeID: owner}}}
		return selectedRuntimeImage{Config: RuntimeBinding{TenantID: "tenant", InstanceID: owner, Provider: provider, BuildRef: "build", BuildMarkerSHA256: "marker", CatalogArtifact: artifact},
			Image: environmentImageRecord{RevisionData: data}, Tools: []selectedEnvironmentTool{tool}}
	}
	a := image("a")
	if !sameNativeEnvironment(a, image("b")) {
		t.Fatal("different proof handles must not obscure identical runtime inputs")
	}
	for name, change := range map[string]func(*selectedRuntimeImage){
		"owner_tenant": func(b *selectedRuntimeImage) { b.Config.TenantID = "other" },
		"build":        func(b *selectedRuntimeImage) { b.Config.BuildRef = "different" },
		"marker":       func(b *selectedRuntimeImage) { b.Config.BuildMarkerSHA256 = "different" },
		"policy":       func(b *selectedRuntimeImage) { b.Config.NativePlaywrightPolicy = "other" },
		"kernel":       func(b *selectedRuntimeImage) { b.Config.CatalogArtifact.KernelDigest = "different" },
		"guest":        func(b *selectedRuntimeImage) { b.Image.RevisionData.Artifact.GuestAgentDigest = "different" },
		"platform":     func(b *selectedRuntimeImage) { b.Image.RevisionData.Platform.Architecture = "arm64" },
		"default":      func(b *selectedRuntimeImage) { b.Image.RevisionData.MeasuredTools[0].Default = false },
		"version":      func(b *selectedRuntimeImage) { b.Image.RevisionData.MeasuredTools[0].Version = "1.24" },
		"path":         func(b *selectedRuntimeImage) { b.Tools[0].Executable = "/usr/local/bin/go" },
	} {
		t.Run(name, func(t *testing.T) {
			other := image("b")
			change(&other)
			if sameNativeEnvironment(a, other) {
				t.Fatal("inequivalent runtime was admitted")
			}
		})
	}
}
