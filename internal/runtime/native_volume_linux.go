//go:build linux && amd64

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

var volumeID = regexp.MustCompile(`^(vol|bak)_[a-z0-9]{20,40}$`)
var filesystemID = regexp.MustCompile(`^[a-f0-9]{32}$`)

const volumeFormatter = "/usr/sbin/mke2fs"

func (n *Native) AllowsVolumes() bool { return n.cfg.Volumes && n.AllowsGracefulStop() }

func (n *Native) checkVolumeRoot() (string, error) {
	root := filepath.Join(n.cfg.Root, "volumes")
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", nativeProblem("VOLUME_UNAVAILABLE", "Private local volume storage is unavailable.", 503)
	}
	return root, nil
}

func (n *Native) initVolumes() error {
	if !n.cfg.Volumes {
		return nil
	}
	if !n.AllowsGracefulStop() {
		return errors.New("Native volumes require controlled shutdown")
	}
	if err := trustedNativePath(volumeFormatter, 0, true); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(n.cfg.Root, "volumes"), 0700); err != nil && !os.IsExist(err) {
		return err
	}
	_, err := n.checkVolumeRoot()
	return err
}

func (n *Native) volumeDirectory(tenant, id string) (string, error) {
	if !nativeWorkspaceID.MatchString(tenant) || !volumeID.MatchString(id) {
		return "", nativeProblem("INVALID_ARGUMENT", "Invalid volume identity.", 400)
	}
	root, err := n.checkVolumeRoot()
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(tenant + "\x00" + id))
	return filepath.Join(root, hex.EncodeToString(key[:])), nil
}

func volumeError() *Error {
	return nativeProblem("ATTACHMENT_UNCERTAIN", "The disk owner, generation or exclusive access could not be verified.", 409)
}
func checkedVolumeFile(path string, flags int) (*os.File, error) {
	f, err := os.OpenFile(path, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, volumeError()
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0600 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		f.Close()
		return nil, volumeError()
	}
	return f, nil
}

func volumeMetadata(dir string) (VolumeReceipt, error) {
	var v VolumeReceipt
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return v, volumeError()
	}
	f, err := checkedVolumeFile(filepath.Join(dir, "receipt.json"), os.O_RDONLY)
	if err != nil {
		return v, err
	}
	defer f.Close()
	if json.NewDecoder(io.LimitReader(f, 4096)).Decode(&v) != nil || !filesystemID.MatchString(v.FilesystemID) || !volumeID.MatchString(v.VolumeID) ||
		v.SizeMiB < MinVolumeMiB || v.SizeMiB > MaxVolumeMiB || v.Epoch < 0 || v.OwnerID != "" && !nativeID.MatchString(v.OwnerID) {
		return VolumeReceipt{}, volumeError()
	}
	return v, nil
}

func writeVolumeMetadata(dir string, v VolumeReceipt) error {
	f, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := errors.Join(json.NewEncoder(f).Encode(v), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, "receipt.json")); err != nil {
		return err
	}
	return syncNativeDirectory(dir)
}

func openExclusiveVolume(dir string, v VolumeReceipt) (*os.File, error) {
	if v.OwnerID != "" {
		return nil, volumeError()
	}
	f, err := checkedVolumeFile(filepath.Join(dir, "disk.ext4"), os.O_RDWR)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || st.Size() != int64(v.SizeMiB)<<20 || unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		f.Close()
		return nil, volumeError()
	}
	return f, nil
}

func digestVolume(ctx context.Context, f *os.File, dst io.Writer, size int) (string, error) {
	n := int64(size) << 20
	h := sha256.New()
	count, err := io.Copy(io.MultiWriter(h, dst), &contextReader{ctx, io.LimitReader(f, n+1)})
	if err != nil || count != n {
		return "", nativeProblem("VOLUME_CHECKSUM_MISMATCH", "The offline volume copy is incomplete.", 409)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func freeVolumeSpace(dir string, size int64) error {
	var stat unix.Statfs_t
	if unix.Statfs(dir, &stat) != nil || size < 0 || int64(stat.Bavail)*stat.Bsize < size+(64<<20) {
		return nativeProblem("VOLUME_CAPACITY_EXCEEDED", "The Native Host has insufficient free disk space.", 409)
	}
	return nil
}

func (n *Native) Volume(ctx context.Context, r VolumeRequest) (VolumeReceipt, error) {
	var none VolumeReceipt
	if !n.AllowsVolumes() {
		return none, nativeProblem("UNSUPPORTED_CAPABILITY", "Native volumes are disabled.", 422)
	}
	n.volumeMu.Lock()
	defer n.volumeMu.Unlock()
	dir, err := n.volumeDirectory(r.TenantID, r.VolumeID)
	if err != nil {
		return none, err
	}
	if r.SizeMiB < MinVolumeMiB || r.SizeMiB > MaxVolumeMiB || !filesystemID.MatchString(r.FilesystemID) || r.Epoch < 0 {
		return none, nativeProblem("INVALID_ARGUMENT", "Invalid volume capacity or filesystem identity.", 400)
	}
	if err := ctx.Err(); err != nil {
		return none, err
	}
	if r.Action == "create" || r.Action == "backup" || r.Action == "restore" {
		if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			if r.ObserveOnly {
				return none, nativeUnknown()
			}
			return n.createVolume(ctx, r, dir)
		}
	} else if r.Action == "delete" {
		if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			if _, err := os.Lstat(dir + ".deleted"); err == nil {
				return deletionReceipt(dir+".deleted", r)
			}
			if _, err := os.Lstat(dir + ".deleting"); err == nil {
				if r.ObserveOnly {
					return none, nativeUnknown()
				}
				return finishVolumeDeletion(dir, r)
			}
		}
	}
	v, err := volumeMetadata(dir)
	if err != nil || v.VolumeID != r.VolumeID || v.FilesystemID != r.FilesystemID || (r.Action != "backup" && r.Action != "observe" && r.Action != "fence" && v.Epoch != r.Epoch) {
		return none, volumeError()
	}
	if r.Action == "observe" && v.OwnerID != "" {
		return v, nil
	}
	disk, err := openExclusiveVolume(dir, v)
	// A crash between fallocate and publishing the receipt may leave only
	// this exact larger length behind. Never accept intermediate lengths.
	if err != nil && r.Action == "extend" && !r.ObserveOnly && v.SizeMiB < r.SizeMiB {
		grown := v
		grown.SizeMiB = r.SizeMiB
		if disk, err = openExclusiveVolume(dir, grown); err == nil {
			grown.SHA256 = ""
			defer disk.Close()
			if err := errors.Join(disk.Sync(), writeVolumeMetadata(dir, grown)); err != nil {
				return none, nativeUnknown()
			}
			return grown, nil
		}
	}
	if err != nil {
		return none, err
	}
	defer disk.Close()
	if r.ObserveOnly && (r.Action == "fence" || r.Action == "extend" && v.SizeMiB != r.SizeMiB) {
		return none, nativeUnknown()
	}
	if v.SizeMiB != r.SizeMiB && r.Action != "extend" {
		return none, volumeError()
	}
	switch r.Action {
	case "fence":
		if v.VolumeID[:4] != "vol_" || (v.Epoch != r.Epoch && v.Epoch+1 != r.Epoch) {
			return none, volumeError()
		}
		if v.Epoch != r.Epoch {
			v.Epoch = r.Epoch
			if err := writeVolumeMetadata(dir, v); err != nil {
				return none, nativeUnknown()
			}
		}
		return v, nil
	case "create", "backup", "restore", "observe":
		if r.Action == "backup" || r.Action == "restore" {
			digest, err := digestVolume(ctx, disk, io.Discard, v.SizeMiB)
			if err != nil || digest != v.SHA256 || (r.Action == "restore" && digest != r.SourceSHA256) {
				return none, volumeError()
			}
		}
		return v, nil
	case "verify":
		digest, err := digestVolume(ctx, disk, io.Discard, v.SizeMiB)
		if err != nil {
			return none, err
		}
		if r.SourceSHA256 != "" && digest != r.SourceSHA256 {
			return none, nativeProblem("VOLUME_CHECKSUM_MISMATCH", "The volume backup digest differs from its sealed receipt.", 409)
		}
		v.SHA256 = digest
		return v, nil
	case "extend":
		if v.SizeMiB > r.SizeMiB || v.VolumeID[:4] != "vol_" {
			return none, nativeProblem("INVALID_ARGUMENT", "Only growth of a detached writable disk is supported.", 400)
		}
		if v.SizeMiB == r.SizeMiB {
			return v, nil
		}
		if err := freeVolumeSpace(dir, int64(r.SizeMiB-v.SizeMiB)<<20); err != nil {
			return none, err
		}
		if err := unix.Fallocate(int(disk.Fd()), 0, 0, int64(r.SizeMiB)<<20); err != nil {
			return none, nativeProblem("VOLUME_CAPACITY_EXCEEDED", "The volume could not reserve its requested capacity.", 409)
		}
		v.SizeMiB, v.SHA256 = r.SizeMiB, ""
		if err := errors.Join(disk.Sync(), writeVolumeMetadata(dir, v)); err != nil {
			return none, nativeUnknown()
		}
		return v, nil
	case "delete":
		if r.ObserveOnly || !time.Now().Before(r.NotAfter) {
			if !r.NotAfter.IsZero() && !time.Now().Before(r.NotAfter) {
				return none, nativeProblem("VOLUME_DELETE_EXPIRED", "Approval expired while the original detached disk was still present.", 409)
			}
			return none, nativeUnknown()
		}
		if err := disk.Close(); err != nil {
			return none, nativeUnknown()
		}
		if err := unix.Renameat2(unix.AT_FDCWD, dir, unix.AT_FDCWD, dir+".deleting", unix.RENAME_NOREPLACE); err != nil {
			return none, nativeUnknown()
		}
		return finishVolumeDeletion(dir, r)
	}
	return none, nativeProblem("INVALID_ARGUMENT", "Unknown volume action.", 400)
}

func deletionReceipt(dir string, r VolumeRequest) (VolumeReceipt, error) {
	v, err := volumeMetadata(dir)
	if err != nil || v.OwnerID != "" || v.VolumeID != r.VolumeID || v.SizeMiB != r.SizeMiB || v.Epoch != r.Epoch || v.FilesystemID != r.FilesystemID {
		return VolumeReceipt{}, volumeError()
	}
	if _, err := os.Lstat(filepath.Join(dir, "disk.ext4")); !errors.Is(err, os.ErrNotExist) {
		return VolumeReceipt{}, volumeError()
	}
	return v, nil
}

func finishVolumeDeletion(dir string, r VolumeRequest) (VolumeReceipt, error) {
	var none VolumeReceipt
	pending := dir + ".deleting"
	v, err := volumeMetadata(pending)
	if err != nil || v.VolumeID != r.VolumeID || v.SizeMiB != r.SizeMiB || v.Epoch != r.Epoch || v.FilesystemID != r.FilesystemID || v.OwnerID != "" {
		return none, volumeError()
	}
	if _, err := os.Lstat(filepath.Join(pending, "disk.ext4")); !errors.Is(err, os.ErrNotExist) {
		disk, err := openExclusiveVolume(pending, v)
		if err != nil {
			return none, nativeUnknown()
		}
		defer disk.Close()
		if err := os.Remove(disk.Name()); err != nil {
			return none, nativeUnknown()
		}
	}
	if err := syncNativeDirectory(pending); err != nil {
		return none, nativeUnknown()
	}
	if err := unix.Renameat2(unix.AT_FDCWD, pending, unix.AT_FDCWD, dir+".deleted", unix.RENAME_NOREPLACE); err != nil {
		return none, nativeUnknown()
	}
	if err := syncNativeDirectory(filepath.Dir(dir)); err != nil {
		return none, nativeUnknown()
	}
	return deletionReceipt(dir+".deleted", r)
}

func (n *Native) createVolume(ctx context.Context, r VolumeRequest, dir string) (VolumeReceipt, error) {
	var none VolumeReceipt
	if _, err := os.Lstat(dir + ".deleted"); !errors.Is(err, os.ErrNotExist) {
		return none, volumeError()
	}
	if _, err := os.Lstat(dir + ".deleting"); !errors.Is(err, os.ErrNotExist) {
		return none, volumeError()
	}
	if err := freeVolumeSpace(filepath.Dir(dir), int64(r.SizeMiB)<<20); err != nil {
		return none, err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dir), ".creating-")
	if err != nil {
		return none, nativeUnknown()
	}
	defer os.RemoveAll(stage)
	path := filepath.Join(stage, "disk.ext4")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return none, nativeUnknown()
	}
	defer f.Close()
	v := VolumeReceipt{VolumeID: r.VolumeID, SizeMiB: r.SizeMiB, FilesystemID: r.FilesystemID}
	if err := unix.Fallocate(int(f.Fd()), 0, 0, int64(r.SizeMiB)<<20); err != nil {
		return none, nativeProblem("VOLUME_CAPACITY_EXCEEDED", "Disk capacity reservation failed.", 409)
	}
	if r.Action == "create" {
		if r.VolumeID[:4] != "vol_" || r.SourceID != "" {
			return none, volumeError()
		}
		if err := trustedNativePath(volumeFormatter, 0, true); err != nil {
			return none, volumeError()
		}
		id := v.FilesystemID
		uuid := fmt.Sprintf("%s-%s-%s-%s-%s", id[:8], id[8:12], id[12:16], id[16:20], id[20:])
		cmd := exec.CommandContext(ctx, volumeFormatter, "-q", "-t", "ext4", "-b", "4096", "-m", "0", "-E", "nodiscard,lazy_itable_init=0,lazy_journal_init=0", "-U", uuid, "-F", path)
		cmd.Env = []string{"PATH=/usr/sbin:/usr/bin", "LANG=C"}
		if cmd.Run() != nil {
			return none, nativeProblem("VOLUME_FORMAT_FAILED", "The empty disk could not be formatted.", 503)
		}
	} else {
		source, err := n.volumeDirectory(r.TenantID, r.SourceID)
		if err != nil || r.SourceID == r.VolumeID || r.Action == "backup" && (r.SourceID[:4] != "vol_" || r.VolumeID[:4] != "bak_") ||
			r.Action == "restore" && (r.SourceID[:4] != "bak_" || r.VolumeID[:4] != "vol_" || !nativeDigest.MatchString(r.SourceSHA256)) {
			return none, volumeError()
		}
		origin, err := volumeMetadata(source)
		if err != nil || origin.VolumeID != r.SourceID || origin.FilesystemID != r.FilesystemID || origin.SizeMiB != r.SizeMiB || origin.Epoch != r.Epoch {
			return none, volumeError()
		}
		original, err := openExclusiveVolume(source, origin)
		if err != nil {
			return none, err
		}
		defer original.Close()
		v.SHA256, err = digestVolume(ctx, original, f, r.SizeMiB)
		if err != nil || r.Action == "restore" && (v.SHA256 != origin.SHA256 || v.SHA256 != r.SourceSHA256) {
			return none, nativeProblem("VOLUME_CHECKSUM_MISMATCH", "The backup does not match its recorded SHA-256.", 409)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return none, nativeUnknown()
		}
		if actual, err := digestVolume(ctx, f, io.Discard, r.SizeMiB); err != nil || actual != v.SHA256 {
			return none, nativeProblem("VOLUME_CHECKSUM_MISMATCH", "Read-back of the independent volume failed.", 409)
		}
	}
	if err := errors.Join(f.Sync(), writeVolumeMetadata(stage, v)); err != nil {
		return none, nativeUnknown()
	}
	if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, dir, unix.RENAME_NOREPLACE); err != nil {
		return none, nativeUnknown()
	}
	if err := syncNativeDirectory(filepath.Dir(dir)); err != nil {
		return none, nativeUnknown()
	}
	return v, nil
}

// Reserve the physical owner before moving the single disk into the jail.
// A second request cannot bind it during the move, even after a lost reply.
func (n *Native) mountVolume(vm *nativeVM) error {
	a := vm.instance.Volume
	if a == nil {
		return nil
	}
	if !n.AllowsVolumes() || !nativeWorkspaceID.MatchString(a.SandboxID) || !volumeID.MatchString(a.VolumeID) || a.VolumeID[:4] != "vol_" || vm.workspace != nil {
		return volumeError()
	}
	n.volumeMu.Lock()
	defer n.volumeMu.Unlock()
	dir, err := n.volumeDirectory(a.TenantID, a.VolumeID)
	if err != nil {
		return err
	}
	v, err := volumeMetadata(dir)
	if err != nil || v.OwnerID != "" || v.Epoch >= a.Epoch || v.VolumeID != a.VolumeID || v.FilesystemID != a.FilesystemID || v.SizeMiB != a.SizeMiB {
		return volumeError()
	}
	disk, err := openExclusiveVolume(dir, v)
	if err != nil {
		return err
	}
	vm.volumeLock = disk
	v.OwnerID, v.Epoch, v.SHA256 = vm.instance.ID, a.Epoch, ""
	st, err := disk.Stat()
	if err != nil {
		return err
	}
	stat := st.Sys().(*syscall.Stat_t)
	v.Device, v.Inode, v.UID, v.GID = stat.Dev, stat.Ino, stat.Uid, stat.Gid
	if !n.direct {
		v.UID, v.GID = uint32(n.cfg.FirstUID+vm.slot), uint32(n.cfg.FirstGID+vm.slot)
	}
	if err := writeVolumeMetadata(dir, v); err != nil {
		return err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, disk.Name(), unix.AT_FDCWD, filepath.Join(vm.jail, "work.ext4"), unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	if !n.direct {
		if err := disk.Chown(n.cfg.FirstUID+vm.slot, n.cfg.FirstGID+vm.slot); err != nil {
			return err
		}
	}
	return errors.Join(disk.Sync(), syncNativeDirectory(vm.jail), syncNativeDirectory(dir))
}

// Only a reaped, privately owned cgroup may return its drive to the inventory.
// A restart may find the drive on either side of the atomic move.
func (n *Native) returnVolume(jail string, instance Instance, held *os.File) error {
	a := instance.Volume
	if a == nil {
		return nil
	}
	n.volumeMu.Lock()
	defer n.volumeMu.Unlock()
	dir, err := n.volumeDirectory(a.TenantID, a.VolumeID)
	if err != nil {
		return err
	}
	v, err := volumeMetadata(dir)
	if err != nil || v.VolumeID != a.VolumeID || v.FilesystemID != a.FilesystemID || v.SizeMiB != a.SizeMiB {
		return volumeError()
	}
	source := filepath.Join(jail, "work.ext4")
	dst := filepath.Join(dir, "disk.ext4")
	_, err = os.Lstat(source)
	moved := errors.Is(err, os.ErrNotExist)
	if moved {
		if v.OwnerID != instance.ID {
			if held != nil {
				held.Close()
			}
			return nil
		}
		source = dst
	}
	if v.OwnerID != instance.ID || v.Epoch != a.Epoch {
		return volumeError()
	}
	f, err := os.OpenFile(source, os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return volumeError()
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1 || st.Size() != int64(a.SizeMiB)<<20 {
		return volumeError()
	}
	stat := st.Sys().(*syscall.Stat_t)
	// A crash may precede the initial chown or follow the final chown.
	if v.Inode == 0 || stat.Dev != v.Device || stat.Ino != v.Inode || st.Mode().Perm() != 0600 ||
		(stat.Uid != v.UID || stat.Gid != v.GID) && (stat.Uid != uint32(os.Geteuid()) || stat.Gid != uint32(os.Getegid())) {
		return volumeError()
	}
	if held != nil {
		original, err := held.Stat()
		if err != nil || !os.SameFile(st, original) {
			return volumeError()
		}
	} else if unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return volumeError()
	}
	if !moved {
		if err := unix.Renameat2(unix.AT_FDCWD, source, unix.AT_FDCWD, dst, unix.RENAME_NOREPLACE); err != nil {
			return err
		}
		if err := syncNativeDirectory(jail); err != nil {
			return err
		}
	}
	if err := errors.Join(f.Chown(os.Geteuid(), os.Getegid()), f.Chmod(0600), f.Sync(), syncNativeDirectory(dir)); err != nil {
		return err
	}
	v.OwnerID = ""
	v.Device, v.Inode, v.UID, v.GID = 0, 0, 0, 0
	if err := writeVolumeMetadata(dir, v); err != nil {
		return err
	}
	if held != nil {
		return held.Close()
	}
	return nil
}

func (c *NativeClient) AllowsVolumes() bool { return c.info.Volumes }
func (c *NativeClient) Volume(ctx context.Context, request VolumeRequest) (VolumeReceipt, error) {
	if !c.AllowsVolumes() {
		return VolumeReceipt{}, nativeProblem("UNSUPPORTED_CAPABILITY", "Native volumes are disabled.", 422)
	}
	response, err := c.call(ctx, nativeRequest{Action: "volume", Volume: &request})
	if err != nil {
		return VolumeReceipt{}, err
	}
	if response.Volume == nil {
		return VolumeReceipt{}, nativeUnknown()
	}
	return *response.Volume, nil
}
