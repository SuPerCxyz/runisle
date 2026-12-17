package runtime

import (
	"context"
	"os"
	goruntime "runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func (n *Native) NativeHostDescription() NativeDescription {
	return NativeDescription{Volumes: n.AllowsVolumes(),
		Fingerprint: n.Fingerprint(), BuildRef: n.BuildRef(), MarkerSHA256: n.cfg.MarkerSHA256,
		ResidentPause: n.AllowsResidentPause(), GracefulStop: n.AllowsGracefulStop(),
		KernelSHA256: n.cfg.Kernel.SHA256, RootFSSHA256: n.cfg.RootFS.SHA256,
		DebugTools: n.DebugAdapters(), FullSnapshot: n.AllowsFullSnapshot(), DiskFork: n.AllowsDiskFork(), TestCapacity: n.PrivateTestCapacity(),
	}
}

func (n *Native) ObserveNativeHost(ctx context.Context) (NativeHostStatus, error) {
	if err := n.VerifyScope(ctx); err != nil {
		return NativeHostStatus{}, err
	}
	var kernel unix.Utsname
	var memory unix.Sysinfo_t
	var disk unix.Statfs_t
	// prepareWithDisk copies all three assets for every VM.
	var guestDiskBytes uint64
	for _, asset := range []NativeAsset{n.cfg.Kernel, n.cfg.RootFS, n.cfg.Scratch} {
		info, err := os.Lstat(asset.Path)
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 16<<30 {
			return NativeHostStatus{}, nativeUnknown()
		}
		guestDiskBytes += uint64(info.Size())
	}
	if unix.Uname(&kernel) != nil || unix.Sysinfo(&memory) != nil || unix.Statfs(n.cfg.Root, &disk) != nil {
		return NativeHostStatus{}, nativeUnknown()
	}
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return NativeHostStatus{}, nativeUnknown()
	}
	var availableKiB uint64
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == "MemAvailable:" && fields[2] == "kB" {
			availableKiB, err = strconv.ParseUint(fields[1], 10, 64)
			break
		}
	}
	if err != nil || availableKiB == 0 {
		return NativeHostStatus{}, nativeUnknown()
	}
	n.mu.Lock()
	var active int
	for _, slot := range n.slots {
		if slot {
			active++
		}
	}
	limits := n.limitsLocked()
	n.mu.Unlock()
	status := NativeHostStatus{
		Agent: nativeVersion, Architecture: goruntime.GOARCH, Kernel: unix.ByteSliceToString(kernel.Release[:]), Firecracker: NativeFirecrackerVersion,
		AvailableMemoryMiB: availableKiB >> 10, KVM: true, CPUCount: goruntime.NumCPU(), MemoryMiB: (memory.Totalram * uint64(memory.Unit)) >> 20,
		DiskAvailable: disk.Bavail * uint64(disk.Bsize), GuestDiskBytes: guestDiskBytes, Slots: limits.MaxGuests, ActiveGuests: active,
		MaxGuestCPU: limits.MaxVCPU, MaxGuestMemoryMiB: limits.MaxMemoryMB, MaxGuestDiskMiB: limits.MaxDiskMB, ResidentPause: n.AllowsResidentPause(),
		GracefulStop: n.AllowsGracefulStop(), FullSnapshot: n.AllowsFullSnapshot(),
	}
	if !n.direct {
		status.Jailer = NativeFirecrackerVersion
	}
	return status, nil
}

func (c *NativeClient) ObserveNativeHost(ctx context.Context) (NativeHostStatus, error) {
	response, err := c.call(ctx, nativeRequest{Action: "status"})
	if err != nil {
		return NativeHostStatus{}, err
	}
	if !response.Description.Equal(c.info) || response.HostStatus == nil {
		return NativeHostStatus{}, nativeProblem("RUNTIME_OWNER_MISMATCH", "The Native Host Agent no longer reports the pinned owner.", 409)
	}
	return *response.HostStatus, nil
}

func (n *Native) ConfigureNativeHostLimits(ctx context.Context, limits NativeHostLimits) (NativeHostStatus, error) {
	if err := n.updateLimits(limits); err != nil {
		return NativeHostStatus{}, err
	}
	return n.ObserveNativeHost(ctx)
}
