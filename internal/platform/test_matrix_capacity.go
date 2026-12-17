package platform

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

type matrixDemand struct {
	guests []int
	memory []int
	disks  []uint64
	host   *NativeHost
}

func peakMatrixDemand(values []int, parallelism int) int {
	slices.Sort(values)
	total := 0
	for _, count := range values[len(values)-min(len(values), parallelism):] {
		total += count
	}
	return total
}

func peakMatrixDiskDemand(values []uint64, parallelism int) uint64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	var total uint64
	for _, value := range sorted[len(sorted)-min(len(sorted), parallelism):] {
		total += value
	}
	return total
}

// Preview and start consider the most expensive concurrent cells. A worker
// checks just the next cell because the others already own their reservations.
// The normal Sandbox admission still takes the placement lock on every create.
func (s *Service) verifyMatrixCapacity(ctx context.Context, tx pgx.Tx, tenant string, preview testPreview, dispatchCell string) error {
	demands := map[string]*matrixDemand{}
	for _, cell := range preview.Cells {
		if cell.Capability != "supported" || dispatchCell != "" && dispatchCell != cell.ID {
			continue
		}
		guests, memory, diskBytes := map[string]int{}, map[string]int{}, map[string]uint64{}
		if cell.disabledTopology() {
			return unsupportedTestRoute()
		}
		for _, component := range cell.Components {
			instance := valueOrEmpty(component.RuntimeID)
			binding := s.configuredRuntime(tenant, instance, valueOrEmpty(component.TemplateRevision))
			if binding == nil || binding.Provider.Kind() != runtime.NativeKind {
				return conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "A Native host assigned to the matrix is unavailable.")
			}
			demand := demands[instance]
			if demand == nil {
				demand = &matrixDemand{}
				demands[instance] = demand
				if _, managed := binding.Provider.(runtime.NativeHostObserver); managed {
					host, err := readNativeHost(ctx, tx, tenant, instance, false)
					if sessionNotFound(err) {
						return conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The selected Native host has no current registration.")
					}
					if err != nil {
						return err
					}
					if err := host.checkAvailability(*binding, true); err != nil {
						return conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", err.Error())
					}
					if err := host.loadReservations(ctx, tx, tenant); err != nil {
						return err
					}
					demand.host = &host
				}
			}
			cpus, ram := component.Resources["vcpu"], component.Resources["memory_mb"]
			if cpus == 0 {
				cpus = runtime.NativeDefaultCPU
			}
			if ram == 0 {
				ram = runtime.NativeDefaultMemoryMiB
			}
			diskMB := requestedGuestDiskMB(component.Resources["disk_size_mb"])
			if h := demand.host; h != nil {
				if cpus > min(h.Status.CPUCount, h.Status.MaxGuestCPU) || ram < runtime.NativeMinMemoryMiB || ram > h.Status.MaxGuestMemoryMiB ||
					diskMB < runtime.NativeMinDiskMiB || diskMB > h.Status.MaxGuestDiskMiB {
					return conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "A fixed component exceeds the Native host's per-Guest compute or disk limits.")
				}
				diskBytes[instance] += nativeGuestDiskBytes(h.Status.GuestDiskBytes, diskMB)
			}
			guests[instance]++
			memory[instance] += ram
		}
		for instance, count := range guests {
			d := demands[instance]
			d.guests = append(d.guests, count)
			d.memory = append(d.memory, memory[instance])
			d.disks = append(d.disks, diskBytes[instance])
		}
	}
	var shortfall bool
	for _, d := range demands {
		guests := peakMatrixDemand(d.guests, preview.Budget.Parallelism)
		memory := peakMatrixDemand(d.memory, preview.Budget.Parallelism)
		disks := peakMatrixDiskDemand(d.disks, preview.Budget.Parallelism)
		if d.host != nil && !d.host.hasGuestCapacityBytes(guests, memory, disks) {
			shortfall = true
		}
	}
	if shortfall {
		return conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "The Native host has insufficient verified Guest slots, memory or disk for the parallel matrix.")
	}
	return nil
}
