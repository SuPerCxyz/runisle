package runtime

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type nativeClaim struct {
	Resource     Instance
	Host         string
	CgroupParent string
	Workspace    *NativeWorkspaceOwner `json:",omitempty"`
}

type nativeWriterKey struct{ tenant, workspace string }

func (owner NativeWorkspaceOwner) writerKey() nativeWriterKey {
	return nativeWriterKey{owner.TenantID, owner.Binding.WorkspaceID}
}

// Called at startup or under n.mu. Keep stopped claims in the high-water
// mark so a delayed create cannot regain ownership after a Host restart.
func (n *Native) rememberWriter(owner NativeWorkspaceOwner) {
	if n.workspaceEpoch == nil {
		n.workspaceEpoch = make(map[nativeWriterKey]int64)
	}
	key := owner.writerKey()
	n.workspaceEpoch[key] = max(n.workspaceEpoch[key], owner.Binding.LeaseEpoch)
}

func (n *Native) reserveWriter(owner NativeWorkspaceOwner) error {
	key := owner.writerKey()
	if owner.Binding.LeaseEpoch <= n.workspaceEpoch[key] {
		problem := nativeProblem("SYNC_CONFLICT", "The Workspace writer epoch is stale.", 409)
		problem.NotDispatched = true
		return problem
	}
	for _, vm := range n.vms {
		// workspace is immutable until the VM is removed after verified cleanup.
		if vm.workspace != nil && vm.workspace.writerKey() == key {
			problem := nativeProblem("WORKSPACE_BUSY", "The previous Native writer has not been released.", 409)
			problem.NotDispatched = true
			return problem
		}
	}
	n.rememberWriter(owner)
	return nil
}

var nativeWorkspaceID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

func validNativeWorkspaceOwner(owner NativeWorkspaceOwner) bool {
	return nativeWorkspaceID.MatchString(owner.TenantID) && nativeWorkspaceID.MatchString(owner.ProjectID) &&
		nativeWorkspaceID.MatchString(owner.SandboxID) && owner.Binding.Valid()
}

// Jailer reopens the executable by path. A writable ancestor would allow an
// unprivileged caller to replace the file between hash verification and launch.
func trustedNativePath(path string, owner uint32, file bool) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("Native path must be absolute and canonical")
	}
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if info.Sys().(*syscall.Stat_t).Uid != owner || info.Mode().Perm()&0022 != 0 {
			return errors.New("Native trusted path must be owned by the Host Agent and protected from other writers")
		}
		if current == path && file {
			if !info.Mode().IsRegular() || info.Mode().Perm()&0100 == 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
				return errors.New("Native executable must be a regular file without set-ID bits")
			}
		} else if !info.IsDir() {
			return errors.New("Native trusted path contains a symlink or non-directory component")
		}
		if current == "/" {
			return nil
		}
	}
}

func nativeHostID(dir string) (string, error) {
	path := filepath.Join(dir, "host.id")
	id, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		id = []byte(rand.Text())
		if err := writeNewNativeFile(path, id); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	if !nativeID.Match(id) {
		return "", errors.New("invalid Native Host Agent identity")
	}
	return string(id), nil
}

func writeNewNativeFile(name string, data []byte) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return syncNativeDirectory(filepath.Dir(name))
}

func syncNativeDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (n *Native) loadClaim(id string) (nativeClaim, error) {
	var receipt nativeClaim
	raw, err := os.ReadFile(filepath.Join(n.cfg.Root, "claims", id+".json"))
	if err != nil {
		return receipt, err
	}
	if json.Unmarshal(raw, &receipt) != nil || receipt.Resource.ID != id || receipt.Host != n.fingerprint ||
		receipt.CgroupParent != n.cfg.ParentCgroup || receipt.Workspace != nil && !validNativeWorkspaceOwner(*receipt.Workspace) {
		return receipt, errors.New("Native resource claim has no matching host and cgroup ownership")
	}
	return receipt, nil
}

// Only the private, durable claim can authorize a cgroup-wide kill on restart.
// The pinned Jailer joins this cgroup before it drops UID and GID.
func (n *Native) recoverClaims(ctx context.Context) error {
	names, err := os.ReadDir(filepath.Join(n.cfg.Root, "claims"))
	if err != nil {
		return err
	}
	for _, entry := range names {
		if strings.HasPrefix(entry.Name(), ".receipt-") && entry.Type().IsRegular() {
			if err := os.Remove(filepath.Join(n.cfg.Root, "claims", entry.Name())); err != nil {
				return err
			}
			continue
		}
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !nativeID.MatchString(id) {
			return errors.New("unexpected file in the Native claims directory")
		}
		receipt, err := n.loadClaim(id)
		if err != nil {
			return err
		}
		if receipt.Workspace != nil {
			n.rememberWriter(*receipt.Workspace)
		}
		if receipt.Resource.State == "stopped" {
			continue
		}
		if n.direct {
			return errors.New("an earlier direct VMM smoke did not leave a cleanup receipt")
		}
		dir := filepath.Join("/sys/fs/cgroup", n.cfg.ParentCgroup, id)
		if err := reapNativeCgroup(ctx, dir); err != nil {
			return fmt.Errorf("Native recovery could not reap an owned cgroup: %w", err)
		}
		jail := filepath.Join(n.cfg.Root, "j", "firecracker", id)
		if receipt.Resource.Volume != nil {
			if err := n.returnVolume(filepath.Join(jail, "root"), receipt.Resource, nil); err != nil {
				return err
			}
		}
		if receipt.Workspace != nil {
			asset, err := n.preserveWorkspaceDisk(filepath.Join(jail, "root"), id, *receipt.Workspace)
			if err != nil {
				return fmt.Errorf("Native recovery could not preserve an owned workspace disk: %w", err)
			}
			receipt.Resource.WorkspaceRecovery = asset
		}
		if err := os.RemoveAll(jail); err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(n.cfg.Root, "vms", id)); err != nil {
			return err
		}
		receipt.Resource.State = "stopped"
		if err := n.writeClaim(receipt); err != nil {
			return err
		}
	}
	return nil
}

// The caller has reaped every process that could use the source drive before
// moving it. The recovery directory is private even before file ownership changes.
func (n *Native) preserveWorkspaceDisk(jail, id string, workspace NativeWorkspaceOwner) (*NativeWorkspaceRecovery, error) {
	directory := filepath.Join(n.cfg.Root, "recovery")
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("Native recovery directory is not private")
	}
	source := filepath.Join(jail, "work.ext4")
	destination := filepath.Join(directory, id+".ext4")
	disk, err := os.OpenFile(source, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		source = ""
		disk, err = os.OpenFile(destination, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	defer disk.Close()
	info, err = disk.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Size() == 0 {
		return nil, errors.New("Native recovery drive is not a nonempty, exclusive regular file")
	}
	if source != "" {
		if err := unix.Renameat2(unix.AT_FDCWD, source, unix.AT_FDCWD, destination, unix.RENAME_NOREPLACE); err != nil {
			return nil, err
		}
		if err := syncNativeDirectory(jail); err != nil {
			return nil, err
		}
	}
	if err := disk.Chown(os.Geteuid(), os.Getegid()); err != nil {
		return nil, err
	}
	if err := errors.Join(disk.Chmod(0600), disk.Sync(), syncNativeDirectory(directory)); err != nil {
		return nil, err
	}
	return &NativeWorkspaceRecovery{ID: id, Size: info.Size(), PreservedAt: time.Now().UTC(), NativeWorkspaceOwner: workspace}, nil
}

func reapNativeCgroup(ctx context.Context, path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != 0 || info.Mode().Perm()&0022 != 0 {
		return errors.New("Native recovery could not confirm cgroup ownership")
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil || stat.Type != unix.CGROUP2_SUPER_MAGIC {
		return errors.New("Native recovery requires a cgroup v2 filesystem")
	}
	if err := os.WriteFile(filepath.Join(path, "cgroup.kill"), []byte("1"), 0); err != nil {
		return err
	}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := os.Remove(path)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if !errors.Is(err, unix.EBUSY) && !errors.Is(err, unix.ENOTEMPTY) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
