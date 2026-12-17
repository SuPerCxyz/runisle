package platform

import (
	"encoding/json"
	"slices"
)

func (preview testPreview) digest() (string, error) {
	// JSONB can reorder keys inside raw route, browser and service binding objects.
	// Normalize those along with the enclosing public result before hashing.
	preview.Hash = ""
	encoded, err := json.Marshal(preview)
	if err != nil {
		return "", err
	}
	var normalized any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return "", err
	}
	return contentDigest([]any{normalized, preview.derivedFrom, preview.originalRequired})
}

func (preview testPreview) checkDigest(expected string) error {
	if preview.Resolver != testMatrixResolver {
		return conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The matrix resolver changed. Create a new preview.")
	}
	digest, err := preview.digest()
	if err != nil {
		return err
	}
	if digest != expected || digest != preview.Hash {
		return conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The persisted preview differs from the fixed input hash.")
	}
	return nil
}

func (preview testPreview) checkBudget(spec testPlanSpec, quota MatrixQuota) error {
	expected, err := matrixBudget(spec, len(preview.Cells), quota, preview.derivedFrom != "")
	if err != nil {
		return conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The current tenant quota does not allow this preview. "+err.Error())
	}
	// A limit increase must not expand the pinned coverage. A lower ceiling is
	// safe only if the whole precomputed set still fits.
	if preview.CellCount != len(preview.Cells) || preview.Budget.Cells < preview.CellCount ||
		preview.Budget.Cells > min(MaxTestCells, spec.Matrix.MaxCells) ||
		preview.Budget.Parallelism != expected.Parallelism || preview.Budget.Attempts != expected.Attempts || preview.Budget.Timeout != expected.Timeout {
		return conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The fixed matrix budget does not match the test plan.")
	}
	return nil
}

func (preview testPreview) checkCoverage(spec testPlanSpec) error {
	stale := conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "Matrix coverage or the fixed component plans differ from the test plan.")
	components, err := orderTestComponents(spec.Components)
	if err != nil {
		return err
	}
	axes, err := matrixAxes(spec.Matrix, components)
	if err != nil {
		return err
	}
	expected, excluded, raw, err := matrixCombinations(spec.Matrix, axes)
	if err != nil {
		return err
	}
	derived := preview.derivedFrom != ""
	if derived {
		if preview.RawCount != preview.CellCount || len(preview.Excluded) != 0 || preview.Budget.Cells != preview.CellCount {
			return stale
		}
	} else if preview.RawCount != raw || preview.CellCount != len(expected) || !slices.EqualFunc(preview.Excluded, excluded, func(a, b testMatrixRule) bool {
		return a.Reason == b.Reason && slices.Equal(a.Selections, b.Selections)
	}) {
		return stale
	}
	var next, required, supported, unsupported, unverified int
	for _, combo := range expected {
		if combo.Required {
			required++
		}
		if next == len(preview.Cells) || !slices.Equal(combo.Selections, preview.Cells[next].Selections) {
			if derived {
				continue
			}
			return stale
		}
		cell := preview.Cells[next]
		next++
		target, version, err := matrixTarget(spec, combo.Values)
		if err != nil {
			return err
		}
		id, err := contentDigest([]any{preview.ProjectID, preview.PlanID, combo.Selections, target})
		if err != nil {
			return err
		}
		if cell.ID != "cell-"+id || cell.PlanID == "" || cell.Required != combo.Required || cell.TargetID != target || cell.TargetVersion != version ||
			len(cell.Components) != len(components) || derived && cell.Capability != "supported" {
			return stale
		}
		var runner string
		for i, component := range components {
			fixed := cell.Components[i]
			if fixed.Key != component.Key || fixed.Role != component.Role || cell.Capability == "supported" &&
				(fixed.Capability != "supported" || fixed.PlanID == nil || fixed.RuntimeID == nil || fixed.TemplateRevision == nil) {
				return stale
			}
			if component.Role == "test_runner" && runner == "" {
				runner = component.Key
				suite := spec.Suite
				if component.Suite != nil {
					suite = *component.Suite
				}
				if runner != cell.RunnerKey || valueOrEmpty(fixed.PlanID) != valueOrEmpty(cell.RunnerPlan) || suite != cell.Suite {
					return stale
				}
			}
		}
		if (cell.Capability == "supported") != (cell.Route != nil) {
			return stale
		}
		if cell.Required {
			switch cell.Capability {
			case "supported":
				supported++
			case "unsupported":
				unsupported++
			case "unverified":
				unverified++
			default:
				return stale
			}
		}
	}
	if next != len(preview.Cells) || derived && required != preview.originalRequired || preview.RequiredSupported != supported ||
		preview.RequiredUnsupported != unsupported || preview.RequiredUnverified != unverified {
		return stale
	}
	return nil
}
