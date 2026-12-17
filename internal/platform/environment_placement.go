package platform

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

// Evidence IDs and measurement timestamps are local to each Host. Compare the
// observed program paths, versions and PATH defaults, never the local proof IDs.
func sameNativeEnvironment(a, b selectedRuntimeImage) bool {
	x, y := a.Config, b.Config
	i, j := a.Image.RevisionData, b.Image.RevisionData
	_, observedA := x.Provider.(runtime.NativeHostObserver)
	_, observedB := y.Provider.(runtime.NativeHostObserver)
	if !observedA || !observedB || x.Provider.Kind() != runtime.NativeKind || y.Provider.Kind() != runtime.NativeKind ||
		x.TenantID != y.TenantID || x.BuildRef != y.BuildRef || x.BuildMarkerSHA256 != y.BuildMarkerSHA256 ||
		x.NativePlaywrightPolicy != y.NativePlaywrightPolicy || x.CatalogArtifact.Kind != "firecracker" ||
		x.CatalogArtifact != y.CatalogArtifact || x.CatalogArtifact != i.Artifact || y.CatalogArtifact != j.Artifact ||
		i.Platform != j.Platform {
		return false
	}
	sameTool := func(a, b selectedEnvironmentTool) bool {
		return a.Name == b.Name && a.Executable == b.Executable && a.Version == b.Version
	}
	return slices.EqualFunc(a.Tools, b.Tools, sameTool) &&
		slices.EqualFunc(i.MeasuredTools, j.MeasuredTools, func(u, v measuredEnvironmentTool) bool {
			return u.Default == v.Default && sameTool(u.selectedEnvironmentTool, v.selectedEnvironmentTool)
		})
}

// Select a build first. Capacity is only allowed to move a new plan between
// verified copies of that build. Explicit and previously locked plans bypass
// this path. Admission will be checked again when the plan is consumed.
func placeVerifiedCopies(ctx context.Context, tx pgx.Tx, images []selectedRuntimeImage, preferred int, resources map[string]int) (*selectedRuntimeImage, error) {
	ref := images[max(0, preferred)]
	if !sameNativeEnvironment(ref, ref) {
		return nil, nil
	}
	copies := make([]selectedRuntimeImage, 0, len(images))
	for _, image := range images {
		if sameNativeEnvironment(ref, image) {
			copies = append(copies, image)
		} else if preferred < 0 {
			return nil, nil
		}
	}
	if len(copies) < 2 {
		return nil, nil
	}
	// History may differ by project. Always take the Host locks in a stable
	// order so concurrent requests cannot deadlock when testing alternatives.
	slices.SortFunc(copies, func(a, b selectedRuntimeImage) int {
		return strings.Compare(a.Config.InstanceID, b.Config.InstanceID)
	})
	var best *selectedRuntimeImage
	var rejection error
	diskMB := resourceDiskMB(resources)
	for i := range copies {
		item := &copies[i]
		err := admitNativePlacementWithDisk(ctx, tx, item.Config, resources["vcpu"], resources["memory_mb"], diskMB, true)
		if err != nil {
			var reason *Error
			if !errors.As(err, &reason) || reason.Code == "RUNTIME_OWNER_MISMATCH" {
				return nil, err
			}
			if rejection == nil || reason.Retryable {
				rejection = err
			}
			continue
		}
		if best == nil {
			best = item
		}
		if preferred < 0 || item.Config.InstanceID == ref.Config.InstanceID {
			return item, nil
		}
	}
	if best == nil {
		return nil, rejection
	}
	return best, nil
}
