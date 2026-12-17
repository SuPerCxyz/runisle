package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

type localObjects struct {
	root *os.File
}

const readDirectory = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

func openLocalObjects(dir string) (*localObjects, error) {
	path, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if path == "/" {
		return nil, errors.New("a dedicated object directory is required")
	}
	// 自根目录逐层打开，创建子目录的操作始终绑定已核验的父目录。
	const traverse = unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Open("/", traverse, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, name := range parts {
		// 祖先目录只需搜索权限，私有对象根目录仍需读写和执行权限。
		flags := traverse
		if i == len(parts)-1 {
			flags = readDirectory
		}
		child, err := unix.Openat(fd, name, flags, 0)
		if errors.Is(err, unix.ENOENT) {
			if err = unix.Mkdirat(fd, name, 0700); err == nil || errors.Is(err, unix.EEXIST) {
				child, err = unix.Openat(fd, name, flags, 0)
			}
		}
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = child
	}
	root, err := privateDirectory(fd, path)
	if err != nil {
		return nil, err
	}
	return &localObjects{root: root}, nil
}

var errObjectPermissions = errors.New("object storage is not private to the service account")

func privateOwned(fd int, kind uint32) (unix.Stat_t, bool) {
	var info unix.Stat_t
	err := unix.Fstat(fd, &info)
	return info, err == nil && info.Mode&unix.S_IFMT == kind && info.Mode&0077 == 0 && info.Nlink > 0 && (kind != unix.S_IFDIR || info.Mode&0700 == 0700) && info.Uid == uint32(os.Geteuid())
}

func privateDirectory(fd int, name string) (*os.File, error) {
	dir := os.NewFile(uintptr(fd), name)
	if _, ok := privateOwned(fd, unix.S_IFDIR); !ok {
		dir.Close()
		return nil, errObjectPermissions
	}
	return dir, nil
}

func (s *Service) ConfigureObjects(dir string) error {
	if dir == "" {
		return nil
	}
	store, err := openLocalObjects(dir)
	if err != nil {
		return fmt.Errorf("configure object storage: %w", err)
	}
	s.objects = newObjectAccess(store, store.archiveScratch)
	return nil
}

func (s *localObjects) tenantDir(tenant string, create bool) (*os.File, error) {
	if !ValidID(tenant) {
		return nil, Invalid("Invalid tenant ID.")
	}
	root := int(s.root.Fd())
	if _, ok := privateOwned(root, unix.S_IFDIR); !ok {
		return nil, errObjectPermissions
	}
	if create {
		if err := unix.Mkdirat(root, tenant, 0700); err != nil && !errors.Is(err, unix.EEXIST) {
			return nil, err
		}
		if err := s.root.Sync(); err != nil {
			return nil, err
		}
	}
	fd, err := unix.Openat(root, tenant, readDirectory, 0)
	if err != nil {
		return nil, err
	}
	return privateDirectory(fd, tenant)
}

func readNamedObject(dir *os.File, name string, obj ObjectRef) (*os.File, error) {
	if !obj.valid() || name != obj.SHA256 && !exportFileID.MatchString(name) && !pendingObjectID.MatchString(name) {
		return nil, errObjectUnavailable
	}
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) {
		return nil, errObjectUnavailable
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	info, private := privateOwned(fd, unix.S_IFREG)
	if !private || info.Nlink != 1 || info.Size != obj.Size {
		f.Close()
		return nil, errObjectUnavailable
	}
	return f, nil
}

func (s *localObjects) available(ctx context.Context) bool {
	_, ok := privateOwned(int(s.root.Fd()), unix.S_IFDIR)
	return ctx.Err() == nil && ok
}

func (s *localObjects) close() error { return s.root.Close() }

func (s *localObjects) open(ctx context.Context, key objectKey, obj ObjectRef) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := s.tenantDir(key.tenant, false)
	if errors.Is(err, unix.ENOENT) {
		return nil, errObjectUnavailable
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return readNamedObject(dir, key.name, obj)
}

func readNamedArtifact(dir *os.File, name string, size int64) (*os.File, error) {
	if !exportFileID.MatchString(name) || size < 0 || size > MaxSandboxArtifactBytes {
		return nil, errObjectUnavailable
	}
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) {
		return nil, errObjectUnavailable
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), name)
	info, private := privateOwned(fd, unix.S_IFREG)
	if !private || info.Nlink != 1 || info.Size != size {
		f.Close()
		return nil, errObjectUnavailable
	}
	return f, nil
}

type artifactSectionReader struct {
	io.Reader
	file *os.File
}

func (r *artifactSectionReader) Close() error { return r.file.Close() }

func (s *localObjects) openRange(ctx context.Context, key objectKey, size, offset, length int64) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := s.tenantDir(key.tenant, false)
	if errors.Is(err, unix.ENOENT) {
		return nil, errObjectUnavailable
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	file, err := readNamedArtifact(dir, key.name, size)
	if err != nil {
		return nil, err
	}
	return &artifactSectionReader{Reader: io.NewSectionReader(file, offset, length), file: file}, nil
}

type localObjectWriter struct{ file, parent *os.File }

func (w localObjectWriter) Write(p []byte) (int, error) { return w.file.Write(p) }
func (w localObjectWriter) Close() error {
	err := errors.Join(w.file.Sync(), w.file.Close())
	if w.parent != nil {
		err = errors.Join(err, w.parent.Sync(), w.parent.Close())
	}
	return err
}

func (s *localObjects) create(ctx context.Context, key objectKey) (io.WriteCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := s.tenantDir(key.tenant, true)
	if err != nil {
		return nil, err
	}
	fd, err := unix.Openat(int(dir.Fd()), key.name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, errors.Join(err, dir.Close())
	}
	// Guest 导出在原名下生效，上传分块的最终目录项由 publish 同步。
	if !exportFileID.MatchString(key.name) {
		dir.Close()
		dir = nil
	}
	return localObjectWriter{file: os.NewFile(uintptr(fd), key.name), parent: dir}, nil
}

func (s *localObjects) publish(ctx context.Context, key objectKey, obj ObjectRef) error {
	dir, err := s.tenantDir(key.tenant, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	fd := int(dir.Fd())
	if err := unix.Renameat(fd, key.name, fd, obj.SHA256); err != nil {
		return err
	}
	return dir.Sync()
}

func (s *localObjects) remove(ctx context.Context, key objectKey) error {
	dir, err := s.tenantDir(key.tenant, false)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := unix.Unlinkat(int(dir.Fd()), key.name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return dir.Sync()
}

func (s *localObjects) reclaim(ctx context.Context, key objectKey, verify func() error) error {
	dir, err := s.tenantDir(key.tenant, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	var st unix.Stat_t
	if err = unix.Fstatat(int(dir.Fd()), key.name, &st, unix.AT_SYMLINK_NOFOLLOW); errors.Is(err, unix.ENOENT) {
		// A previous sweep may have synced the unlink before a database failure.
		return dir.Sync()
	}
	if err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		return errObjectPermissions
	}
	if err := verify(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var current unix.Stat_t
	if err = unix.Fstatat(int(dir.Fd()), key.name, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if current.Ino != st.Ino || current.Dev != st.Dev || current.Nlink != 1 {
		return errObjectPermissions
	}
	if err = unix.Unlinkat(int(dir.Fd()), key.name, 0); err != nil {
		return err
	}
	return dir.Sync()
}

func (s *localObjects) archiveScratch(ctx context.Context, tenant, name string) (archiveScratch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !ValidID(name) || !strings.HasPrefix(name, "archive_") {
		return nil, errObjectPermissions
	}
	dir, err := s.tenantDir(tenant, true)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_CREAT|unix.O_EXCL|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	if err := unix.Unlinkat(int(dir.Fd()), name, 0); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}
