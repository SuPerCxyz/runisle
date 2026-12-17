//go:build linux

package connector

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"runisle/internal/platform"
)

var errNoBirth = errors.New("the Connector requires Linux statx birth times and mount identity for the authorized root, source and private state; use explicit sync on unsupported filesystems")

type directoryFD struct {
	file *os.File
	id   unix.Statx_t
}

func fingerprintFD(f *os.File) (unix.Statx_t, error) {
	var stat unix.Statx_t
	const flags = unix.STATX_BTIME | unix.STATX_INO | unix.STATX_MNT_ID | unix.STATX_NLINK | unix.STATX_MODE | unix.STATX_UID
	if unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, flags, &stat) != nil || stat.Mask&flags != flags || stat.Btime.Sec <= 0 {
		return stat, errNoBirth
	}
	return stat, nil
}

func describe(v unix.Statx_t) string {
	return fmt.Sprintf("%d/%d/%d/%d/%d/%d/%d", v.Dev_major, v.Dev_minor, v.Mnt_id, v.Ino, v.Btime.Sec, v.Btime.Nsec, v.Uid)
}

func openSafeDir(parent int, path string, child bool) (*directoryFD, error) {
	how := unix.OpenHow{Flags: unix.O_DIRECTORY | unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW, Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS}
	if child {
		how.Resolve |= unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV
	}
	fd, err := unix.Openat2(parent, path, &how)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) {
		return nil, errors.New("the Connector requires openat2 to verify authorized roots; use explicit sync on this system")
	}
	if err != nil {
		return nil, errDirectoryAuthorization
	}
	f := os.NewFile(uintptr(fd), "directory")
	info, err := fingerprintFD(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &directoryFD{f, info}, nil
}

func authorizedDirs(input LocalAccess) (*directoryFD, *directoryFD, *directoryFD, error) {
	clean := func(name string) bool { return filepath.IsAbs(name) && filepath.Clean(name) == name && name != "/" }
	if !clean(input.Root) || !clean(input.AuthorizedRoot) || !clean(input.State) || input.Root == input.State || input.AuthorizedRoot == input.State ||
		strings.HasPrefix(input.State, input.AuthorizedRoot+"/") || strings.HasPrefix(input.AuthorizedRoot, input.State+"/") {
		return nil, nil, nil, errDirectoryAuthorization
	}
	rel, err := filepath.Rel(input.AuthorizedRoot, input.Root)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, nil, nil, errDirectoryAuthorization
	}
	parent, err := openSafeDir(unix.AT_FDCWD, input.AuthorizedRoot, false)
	if err != nil {
		return nil, nil, nil, err
	}
	child, err := openSafeDir(int(parent.file.Fd()), rel, true)
	if err != nil {
		parent.file.Close()
		return nil, nil, nil, err
	}
	state, err := openSafeDir(unix.AT_FDCWD, input.State, false)
	if err == nil && (state.id.Uid != uint32(os.Geteuid()) || state.id.Mode&07777 != 0700) {
		state.file.Close()
		err = errDirectoryAuthorization
	}
	if err != nil {
		parent.file.Close()
		child.file.Close()
		return nil, nil, nil, err
	}
	return parent, child, state, nil
}

func (d *directoryGrant) access(create bool) (*os.Root, *os.File, error) {
	parent, child, state, err := authorizedDirs(d.input)
	if err != nil {
		return nil, nil, err
	}
	defer parent.file.Close()
	defer child.file.Close()
	defer state.file.Close()
	// Keep the opened inode pinned. Never reopen via a caller-controlled path.
	root, err := os.OpenRoot("/proc/self/fd/" + strconv.Itoa(int(child.file.Fd())))
	if err != nil {
		return nil, nil, errDirectoryAuthorization
	}
	mode := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	if create {
		mode = unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_CLOEXEC
	}
	fd, err := unix.Openat(int(state.file.Fd()), grantFile, mode, 0600)
	if err != nil {
		root.Close()
		return nil, nil, errDirectoryAuthorization
	}
	f := os.NewFile(uintptr(fd), grantFile)
	stat, err := fingerprintFD(f)
	if err != nil || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 || stat.Mode&(unix.S_IFMT|07777) != unix.S_IFREG|0600 || stat.Mnt_id != state.id.Mnt_id {
		root.Close()
		f.Close()
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, errDirectoryAuthorization
	}
	fingerprint := sha256.Sum256([]byte("runisle.local/v1:" + describe(parent.id) + ":" + describe(child.id) + ":" + describe(state.id) + ":" + describe(stat)))
	if d.directory != ([32]byte{}) && d.directory != fingerprint {
		root.Close()
		f.Close()
		return nil, nil, errDirectoryAuthorization
	}
	d.directory = fingerprint
	return root, f, nil
}

// A bind mount or hard link must not turn an approved subtree into an
// implicit grant to another location. Symlinks are recorded as link text.
func inspectBoundEntry(root *os.Root, name string, entry fs.DirEntry) error {
	if entry.Type()&fs.ModeSymlink != 0 {
		return nil
	}
	base, err := root.Open(".")
	if err != nil {
		return errDirectoryAuthorization
	}
	defer base.Close()
	fd, err := unix.Openat2(int(base.Fd()), name, &unix.OpenHow{Flags: unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	if err != nil {
		return errDirectoryAuthorization
	}
	defer unix.Close(fd)
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || (!entry.IsDir() && (stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1)) || (entry.IsDir() && stat.Mode&unix.S_IFMT != unix.S_IFDIR) {
		return errDirectoryAuthorization
	}
	return nil
}

// A Git subprocess must resolve the pinned directory while the parent
// descriptor is still open, including when the original path is renamed.
func localInputDigest(ctx context.Context, root *os.Root, policy Policy) (string, error) {
	policy.bound = true
	file, err := root.Open(".")
	if err != nil {
		return "", errDirectoryAuthorization
	}
	defer file.Close()
	pinned, err := os.OpenRoot("/proc/self/fd/" + strconv.Itoa(int(file.Fd())))
	if err != nil {
		return "", errDirectoryAuthorization
	}
	defer pinned.Close()
	git, err := inspectGit(ctx, pinned, policy)
	if err != nil {
		return "", errDirectoryAuthorization
	}
	snapshot, err := scan(ctx, pinned, policy, git)
	if err != nil {
		return "", errDirectoryAuthorization
	}
	manifest := platform.GitArchiveManifest{Files: snapshot.Files}
	if g := snapshot.Git; g != nil {
		manifest.HeadOID, manifest.BranchRef, manifest.ObjectFormat = g.HeadOID, g.BranchRef, g.ObjectFormat
		for _, entry := range g.Index {
			manifest.Index = append(manifest.Index, platform.GitIndexEntry(entry))
		}
	}
	return platform.ConnectorSourceDigest(manifest)
}

func openBoundRegular(root *os.Root, name string, expected fs.FileInfo) (*os.File, error) {
	parent, err := root.Open(".")
	if err != nil {
		return nil, errDirectoryAuthorization
	}
	defer parent.Close()
	fd, err := unix.Openat2(int(parent.Fd()), name, &unix.OpenHow{Flags: uint64(scanOpenFlags | unix.O_CLOEXEC), Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
	if err != nil {
		return nil, errDirectoryAuthorization
	}
	f := os.NewFile(uintptr(fd), "approved file")
	info, err := f.Stat()
	var stat unix.Stat_t
	if err != nil || !info.Mode().IsRegular() || unix.Fstat(fd, &stat) != nil || stat.Nlink != 1 {
		f.Close()
		return nil, errDirectoryAuthorization
	}
	if !sameFile(expected, info) {
		f.Close()
		return nil, errLocalChanged
	}
	return f, nil
}
