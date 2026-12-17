//go:build linux && amd64

package nativeguest

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Firmware and the Host pass the expected ext4 UUID, capacity and lease epoch.
// The business volume is never mounted or opened as a filesystem by the Host.
func mountWorkDisk() (Ready, error) {
	var ready Ready
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return ready, err
	}
	for _, field := range strings.Fields(string(cmdline)) {
		if value, found := strings.CutPrefix(field, "runisle.volume="); found {
			parts := strings.Split(value, ",")
			if len(parts) != 3 || len(parts[0]) != 32 || ready.VolumeID != "" {
				return ready, errors.New("invalid volume identity")
			}
			ready.VolumeID = parts[0]
			ready.VolumeMiB, err = strconv.Atoi(parts[1])
			if err != nil || ready.VolumeMiB < 64 || ready.VolumeMiB > 8192 {
				return ready, errors.New("invalid volume capacity")
			}
			ready.VolumeEpoch, err = strconv.ParseInt(parts[2], 10, 64)
			if err != nil || ready.VolumeEpoch < 1 {
				return ready, errors.New("invalid volume epoch")
			}
		}
	}
	device := "/dev/vdb"
	if ready.VolumeID != "" {
		device = ""
		for _, candidate := range []string{"/dev/vdb", "/dev/vdc", "/dev/vdd"} {
			id, size, err := workDiskIdentity(candidate)
			if err == nil && id == ready.VolumeID && size == ready.VolumeMiB<<20 {
				if device != "" {
					return ready, errors.New("ambiguous work disk")
				}
				device = candidate
			}
		}
		if device == "" {
			return ready, errors.New("expected volume not found")
		}
	}
	if err := unix.Mount(device, Workspace, "ext4", unix.MS_NODEV|unix.MS_NOSUID, ""); err != nil {
		return ready, err
	}
	if ready.VolumeID == "" {
		return ready, nil
	}
	workspace, err := os.Open(Workspace)
	if err != nil {
		return ready, err
	}
	defer workspace.Close()
	blocks := uint64(ready.VolumeMiB) << 8
	if current, err := ext4Blocks(device); err != nil || current > blocks {
		return ready, errors.New("unexpected ext4 size")
	} else if current < blocks {
		// Linux UAPI EXT4_IOC_RESIZE_FS = _IOW('f', 16, __u64), 4 KiB blocks.
		const resizeFS = 0x40086610
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, workspace.Fd(), resizeFS, uintptr(unsafe.Pointer(&blocks))); errno != 0 {
			return ready, errno
		}
	}
	if err := unix.Syncfs(int(workspace.Fd())); err != nil {
		return ready, err
	}
	if actual, err := ext4Blocks(device); err != nil || actual != blocks {
		return ready, errors.New("ext4 growth not confirmed")
	}
	return ready, nil
}

func workDiskIdentity(device string) (string, int, error) {
	f, err := os.Open(device)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	var uuid [16]byte
	if _, err := f.ReadAt(uuid[:], 1024+104); err != nil {
		return "", 0, err
	}
	size, err := unix.IoctlGetInt(int(f.Fd()), unix.BLKGETSIZE64)
	return hex.EncodeToString(uuid[:]), size, err
}

func ext4Blocks(device string) (uint64, error) {
	f, err := os.Open(device)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var sb [1024]byte
	if _, err := f.ReadAt(sb[:], 1024); err != nil {
		return 0, err
	}
	if binary.LittleEndian.Uint16(sb[56:]) != 0xef53 || binary.LittleEndian.Uint32(sb[24:]) != 2 {
		return 0, errors.New("unexpected filesystem format")
	}
	return uint64(binary.LittleEndian.Uint32(sb[4:])) | uint64(binary.LittleEndian.Uint32(sb[336:]))<<32, nil
}
