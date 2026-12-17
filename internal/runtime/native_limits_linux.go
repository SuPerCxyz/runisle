package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

const nativeLimitsFileMax = 65536

func ValidateNativeHostLimits(limits NativeHostLimits) error {
	switch {
	case limits.MaxGuests < 1 || limits.MaxGuests > NativeMaxGuests:
		return fmt.Errorf("max_guests must be between 1 and %d", NativeMaxGuests)
	case limits.MaxVCPU < 1 || limits.MaxVCPU > NativeMaxCPUCount:
		return fmt.Errorf("max_vcpu must be between 1 and %d", NativeMaxCPUCount)
	case limits.MaxMemoryMB < NativeMinMemoryMiB || limits.MaxMemoryMB > NativeMaxMemoryMiB:
		return fmt.Errorf("max_memory_mb must be between %d and %d", NativeMinMemoryMiB, NativeMaxMemoryMiB)
	case limits.MaxDiskMB < NativeMinDiskMiB || limits.MaxDiskMB > NativeMaxDiskMiB:
		return fmt.Errorf("max_disk_mb must be between %d and %d", NativeMinDiskMiB, NativeMaxDiskMiB)
	default:
		return nil
	}
}

func applyNativeConfigLimits(cfg *NativeConfig) error {
	if cfg.MaxDiskMB == 0 {
		cfg.MaxDiskMB = 102400
	}
	if cfg.LimitsFile == "" {
		return nil
	}
	limits, err := readNativeHostLimits(cfg.LimitsFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	cfg.MaxVMs, cfg.MaxCPUCount, cfg.MaxMemoryMB, cfg.MaxDiskMB = limits.MaxGuests, limits.MaxVCPU, limits.MaxMemoryMB, limits.MaxDiskMB
	return nil
}

func (n *Native) limitsLocked() NativeHostLimits {
	return NativeHostLimits{MaxGuests: n.cfg.MaxVMs, MaxVCPU: n.cfg.MaxCPUCount, MaxMemoryMB: n.cfg.MaxMemoryMB, MaxDiskMB: n.cfg.MaxDiskMB}
}

func (n *Native) limitsSnapshot() NativeHostLimits {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.limitsLocked()
}

func validateNativeLimitsFile(info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("Native limits must be a regular file, not a symlink")
	}
	if info.Mode().Perm()&0077 != 0 {
		return errors.New("Native limits file must not grant group or other permissions")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Geteuid()) && stat.Uid != 0 {
		return errors.New("Native limits file must be owned by the Host Agent or root")
	}
	if info.Size() <= 0 || info.Size() > nativeLimitsFileMax {
		return errors.New("Native limits file has an invalid size")
	}
	return nil
}

func readNativeHostLimits(path string) (NativeHostLimits, error) {
	var limits NativeHostLimits
	info, err := os.Lstat(path)
	if err != nil {
		return limits, err
	}
	if err := validateNativeLimitsFile(info); err != nil {
		return limits, err
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return limits, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return limits, err
	}
	if err := validateNativeLimitsFile(info); err != nil {
		return limits, err
	}
	raw, err := io.ReadAll(io.LimitReader(file, nativeLimitsFileMax+1))
	if err != nil || len(raw) > nativeLimitsFileMax {
		return limits, errors.New("Native limits file could not be read within its bound")
	}
	var decoded struct {
		MaxGuests   *int `json:"max_guests"`
		MaxVCPU     *int `json:"max_vcpu"`
		MaxMemoryMB *int `json:"max_memory_mb"`
		MaxDiskMB   *int `json:"max_disk_mb"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var extra any
	if err := decoder.Decode(&decoded); err != nil || !errors.Is(decoder.Decode(&extra), io.EOF) ||
		decoded.MaxGuests == nil || decoded.MaxVCPU == nil || decoded.MaxMemoryMB == nil || decoded.MaxDiskMB == nil {
		return limits, errors.New("Native limits file contains invalid JSON")
	}
	limits = NativeHostLimits{MaxGuests: *decoded.MaxGuests, MaxVCPU: *decoded.MaxVCPU,
		MaxMemoryMB: *decoded.MaxMemoryMB, MaxDiskMB: *decoded.MaxDiskMB}
	if err := ValidateNativeHostLimits(limits); err != nil {
		return limits, err
	}
	return limits, nil
}

func writeNativeHostLimits(path string, limits NativeHostLimits) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("Native limits path must be an absolute clean path")
	}
	raw, err := json.Marshal(limits)
	if err != nil {
		return err
	}
	directory := filepath.Dir(path)
	tmp, err := os.CreateTemp(directory, ".host-limits-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if os.Geteuid() == 0 {
		if err := tmp.Chown(0, 0); err != nil {
			tmp.Close()
			return err
		}
	}
	_, writeErr := tmp.Write(raw)
	if err := errors.Join(writeErr, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	return syncNativeDirectory(directory)
}

func (n *Native) updateLimits(limits NativeHostLimits) error {
	if err := ValidateNativeHostLimits(limits); err != nil {
		return nativeProblem("INVALID_ARGUMENT", err.Error(), http.StatusUnprocessableEntity)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	var active int
	for i, slot := range n.slots {
		if slot {
			active++
			if i >= limits.MaxGuests {
				return nativeProblem("NATIVE_LIMITS_CONFLICT",
					fmt.Sprintf("max_guests cannot be lowered below %d active or reserved guests.", active), http.StatusConflict)
			}
		}
	}
	if limits.MaxGuests < active {
		return nativeProblem("NATIVE_LIMITS_CONFLICT",
			fmt.Sprintf("max_guests cannot be lowered below %d active or reserved guests.", active), http.StatusConflict)
	}
	if n.cfg.LimitsFile == "" {
		return nativeProblem("NATIVE_LIMITS_UNAVAILABLE", "The Native Host has no persistent limits file configured.", http.StatusServiceUnavailable)
	}
	if err := writeNativeHostLimits(n.cfg.LimitsFile, limits); err != nil {
		return nativeProblem("NATIVE_LIMITS_PERSIST_FAILED", "The Native Host limits could not be persisted.", http.StatusServiceUnavailable)
	}
	if len(n.slots) < limits.MaxGuests {
		n.slots = append(n.slots, make([]bool, limits.MaxGuests-len(n.slots))...)
	} else if len(n.slots) > limits.MaxGuests {
		n.slots = n.slots[:limits.MaxGuests]
	}
	n.cfg.MaxVMs, n.cfg.MaxCPUCount = limits.MaxGuests, limits.MaxVCPU
	n.cfg.MaxMemoryMB, n.cfg.MaxDiskMB = limits.MaxMemoryMB, limits.MaxDiskMB
	return nil
}

func (c *NativeClient) ConfigureNativeHostLimits(ctx context.Context, limits NativeHostLimits) (NativeHostStatus, error) {
	response, err := c.call(ctx, nativeRequest{Action: "configure_limits", Limits: &limits})
	if err != nil {
		return NativeHostStatus{}, err
	}
	if response.HostStatus == nil || !response.Description.Equal(c.info) {
		return NativeHostStatus{}, nativeProblem("RUNTIME_OWNER_MISMATCH", "The Native Host Agent no longer reports the pinned owner.", http.StatusConflict)
	}
	return *response.HostStatus, nil
}
