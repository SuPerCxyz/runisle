package platform

import (
	"strings"
	"testing"
)

func TestVerifiedToolCombinations(t *testing.T) {
	id := "probe-fixed"
	makeTool := func(name, version string) selectedEnvironmentTool {
		return selectedEnvironmentTool{Name: name, Version: version, Executable: "/tools/" + name + version, ProbeArtifact: id}
	}
	first := []selectedEnvironmentTool{makeTool("node", "22.0.0"), makeTool("pnpm", "10.0.0")}
	first[0].Executable, first[1].Executable = "/usr/bin/node", "/usr/bin/pnpm"
	second := []selectedEnvironmentTool{makeTool("node", "24.0.0"), makeTool("pnpm", "11.0.0")}
	image := environmentImageRecord{ProbeID: &id, Details: map[string]string{}}
	for _, set := range [][]selectedEnvironmentTool{first, second} {
		for _, tool := range set {
			image.RevisionData.MeasuredTools = append(image.RevisionData.MeasuredTools, measuredEnvironmentTool{selectedEnvironmentTool: tool, ProbeID: "exec-" + tool.Name})
		}
	}
	hash, err := toolCombinationHash(first)
	if err != nil {
		t.Fatal(err)
	}
	image.Details[combinationDetail+hash] = nodePackageProbe + "/observed"
	if !verifiedToolCombination(image, nil) || !verifiedToolCombination(image, second[:1]) || !verifiedToolCombination(image, []selectedEnvironmentTool{first[1], first[0]}) {
		t.Fatal("single tool or exact combination rejected")
	}
	for _, unverified := range [][]selectedEnvironmentTool{second, {first[0], second[1]}, {first[1], second[0]}} {
		if verifiedToolCombination(image, unverified) {
			t.Fatal("PE-029 inferred support from installed versions")
		}
	}
	other, err := toolCombinationHash(second)
	if err != nil {
		t.Fatal(err)
	}
	image.Details[combinationDetail+other] = nodePackageProbe + "/untrusted"
	if verifiedToolCombination(image, second) {
		t.Fatal("unexpected command paths were accepted")
	}
	first[0].ProbeArtifact = strings.Repeat("x", 18)
	if verifiedToolCombination(image, first) {
		t.Fatal("wrong evidence source")
	}
}
