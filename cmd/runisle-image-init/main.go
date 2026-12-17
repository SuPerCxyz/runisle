//go:build linux

// This init is booted from a separate read-only disk. Only the private copy
// of the target system is writable. It never sees projects or host mounts.
package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
	"runisle/internal/nativeguest"
)

const target = "/target"

func main() {
	if os.Getpid() != 1 || os.Geteuid() != 0 {
		os.Exit(1)
	}
	serve()
	unix.Sync()
	_ = unix.Reboot(unix.LINUX_REBOOT_CMD_RESTART)
	select {}
}

func serve() {
	fd, e := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if e != nil {
		return
	}
	defer unix.Close(fd)
	if unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: nativeguest.Port}) != nil || unix.Listen(fd, 1) != nil {
		return
	}
	child, peer, e := unix.Accept4(fd, unix.SOCK_CLOEXEC)
	if e != nil {
		return
	}
	conn := os.NewFile(uintptr(child), "factory")
	defer conn.Close()
	vm, ok := peer.(*unix.SockaddrVM)
	if !ok || vm.CID != unix.VMADDR_CID_HOST {
		return
	}
	reader := bufio.NewReaderSize(conn, 128<<10)
	line, e := reader.ReadSlice('\n')
	var action nativeguest.ImageAction
	if e != nil || json.Unmarshal(line, &action) != nil {
		return
	}
	if !rawExt4("/dev/vdb") || unix.Mount("/dev/vdb", target, "ext4", unix.MS_NODEV|unix.MS_NOSUID, "errors=remount-ro") != nil {
		_, _ = io.WriteString(conn, "filesystem\n")
		return
	}
	result := prepare(action, reader)
	unix.Sync()
	if unix.Unmount(target, 0) != nil {
		result = "busy"
	}
	if _, err := io.WriteString(conn, result+"\n"); err == nil {
		_, _ = reader.ReadByte()
	}
}

func prepare(action nativeguest.ImageAction, reader io.Reader) string {
	root, err := os.OpenRoot(target)
	if err != nil {
		return "root"
	}
	defer root.Close()
	return prepareRoot(root, action, reader)
}

func prepareRoot(root *os.Root, action nativeguest.ImageAction, reader io.Reader) string {
	if action.AutoCleanup {
		if autoCleanup(root) != nil {
			return "cleanup"
		}
	}
	for _, dir := range []string{"sbin", "usr/local/share", "proc", "sys/fs/cgroup", "tmp", "workspace", "dev", "run", "etc"} {
		if root.MkdirAll(dir, 0755) != nil {
			return "directory"
		}
	}
	if token := runtimeDirsProblem(root); token != "" {
		return token
	}
	if !identityFree(root) {
		return "identity"
	}
	if action.Script != "" {
		if len(action.Script) > 16<<10 || len(action.Packages) > 8 {
			return "input"
		}
		return offlineInstall(action, reader)
	}
	if action.Marker == "" || len(action.Marker) > 256 || len(action.Packages) != 0 {
		return "marker"
	}
	guest, e := os.ReadFile("/sbin/runisle-guest")
	if e != nil {
		return "agent"
	}
	if !replace(root, "sbin/runisle-guest", guest, 0555) || !replace(root, "usr/local/share/runisle-build", []byte(action.Marker), 0444) {
		return "inject"
	}
	return "sealed"
}

func runtimeDirsProblem(root *os.Root) string {
	for _, dir := range []string{"proc", "tmp", "workspace", "dev", "run"} {
		info, e := root.Lstat(dir)
		if e != nil || !info.IsDir() {
			return "mountpoint"
		}
		f, e := root.Open(dir)
		if e != nil {
			return "directory"
		}
		names, e := f.Readdirnames(2)
		if dir == "dev" && len(names) == 1 && names[0] == "pts" {
			_ = f.Close()
			pts, err := root.Lstat("dev/pts")
			if err != nil || !pts.IsDir() {
				return "dirty"
			}
			f, e = root.Open("dev/pts")
			if e != nil {
				return "dirty"
			}
			_, e = f.Readdirnames(1)
		}
		_ = f.Close()
		if !errors.Is(e, io.EOF) {
			return "dirty"
		}
	}
	return ""
}

// autoCleanup only touches the fixed, explicitly confirmed allowlist inside the
// copied target disk. Every path is resolved through os.Root so symlinks in the
// submitted image can never redirect operations outside the mounted copy.
func autoCleanup(root *os.Root) error {
	for _, item := range []struct {
		dir  string
		mode os.FileMode
	}{
		{"dev", 0755}, {"run", 0755}, {"proc", 0755}, {"workspace", 0755}, {"tmp", os.ModePerm | os.ModeSticky},
	} {
		if err := resetDir(root, item.dir, item.mode); err != nil {
			return err
		}
	}
	for _, name := range []string{
		"root/.ssh", "root/.viminfo", "root/.bash_history",
		"var/lib/systemd/random-seed", "var/lib/cloud/instances",
	} {
		if err := root.RemoveAll(name); err != nil {
			return err
		}
	}
	if err := removeSSHHostKeys(root); err != nil {
		return err
	}
	if err := root.MkdirAll("etc", 0755); err != nil {
		return err
	}
	if err := writeEmptyFile(root, "etc/machine-id"); err != nil {
		return err
	}
	return normalizeDBusMachineID(root)
}

func resetDir(root *os.Root, name string, mode os.FileMode) error {
	if err := root.RemoveAll(name); err != nil {
		return err
	}
	if err := root.Mkdir(name, mode.Perm()); err != nil {
		return err
	}
	// The helper has no /proc and its 6.1 guest kernel lacks fchmodat2, so
	// Root.Chmod cannot fall back through /proc/self/fd. Chmod the opened fd.
	dir, err := root.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(dir.Chmod(mode), dir.Close())
}

func removeSSHHostKeys(root *os.Root) error {
	info, err := root.Lstat("etc/ssh")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("etc/ssh is not a directory")
	}
	dir, err := root.Open("etc/ssh")
	if err != nil {
		return err
	}
	var names []string
	for {
		batch, e := dir.Readdirnames(32)
		for _, name := range batch {
			if strings.HasPrefix(name, "ssh_host_") {
				names = append(names, name)
			}
		}
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil {
			_ = dir.Close()
			return e
		}
	}
	if err := dir.Close(); err != nil {
		return err
	}
	for _, name := range names {
		if err := root.RemoveAll("etc/ssh/" + name); err != nil {
			return err
		}
	}
	return nil
}

func writeEmptyFile(root *os.Root, name string) error {
	if err := root.RemoveAll(name); err != nil {
		return err
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0444)
	if err != nil {
		return err
	}
	return errors.Join(f.Chmod(0444), f.Sync(), f.Close())
}

func normalizeDBusMachineID(root *os.Root) error {
	const name = "var/lib/dbus/machine-id"
	info, err := root.Lstat(name)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if link, readErr := root.Readlink(name); readErr == nil && (link == "/etc/machine-id" || link == "../../../etc/machine-id") {
				return nil
			}
		}
		if err := root.RemoveAll(name); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := root.MkdirAll("var/lib/dbus", 0755); err != nil {
		return err
	}
	if err := root.Symlink("../../../etc/machine-id", name); err == nil {
		return nil
	}
	return writeEmptyFile(root, name)
}

func replace(root *os.Root, name string, b []byte, mode os.FileMode) bool {
	if fi, err := root.Lstat(name); err == nil {
		if !fi.Mode().IsRegular() || root.Remove(name) != nil {
			return false
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return false
	}
	_, e := f.Write(b)
	return errors.Join(e, f.Chmod(mode), f.Sync(), f.Close()) == nil
}

var safePackage = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,119}$")

func offlineInstall(action nativeguest.ImageAction, reader io.Reader) string {
	// Package files and temporary state cannot enter the resulting image.
	for _, dir := range []string{"run", "tmp"} {
		where := filepath.Join(target, dir)
		if unix.Mount("tmpfs", where, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "size=550m,mode=1777") != nil {
			return "tmpfs"
		}
		defer unix.Unmount(where, 0)
	}
	path := target + "/run/runisle-packages"
	if os.Mkdir(path, 0700) != nil {
		return "packages"
	}
	for _, item := range action.Packages {
		if !safePackage.MatchString(item.Name) || item.Size < 1 || item.Size > 64<<20 {
			return "invalid"
		}
		f, e := os.OpenFile(filepath.Join(path, item.Name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0400)
		if e != nil {
			return "package"
		}
		h := sha256.New()
		_, e = io.CopyN(io.MultiWriter(f, h), reader, item.Size)
		if errors.Join(e, f.Close()) != nil || hex.EncodeToString(h.Sum(nil)) != item.SHA256 {
			return "digest"
		}
	}
	// No script output is returned to the host. The entire VM, including any
	// descendant processes, must exit before a second trusted VM can seal it.
	cmd := exec.Command("/bin/sh", "-eu", "-s")
	cmd.Stdin = strings.NewReader(action.Script)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin", "HOME=/tmp", "LANG=C", "DEBIAN_FRONTEND=noninteractive"}
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Chroot: target, Cloneflags: unix.CLONE_NEWPID | unix.CLONE_NEWNS | unix.CLONE_NEWNET, Pdeathsig: syscall.SIGKILL}
	if cmd.Run() != nil {
		return "script"
	}
	return "prepared"
}

// The ext4 driver can mount ext2/3 too. Inspect the candidate only inside the
// preparation VM and require a whole-device ext4 filesystem with extents.
func rawExt4(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil || size < 16<<20 || size > 8<<30 {
		return false
	}
	var sb [1024]byte
	if _, err := f.ReadAt(sb[:], 1024); err != nil {
		return false
	}
	le := binary.LittleEndian
	shift := le.Uint32(sb[24:])
	features := le.Uint32(sb[96:])
	if le.Uint16(sb[56:]) != 0xef53 || shift > 2 || features&0x40 == 0 {
		return false
	}
	blocks := uint64(le.Uint32(sb[4:]))
	if features&0x80 != 0 {
		blocks |= uint64(le.Uint32(sb[336:])) << 32
	}
	return blocks > 0 && blocks == uint64(size)>>(10+shift)
}

// Never silently erase identities from a submitted disk. Empty machine-id
// placeholders are acceptable. Reject common reused host state without
// reading any credentials, both before customization and on the sealing boot.
func identityFree(root *os.Root) bool {
	for _, name := range []string{"etc/machine-id", "var/lib/dbus/machine-id", "var/lib/systemd/random-seed"} {
		st, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil && name == "var/lib/dbus/machine-id" && st.Mode()&os.ModeSymlink != 0 {
			// A stock dbus symlink points to the already checked machine-id.
			link, err := root.Readlink(name)
			if err == nil && (link == "/etc/machine-id" || link == "../../../etc/machine-id") {
				continue
			}
		}
		if err != nil || !st.Mode().IsRegular() || st.Size() != 0 {
			return false
		}
	}
	for _, name := range []string{"etc/ssh", "root/.ssh", "var/lib/cloud/instances"} {
		st, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !st.IsDir() {
			return false
		}
		f, err := root.Open(name)
		if err != nil {
			return false
		}
		clean := identityDirectory(f, name == "etc/ssh")
		_ = f.Close()
		if !clean {
			return false
		}
	}
	return true
}
func identityDirectory(dir *os.File, sshConfig bool) bool {
	for {
		names, err := dir.Readdirnames(32)
		for _, name := range names {
			if !sshConfig || strings.HasPrefix(name, "ssh_host_") {
				return false
			}
		}
		if err != nil {
			return errors.Is(err, io.EOF)
		}
	}
}
