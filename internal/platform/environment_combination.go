package platform

import (
	"context"
	"runisle/internal/runtime"
	"slices"
	"strings"
)

// A path inventory is not a compatibility test. The only composite CLI
// probe currently executes the measured pnpm entry point with that Node
// binary, inside the Guest, without user input, project scripts or packages.
const nodePackageProbe = "node-pnpm/1"
const combinationDetail = "tested_tool_set:"

func toolCombinationHash(tools []selectedEnvironmentTool) (string, error) {
	exact := slices.Clone(tools)
	slices.SortFunc(exact, func(a, b selectedEnvironmentTool) int { return strings.Compare(a.Name, b.Name) })
	return contentDigest(exact)
}

func probeToolCombinations(ctx context.Context, provider runtime.Provider, ref runtime.Ref, probe *imageProbe) {
	var node, manager selectedEnvironmentTool
	for _, tool := range probe.Tools {
		switch tool.Name {
		case "node":
			if tool.Executable == "/usr/bin/node" {
				node = tool.selectedEnvironmentTool
			}
		case "pnpm":
			if tool.Executable == "/usr/bin/pnpm" {
				manager = tool.selectedEnvironmentTool
			}
		}
	}
	if node.Version == "" || manager.Version == "" {
		return
	}
	version, execution := runImageProbe(ctx, provider, ref, node.Executable, manager.Executable, "--version")
	if execution == "" || parseImageToolVersion("pnpm", version) != manager.Version {
		return
	}
	if digest, err := toolCombinationHash([]selectedEnvironmentTool{node, manager}); err == nil {
		probe.Details[combinationDetail+digest] = nodePackageProbe + "/" + execution
	}
}

func verifiedToolCombination(image environmentImageRecord, tools []selectedEnvironmentTool) bool {
	if len(tools) < 2 {
		return true
	}
	if image.ProbeID == nil || len(tools) != 2 {
		return false
	}
	var node, pnpm bool
	for _, tool := range tools {
		node = node || tool.Name == "node" && tool.Executable == "/usr/bin/node"
		pnpm = pnpm || tool.Name == "pnpm" && tool.Executable == "/usr/bin/pnpm"
		if tool.ProbeArtifact != *image.ProbeID || !slices.ContainsFunc(image.RevisionData.MeasuredTools, func(v measuredEnvironmentTool) bool { return v.selectedEnvironmentTool == tool && ValidID(v.ProbeID) }) {
			return false
		}
	}
	if !node || !pnpm {
		return false
	}
	hash, err := toolCombinationHash(tools)
	if err != nil {
		return false
	}
	execution, ok := strings.CutPrefix(image.Details[combinationDetail+hash], nodePackageProbe+"/")
	return ok && ValidID(execution)
}
