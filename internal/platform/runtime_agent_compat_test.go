package platform

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"runisle/internal/runtime"
)

func TestTrustedImageAgentLegacyDigests(t *testing.T) {
	baseGuest := strings.Repeat("1", 64)
	newOutput := strings.Repeat("2", 64)
	oldGuest := strings.Repeat("3", 64)
	oldOutput := strings.Repeat("4", 64)
	unlisted := strings.Repeat("5", 64)
	cfg := RuntimeBinding{
		OutputAgentSHA256:       newOutput,
		LegacyGuestAgentSHA256:  []string{oldGuest, oldOutput},
		LegacyOutputAgentSHA256: []string{oldOutput},
		CatalogArtifact: PinnedEnvironmentArtifact{Kind: "firecracker",
			KernelDigest: "sha256:" + baseGuest, RootFSDigest: "sha256:" + baseGuest, GuestAgentDigest: "sha256:" + baseGuest},
	}
	for _, agent := range []string{baseGuest, newOutput, oldGuest, oldOutput} {
		if !cfg.trustedImageAgent(agent) {
			t.Fatalf("trusted agent rejected: %s", agent)
		}
	}
	for _, agent := range []string{unlisted, "", "*", strings.Repeat("A", 64), "sha256:" + oldGuest} {
		if cfg.trustedImageAgent(agent) {
			t.Fatalf("untrusted agent accepted: %q", agent)
		}
	}
	withoutLegacy := cfg
	withoutLegacy.LegacyGuestAgentSHA256, withoutLegacy.LegacyOutputAgentSHA256 = nil, nil
	if withoutLegacy.trustedImageAgent(oldGuest) || withoutLegacy.trustedImageAgent(oldOutput) {
		t.Fatal("legacy agent trusted without configuration")
	}
	if !withoutLegacy.trustedImageAgent(baseGuest) || !withoutLegacy.trustedImageAgent(newOutput) {
		t.Fatal("current agent rejected without legacy configuration")
	}
	outputOnly := RuntimeBinding{OutputAgentSHA256: newOutput, LegacyOutputAgentSHA256: []string{oldOutput}}
	if !outputOnly.trustedImageAgent(oldOutput) || !outputOnly.trustedOutputAgent(oldOutput) {
		t.Fatal("configured legacy output agent rejected")
	}
}

func TestExecutionOutputLegacyDigests(t *testing.T) {
	newOutput := strings.Repeat("2", 64)
	oldGuest := strings.Repeat("3", 64)
	oldOutput := strings.Repeat("4", 64)
	cfg := RuntimeBinding{
		OutputAgentSHA256:       newOutput,
		LegacyGuestAgentSHA256:  []string{oldGuest, oldOutput},
		LegacyOutputAgentSHA256: []string{oldOutput},
	}
	oldR2 := cfg
	oldR2.CatalogArtifact.GuestAgentDigest = "sha256:" + oldOutput
	if !oldR2.executionOutputEnabled() {
		t.Fatal("legacy r2 output agent did not enable streamed output")
	}
	oldR1 := cfg
	oldR1.CatalogArtifact.GuestAgentDigest = "sha256:" + oldGuest
	if !oldR1.trustedImageAgent(oldGuest) {
		t.Fatal("legacy r1 guest agent was not trusted")
	}
	if oldR1.executionOutputEnabled() {
		t.Fatal("non-output legacy guest agent enabled streamed output")
	}
	unconfigured := RuntimeBinding{OutputAgentSHA256: newOutput}
	unconfigured.CatalogArtifact.GuestAgentDigest = "sha256:" + strings.Repeat("9", 64)
	if unconfigured.trustedImageAgent(oldOutput) || unconfigured.executionOutputEnabled() {
		t.Fatal("legacy r2 output agent accepted without legacy configuration")
	}
	unconfigured.CatalogArtifact.GuestAgentDigest = "sha256:" + oldOutput
	if unconfigured.executionOutputEnabled() {
		t.Fatal("legacy r2 output agent enabled capture without legacy configuration")
	}
	current := RuntimeBinding{OutputAgentSHA256: newOutput}
	current.CatalogArtifact.GuestAgentDigest = "sha256:" + newOutput
	if !current.trustedImageAgent(newOutput) || !current.executionOutputEnabled() {
		t.Fatal("current output agent did not enable streamed output")
	}
	emptyCurrent := RuntimeBinding{LegacyOutputAgentSHA256: []string{oldOutput}}
	emptyCurrent.CatalogArtifact.GuestAgentDigest = "sha256:" + oldOutput
	if emptyCurrent.executionOutputEnabled() {
		t.Fatal("streamed output enabled without current output agent")
	}
	malformed := cfg
	malformed.CatalogArtifact.GuestAgentDigest = oldOutput
	if malformed.executionOutputEnabled() {
		t.Fatal("malformed catalog digest enabled streamed output")
	}
}

func TestValidProofAcceptsLegacyOutputAgent(t *testing.T) {
	newOutput := strings.Repeat("2", 64)
	oldOutput := strings.Repeat("4", 64)
	kernel := strings.Repeat("5", 64)
	digest := strings.Repeat("6", 64)
	now := time.Now().UTC()
	cfg := RuntimeBinding{
		OutputAgentSHA256:       newOutput,
		LegacyOutputAgentSHA256: []string{oldOutput},
		CatalogArtifact: PinnedEnvironmentArtifact{Kind: "firecracker",
			KernelDigest: "sha256:" + kernel, RootFSDigest: "sha256:" + digest, GuestAgentDigest: "sha256:" + digest},
	}
	v := vmRow{VMImage: VMImage{Kind: "base", State: "queued", Minimum: 1, KernelSource: "platform"}, reservation: 64}
	r := runtime.ImageReceipt{
		BuildRef: "sha256:" + digest, MarkerSHA256: digest, RootFSSHA256: digest, KernelSHA256: kernel, GuestAgentSHA256: oldOutput,
		ProbeSHA256: digest, SizeBytes: 16, GuestKernel: "6.1", ColdBoots: 2, VerifiedAt: now,
		Desktop: validProbeDesktop(), Browsers: validProbeBrowsers(),
	}
	if !v.validProof(cfg, r) {
		t.Fatal("legacy r2 proof rejected")
	}
	cfg.LegacyOutputAgentSHA256 = nil
	if v.validProof(cfg, r) {
		t.Fatal("legacy r2 proof accepted without configuration")
	}
}

func TestVMBindingPreservesLegacyAgentDigests(t *testing.T) {
	digest := strings.Repeat("a", 64)
	oldGuest, oldOutput := strings.Repeat("b", 64), strings.Repeat("c", 64)
	v := vmRow{VMImage: VMImage{ID: "vmimg_old"}, receipt: &runtime.ImageReceipt{
		BuildRef: "sha256:" + digest, MarkerSHA256: digest, RootFSSHA256: digest, KernelSHA256: digest,
		GuestAgentSHA256: oldOutput, SizeBytes: 2, KernelSizeBytes: 3,
	}}
	cfg := RuntimeBinding{TenantID: "studio", LegacyGuestAgentSHA256: []string{oldGuest}, LegacyOutputAgentSHA256: []string{oldOutput}}
	binding := v.binding(cfg)
	if len(binding.LegacyGuestAgentSHA256) != 1 || binding.LegacyGuestAgentSHA256[0] != oldGuest ||
		len(binding.LegacyOutputAgentSHA256) != 1 || binding.LegacyOutputAgentSHA256[0] != oldOutput {
		t.Fatalf("legacy digests lost in binding: %+v", binding)
	}
}

func TestConfigureRuntimeRejectsInvalidLegacyDigests(t *testing.T) {
	digest := strings.Repeat("a", 64)
	tooMany := make([]string, runtime.MaxLegacyAgentDigests+1)
	for i := range tooMany {
		tooMany[i] = strings.Repeat(string(rune('a'+i%6)), 64)
	}
	for name, binding := range map[string]RuntimeBinding{
		"guest-upper":     {LegacyGuestAgentSHA256: []string{strings.Repeat("A", 64)}},
		"guest-prefix":    {LegacyGuestAgentSHA256: []string{"sha256:" + digest}},
		"guest-empty":     {LegacyGuestAgentSHA256: []string{""}},
		"guest-comma":     {LegacyGuestAgentSHA256: []string{digest, ""}},
		"guest-wildcard":  {LegacyGuestAgentSHA256: []string{"*"}},
		"guest-too-many":  {LegacyGuestAgentSHA256: tooMany},
		"output-upper":    {LegacyOutputAgentSHA256: []string{strings.Repeat("B", 64)}},
		"output-too-many": {LegacyOutputAgentSHA256: tooMany},
	} {
		t.Run(name, func(t *testing.T) {
			err := (&Service{}).ConfigureRuntime(context.Background(), binding)
			var problem *Error
			if !errors.As(err, &problem) || problem.Code != "INVALID_ARGUMENT" || !strings.Contains(problem.Message, "legacy") {
				t.Fatalf("invalid legacy digest was not rejected: %v", err)
			}
		})
	}
	valid := RuntimeBinding{LegacyGuestAgentSHA256: []string{digest}, LegacyOutputAgentSHA256: []string{digest}}
	err := (&Service{}).ConfigureRuntime(context.Background(), valid)
	if err == nil || strings.Contains(err.Error(), "legacy") {
		t.Fatalf("valid legacy digest rejected: %v", err)
	}
}
