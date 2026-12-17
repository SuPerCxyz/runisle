package platform

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
)

const maxRawTestCells = 4096

type testSelection struct {
	Axis  string `json:"axis_id"`
	Value string `json:"value_id"`
}

type testMatrixRule struct {
	Selections []testSelection `json:"selections"`
	Reason     string          `json:"reason"`
}

type testAxis struct {
	ID     string          `json:"axis_id"`
	Values []testAxisValue `json:"values"`
}

type testAxisValue struct {
	ID             string                      `json:"value_id"`
	Kind           string                      `json:"kind"`
	Component      string                      `json:"component_key"`
	Browser        *testBrowserRequest         `json:"browser"`
	BrowserOS      *testBrowserOS              `json:"browser_os"`
	Execution      *testBrowser                `json:"browser_execution"`
	Tool           *EnvironmentToolRequirement `json:"tool_requirement"`
	Profile        string                      `json:"profile_id"`
	ProfileVersion string                      `json:"profile_revision_id"`
	Target         string                      `json:"target_id"`
	TargetVersion  int                         `json:"expected_target_version"`
	Shard          *testShard                  `json:"shard"`
}

type testShard struct {
	Index int `json:"index"`
	Count int `json:"count"`
}

type testMatrixSpec struct {
	Axes       []testAxis       `json:"axes"`
	Generation string           `json:"generation"`
	Include    []testMatrixRule `json:"include"`
	Exclude    []testMatrixRule `json:"exclude"`
	Optional   []testMatrixRule `json:"optional_combinations"`
	MaxCells   int              `json:"max_cells"`
}

type testBudget struct {
	Cells       int `json:"max_cells"`
	Parallelism int `json:"parallelism_limit"`
	Attempts    int `json:"max_platform_attempts"`
	Timeout     int `json:"timeout_seconds"`
}

type testCombination struct {
	Selections []testSelection
	Values     []testAxisValue
	Required   bool
}

func matrixAxes(matrix testMatrixSpec, components []testComponent) ([]testAxis, error) {
	axes := slices.Clone(matrix.Axes)
	slices.SortFunc(axes, func(a, b testAxis) int { return strings.Compare(a.ID, b.ID) })
	known := make(map[testSelection]bool)
	for i := range axes {
		axis := &axes[i]
		if i > 0 && axes[i-1].ID == axis.ID {
			return nil, Invalid("Matrix axis IDs must be unique.")
		}
		axis.Values = slices.Clone(axis.Values)
		slices.SortFunc(axis.Values, func(a, b testAxisValue) int { return strings.Compare(a.ID, b.ID) })
		for _, value := range axis.Values {
			pair := testSelection{Axis: axis.ID, Value: value.ID}
			if known[pair] {
				return nil, Invalid("Matrix value IDs must be unique within an axis.")
			}
			if value.Component != "" && !slices.ContainsFunc(components, func(c testComponent) bool { return c.Key == value.Component }) {
				return nil, Invalid("The matrix assigns an axis value to an unknown component.")
			}
			if value.Shard != nil && value.Shard.Index > value.Shard.Count {
				return nil, Invalid("A shard index cannot exceed its shard count.")
			}
			known[pair] = true
		}
	}
	for entries, rules := range [][]testMatrixRule{matrix.Include, matrix.Exclude, matrix.Optional} {
		for _, rule := range rules {
			seen := make(map[string]bool, len(rule.Selections))
			for _, item := range rule.Selections {
				if seen[item.Axis] || !known[item] {
					return nil, Invalid("Each matrix rule must select existing values from unique axes.")
				}
				seen[item.Axis] = true
			}
			if entries == 0 && len(seen) != len(axes) {
				return nil, Invalid("Each included cell must select exactly one value from every axis.")
			}
		}
	}
	return axes, nil
}

func matrixBudget(spec testPlanSpec, cells int, quota MatrixQuota, derived bool) (testBudget, error) {
	attempts := 1
	if spec.Retry != nil {
		attempts = spec.Retry.Attempts
	}
	parallelism := spec.Parallelism
	if derived {
		parallelism = min(cells, parallelism)
	}
	limit := min(spec.Matrix.MaxCells, quota.Cells, MaxTestCells)
	checks := []struct {
		key              string
		requested, limit int
	}{
		{"max_cells", cells, limit},
		{"parallelism_limit", parallelism, min(quota.Parallelism, MaxTestParallelism)},
		{"max_platform_attempts", attempts, min(quota.Attempts, MaxTestAttempts)},
		{"timeout_seconds", spec.Timeout, min(quota.Timeout, MaxTestSeconds)},
	}
	for _, check := range checks {
		if check.requested < 1 || check.requested > check.limit {
			return testBudget{}, &Error{Code: "MATRIX_TOO_LARGE", Status: http.StatusUnprocessableEntity,
				Message: fmt.Sprintf("Matrix %s requires %d. The allowed range is 1 to %d.", check.key, check.requested, check.limit)}
		}
	}
	if derived {
		limit = cells
	}
	return testBudget{Cells: limit, Parallelism: min(cells, parallelism), Attempts: attempts, Timeout: spec.Timeout}, nil
}

func matrixCombinations(matrix testMatrixSpec, axes []testAxis) ([]testCombination, []testMatrixRule, int, error) {
	maxCells := min(matrix.MaxCells, MaxTestCells)
	limitError := &Error{Code: "MATRIX_TOO_LARGE", Status: http.StatusUnprocessableEntity,
		Message: "The matrix exceeds the raw combination or final cell budget."}
	includeOnly := matrix.Generation == "include_only"
	rawCount := len(matrix.Include)
	if !includeOnly {
		rawCount = 1
		for _, axis := range axes {
			if len(axis.Values) == 0 || rawCount > maxRawTestCells/len(axis.Values) {
				return nil, nil, 0, limitError
			}
			rawCount *= len(axis.Values)
		}
	}
	if rawCount > maxRawTestCells || (len(matrix.Exclude) == 0 && rawCount > maxCells) {
		return nil, nil, rawCount, limitError
	}
	var combinations []testCombination
	excluded := make([]testMatrixRule, 0)
	used := make(map[string]bool)
	add := func(selections []testSelection, values []testAxisValue) error {
		key := testSelectionsKey(selections)
		if used[key] {
			return Invalid("A matrix cell is included more than once.")
		}
		used[key] = true
		for _, rule := range matrix.Exclude {
			if matchesMatrixRule(rule, selections) {
				if len(excluded) == 200 {
					return limitError
				}
				excluded = append(excluded, testMatrixRule{Selections: append([]testSelection{}, selections...), Reason: rule.Reason})
				return nil
			}
		}
		if len(combinations) == maxCells {
			return limitError
		}
		optional := slices.ContainsFunc(matrix.Optional, func(rule testMatrixRule) bool { return matchesMatrixRule(rule, selections) })
		combinations = append(combinations, testCombination{Selections: append([]testSelection{}, selections...), Values: slices.Clone(values), Required: !optional})
		return nil
	}
	if includeOnly {
		for _, include := range matrix.Include {
			chosen := make(map[testSelection]bool, len(include.Selections))
			for _, item := range include.Selections {
				chosen[item] = true
			}
			selections := make([]testSelection, 0, len(axes))
			values := make([]testAxisValue, 0, len(axes))
			for _, axis := range axes {
				for _, value := range axis.Values {
					pair := testSelection{Axis: axis.ID, Value: value.ID}
					if chosen[pair] {
						selections = append(selections, pair)
						values = append(values, value)
						break
					}
				}
			}
			if err := add(selections, values); err != nil {
				return nil, nil, rawCount, err
			}
		}
	} else {
		selections, values := make([]testSelection, len(axes)), make([]testAxisValue, len(axes))
		var walk func(int) error
		walk = func(i int) error {
			if i == len(axes) {
				return add(selections, values)
			}
			axis := axes[i]
			for _, value := range axis.Values {
				selections[i], values[i] = testSelection{Axis: axis.ID, Value: value.ID}, value
				if err := walk(i + 1); err != nil {
					return err
				}
			}
			return nil
		}
		if err := walk(0); err != nil {
			return nil, nil, rawCount, err
		}
	}
	if len(combinations) == 0 {
		return nil, nil, rawCount, Invalid("At least one matrix cell must remain after selection and exclusion.")
	}
	slices.SortFunc(combinations, func(a, b testCombination) int {
		return strings.Compare(testSelectionsKey(a.Selections), testSelectionsKey(b.Selections))
	})
	slices.SortFunc(excluded, func(a, b testMatrixRule) int {
		return strings.Compare(testSelectionsKey(a.Selections), testSelectionsKey(b.Selections))
	})
	return combinations, excluded, rawCount, nil
}

func matchesMatrixRule(rule testMatrixRule, selections []testSelection) bool {
	for _, required := range rule.Selections {
		if !slices.Contains(selections, required) {
			return false
		}
	}
	return true
}

func testSelectionsKey(selections []testSelection) string {
	var b strings.Builder
	for _, item := range selections {
		b.WriteString(item.Axis)
		b.WriteByte(0)
		b.WriteString(item.Value)
		b.WriteByte(0)
	}
	return b.String()
}

func matrixTarget(spec testPlanSpec, values []testAxisValue) (string, int, error) {
	id, version := spec.Target, spec.TargetVersion
	selected := false
	for _, value := range values {
		if value.Kind != "target" {
			continue
		}
		if selected && (id != value.Target || version != value.TargetVersion) {
			return "", 0, Invalid("A matrix cell selects conflicting targets.")
		}
		id, version, selected = value.Target, value.TargetVersion, true
	}
	return id, version, nil
}
