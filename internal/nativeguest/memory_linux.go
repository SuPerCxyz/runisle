//go:build linux && !runisle_browser_fixture

package nativeguest

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// Use only memory actually visible to the Guest kernel. The command group
// contains the complete process tree and is exclusive with PTY and debug jobs.
// Tiny Guests retain their original ceiling. The VM and Host keep their
// independent, lower-level limits.
func executionMemoryLimit(totalRAM uint64, unit uint32) uint64 {
	const (
		mib      = 1 << 20
		original = 128 * mib
		reserve  = 96 * mib
		largest  = 768 * mib
	)
	if unit == 0 || totalRAM > ^uint64(0)/uint64(unit) {
		return original
	}
	total := totalRAM * uint64(unit)
	if total <= original+reserve {
		return original
	}
	return min(largest, total-max(reserve, total/4)) / mib * mib
}

func configureExecutionGroup() (*os.File, error) {
	var info unix.Sysinfo_t
	if err := unix.Sysinfo(&info); err != nil {
		return nil, err
	}
	return configureLimitedGroup(strconv.FormatUint(executionMemoryLimit(uint64(info.Totalram), uint32(info.Unit)), 10))
}
