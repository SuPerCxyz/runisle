package platform

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

var errPreviewPath = errors.New("preview requires dedicated private socket directories, a trusted service uid and a private signing key")

// Open every path component without following a symlink. A dirfd pins the
// selected mount even if the parent path is replaced between checks.
func previewRoot(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || os.Geteuid() == 0 {
		return nil, errPreviewPath
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_MAGICLINKS | unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return nil, errPreviewPath
	}
	f := os.NewFile(uintptr(fd), "preview")
	st, ok := privateOwned(fd, unix.S_IFDIR)
	if !ok || st.Mode&07777 != 0700 || st.Gid != uint32(os.Getegid()) {
		f.Close()
		return nil, errPreviewPath
	}
	return f, nil
}

func previewSocketPath(dir *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), name)
}

func previewSocketInfo(dir *os.File, name string) (unix.Stat_t, error) {
	var st unix.Stat_t
	err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK || st.Mode&07777 != 0600 || st.Nlink != 1 ||
		st.Uid != uint32(os.Geteuid()) || st.Gid != uint32(os.Getegid()) {
		return st, errPreviewPath
	}
	return st, nil
}

func samePreviewSocket(dir *os.File, name string, prior unix.Stat_t) bool {
	st, err := previewSocketInfo(dir, name)
	return err == nil && st.Dev == prior.Dev && st.Ino == prior.Ino && st.Ctim == prior.Ctim
}

func trustedPreviewPeer(c net.Conn) bool {
	u, ok := c.(*net.UnixConn)
	if !ok {
		return false
	}
	raw, err := u.SyscallConn()
	if err != nil {
		return false
	}
	trusted := false
	err = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		// A peer in another container PID namespace may have pid 0. Require
		// service UID/GID in addition to the independent per-host key.
		trusted = err == nil && cred.Uid == uint32(os.Geteuid()) && cred.Gid == uint32(os.Getegid()) && cred.Uid != 0
	})
	return err == nil && trusted
}

type previewListener struct {
	*net.UnixListener
	dir     *os.File
	name    string
	socket  unix.Stat_t
	once    sync.Once
	dirLock sync.Mutex
}

func (l *previewListener) Close() error {
	var err error
	l.once.Do(func() {
		err = l.UnixListener.Close()
		l.dirLock.Lock()
		defer l.dirLock.Unlock()
		if samePreviewSocket(l.dir, l.name, l.socket) {
			err = errors.Join(err, unix.Unlinkat(int(l.dir.Fd()), l.name, 0))
		}
		err = errors.Join(err, l.dir.Close())
	})
	return err
}
func (l *previewListener) Accept() (net.Conn, error) {
	for {
		c, err := l.UnixListener.AcceptUnix()
		if err != nil {
			return nil, err
		}
		l.dirLock.Lock()
		valid := samePreviewSocket(l.dir, l.name, l.socket)
		l.dirLock.Unlock()
		if valid && trustedPreviewPeer(c) {
			return c, nil
		}
		c.Close()
	}
}

// The service account exclusively owns this directory. Never operate on a
// stale or replaced path. After a hard crash quarantine a stale socket while
// the deployment is stopped; a graceful stop unlinks only the original inode.
func ListenPreview(path string) (net.Listener, error) {
	name := filepath.Base(path)
	if name != "owner.sock" && name != "gateway.sock" || path != filepath.Clean(path) {
		return nil, errPreviewPath
	}
	dir, err := previewRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() {
		if dir != nil {
			dir.Close()
		}
	}()
	if unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return nil, errPreviewPath
	}
	if _, err := previewSocketInfo(dir, name); !errors.Is(err, unix.ENOENT) {
		return nil, errPreviewPath
	}
	unixListener, err := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: previewSocketPath(dir, name)})
	if err != nil {
		return nil, errPreviewPath
	}
	unixListener.SetUnlinkOnClose(false)
	fail := func() (net.Listener, error) { unixListener.Close(); return nil, errPreviewPath }
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fail()
	}
	defer unix.Close(fd)
	var first unix.Stat_t
	if unix.Fstat(fd, &first) != nil || first.Mode&unix.S_IFMT != unix.S_IFSOCK || first.Uid != uint32(os.Geteuid()) || first.Nlink != 1 ||
		os.Chmod(fmt.Sprintf("/proc/self/fd/%d", fd), 0600) != nil {
		return fail()
	}
	st, err := previewSocketInfo(dir, name)
	if err != nil || st.Dev != first.Dev || st.Ino != first.Ino {
		return fail()
	}
	out := &previewListener{UnixListener: unixListener, dir: dir, name: name, socket: st}
	dir = nil
	return out, nil
}

func dialPreviewOwner(ctx context.Context, path string) (net.Conn, error) {
	dir, err := previewRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	name := filepath.Base(path)
	st, err := previewSocketInfo(dir, name)
	if err != nil || name != "owner.sock" {
		return nil, errPreviewPath
	}
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", previewSocketPath(dir, name))
	if err != nil {
		return nil, errPreviewPath
	}
	if !samePreviewSocket(dir, name, st) || !trustedPreviewPeer(conn) {
		conn.Close()
		return nil, errPreviewPath
	}
	return conn, nil
}
