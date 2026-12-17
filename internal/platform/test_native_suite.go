package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path"
	"slices"
	"strings"
)

const nativeSuiteRunner = "runisle-native-suite/2"
const maxNativeSuiteCases = 32
const nativeSuiteVersion = nativePlaywrightVersion + "/" + nativeSuiteRunner

type nativeSuiteCase struct {
	ID   string `json:"id"`
	File string `json:"file"`
	SHA  string `json:"sha256,omitempty"`
}

type nativeSuiteSettings struct {
	Shard     *testShard        `json:"shard,omitempty"`
	Inventory string            `json:"test_inventory_sha256,omitempty"`
	Cases     []nativeSuiteCase `json:"cases,omitempty"`
	Retries   int               `json:"framework_retries,omitempty"`
}

type nativeSuiteCaseResult struct {
	ID       string `json:"id"`
	Outcomes []bool `json:"outcomes"`
}

func selectedNativeShard(matrix testMatrixSpec, cell testCell) (testShard, error) {
	shard := testShard{Index: 1, Count: 1}
	found := false
	for _, selection := range cell.Selections {
		for _, axis := range matrix.Axes {
			if axis.ID != selection.Axis {
				continue
			}
			for _, value := range axis.Values {
				if value.ID != selection.Value || value.Kind != "shard" {
					continue
				}
				if found || value.Shard == nil || value.Component != cell.RunnerKey || value.Shard.Index < 1 || value.Shard.Index > value.Shard.Count {
					return shard, Invalid("Choose at most one shard for the test runner in each cell.")
				}
				shard, found = *value.Shard, true
			}
		}
	}
	return shard, nil
}

func (s *Service) fixedNativeSuiteSettings(ctx context.Context, query sessionQuery, actor Actor, revision ProjectRevision,
	component testComponent, cell testCell, spec testPlanSpec, health string) (nativeSuiteSettings, error) {
	var settings nativeSuiteSettings
	app, suite, _, err := singleNativeTestCommands(component)
	if err != nil {
		return settings, err
	}
	shard, err := selectedNativeShard(spec.Matrix, cell)
	if err != nil {
		return settings, err
	}
	if spec.Retry != nil {
		settings.Retries = spec.Retry.Framework
	}
	manifest := strings.HasSuffix(suite, ".json")
	if !manifest && shard.Count > 1 {
		return settings, Unsupported("A sharded Native suite requires a pinned JSON inventory of CommonJS test cases.")
	}
	var template string
	for _, plan := range cell.Components {
		if plan.Key != cell.RunnerKey {
			continue
		}
		template = valueOrEmpty(plan.TemplateRevision)
		break
	}
	image, err := readEnvironmentImage(ctx, query, actor, "", template)
	if err != nil {
		return settings, err
	}
	if image.Details["native_browser_origin"] != nativeOriginGuard {
		return settings, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", missingOriginGuard)
	}
	if !manifest && settings.Retries == 0 {
		return settings, nil
	}
	if image.Details["native_suite_runner"] != nativeSuiteRunner {
		return settings, Unsupported("Rebuild and reverify the pinned Native image with the suite inventory and retry runner.")
	}
	files, err := projectFiles(ctx, query, actor.TenantID, revision)
	if err != nil {
		return settings, err
	}
	index := fileIndex(files)
	name := strings.TrimPrefix(suite, "/workspace/")
	asset := index[name]
	settings.Shard = &shard
	if !manifest {
		settings.Cases = []nativeSuiteCase{{ID: "suite", File: path.Base(suite), SHA: asset.SHA256}}
		return nativeSuitePayload(settings, settings.Cases, app, suite, health)
	}
	if asset.Size < 1 || asset.Size > 32<<10 || asset.LinkTarget != "" {
		return settings, Invalid("A Native suite inventory must be a regular JSON file no larger than 32 KiB.")
	}
	store, err := s.objectStore()
	if err != nil {
		return settings, err
	}
	var data bytes.Buffer
	if err := store.readFile(ctx, actor.TenantID, asset, &data); err != nil {
		return settings, err
	}
	var inventory struct {
		Cases []struct {
			ID   string `json:"id"`
			File string `json:"file"`
		} `json:"cases"`
	}
	decoder := json.NewDecoder(&data)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&inventory) != nil || decoder.Decode(new(any)) != io.EOF || len(inventory.Cases) < shard.Count ||
		len(inventory.Cases) > maxNativeSuiteCases {
		return settings, Invalid("The suite inventory must contain at least one case per shard and at most 32 cases.")
	}
	seenIDs, seenFiles := map[string]bool{}, map[string]bool{}
	all := make([]nativeSuiteCase, 0, len(inventory.Cases))
	for _, item := range inventory.Cases {
		full := path.Join(path.Dir(name), item.File)
		file := index[full]
		if !ValidID(item.ID) || seenIDs[item.ID] || seenFiles[item.File] || path.Base(item.File) != item.File ||
			!validManifestPath(item.File) || !strings.HasSuffix(item.File, ".cjs") || file.LinkTarget != "" || file.Size < 1 {
			return settings, Invalid("Each suite case needs a unique ID and a regular CommonJS file beside the inventory.")
		}
		seenIDs[item.ID], seenFiles[item.File] = true, true
		all = append(all, nativeSuiteCase{ID: item.ID, File: item.File, SHA: file.SHA256})
	}
	slices.SortFunc(all, func(a, b nativeSuiteCase) int { return strings.Compare(a.ID, b.ID) })
	for i, test := range all {
		if i%shard.Count+1 == shard.Index {
			settings.Cases = append(settings.Cases, test)
		}
	}
	return nativeSuitePayload(settings, all, app, suite, health)
}

func nativeSuitePayload(settings nativeSuiteSettings, inventory []nativeSuiteCase, app, suite, health string) (nativeSuiteSettings, error) {
	digest, err := contentDigest(inventory)
	if err != nil {
		return settings, err
	}
	settings.Inventory = digest
	data, err := json.Marshal([]any{settings, app, suite, health})
	if err != nil {
		return settings, err
	}
	// Leave space for the fixed metadata before base64 encoding the 16 KiB Guest argument.
	if len(data) > 10<<10 {
		return settings, Invalid("The fixed suite input is too large for the Native Guest runner.")
	}
	return settings, nil
}

func measureNativeSuiteCoverage(input nativeRunInput, observed nativeRunResult, attempt *testAttempt) error {
	bad := func() error {
		return conflicts("BROWSER_RESULT_UNVERIFIED", "The Guest case inventory, shard results or retry counts did not match the fixed suite.")
	}
	if observed.Passed == nil {
		return bad()
	}
	coverage := testCoverage{Complete: true, FrameworkVersion: observed.Framework, Shard: testShard{Index: 1, Count: 1}}
	counts := testCounts{Total: 1}
	retries := 0
	if input.Shard == nil {
		if len(observed.Cases) != 0 || observed.Inventory != "" {
			return bad()
		}
		var err error
		coverage.Inventory, err = contentDigest([]string{input.Suite, input.SuiteSHA})
		if err != nil {
			return err
		}
		if *observed.Passed {
			counts.Passed = 1
		} else {
			counts.Failed = 1
		}
	} else {
		if len(input.Cases) == 0 || len(observed.Cases) != len(input.Cases) || observed.Inventory != input.Inventory ||
			observed.Runner != nativeSuiteRunner || observed.Shard == nil || *observed.Shard != *input.Shard {
			return bad()
		}
		coverage.Shard, coverage.Inventory, coverage.FrameworkVersion = *input.Shard, input.Inventory, nativeSuiteVersion
		counts.Total = len(input.Cases)
		for i, result := range observed.Cases {
			if result.ID != input.Cases[i].ID || len(result.Outcomes) < 1 || len(result.Outcomes) > input.Retries+1 ||
				slices.Contains(result.Outcomes[:len(result.Outcomes)-1], true) {
				return bad()
			}
			if result.Outcomes[len(result.Outcomes)-1] {
				counts.Passed++
			} else if len(result.Outcomes) == input.Retries+1 {
				counts.Failed++
			} else {
				return bad()
			}
			retries += len(result.Outcomes) - 1
		}
		if *observed.Passed != (counts.Failed == 0) {
			return bad()
		}
	}
	attempt.Coverage, attempt.Counts, attempt.Retries = &coverage, counts, retries
	return nil
}
