package guestarchive

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"

	"golang.org/x/sys/unix"
)

var (
	ErrFileConflict = errors.New("SYNC_CONFLICT")
	ErrFileLimit    = errors.New("GUEST_FILE_LIMIT")
	ErrFileRange    = errors.New("GUEST_FILE_RANGE")
)

func FileDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (q FileRequest) Valid() bool {
	if !ValidGuestFilePath(q.Path) {
		return false
	}
	if q.Tag == "" {
		return q.Limit > 0 && q.Limit <= MaxArtifactFileBytes && q.Offset >= 0 && q.Size == 0 && q.ExpectSHA256 == nil && q.TransferSHA256 == ""
	}
	return ValidDigest(q.Tag) && q.Offset == 0 && q.Limit == 0 && q.Size >= 0 && q.Size <= MaxArtifactFileBytes &&
		ValidDigest(q.TransferSHA256) && (q.ExpectSHA256 == nil || ValidDigest(*q.ExpectSHA256))
}

func ReadGuestFile(root *os.Root, name string) ([]byte, error) {
	if !ValidGuestFilePath(name) {
		return nil, ErrInvalid
	}
	dir, err := openWorkspaceDirectory(root, path.Dir(name))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	return readRegularFile(int(dir.Fd()), path.Base(name))
}

func openProtectedRegularFile(dir int, base string, maxBytes int64) (*os.File, unix.Stat_t, error) {
	fd, err := unix.Openat(dir, base, unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK|unix.O_RDONLY, 0)
	if err != nil {
		return nil, unix.Stat_t{}, &os.PathError{Op: "openat", Path: base, Err: err}
	}
	file := os.NewFile(uintptr(fd), base)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		file.Close()
		return nil, unix.Stat_t{}, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		file.Close()
		return nil, unix.Stat_t{}, ErrInvalid
	}
	if stat.Size < 0 || stat.Size > maxBytes {
		file.Close()
		return nil, unix.Stat_t{}, ErrFileLimit
	}
	return file, stat, nil
}

func sameFileStat(stat, end unix.Stat_t) bool {
	return end.Mode&unix.S_IFMT == unix.S_IFREG && end.Nlink == 1 && end.Size == stat.Size &&
		end.Ino == stat.Ino && end.Dev == stat.Dev && end.Ctim == stat.Ctim && end.Mtim == stat.Mtim
}

// Every component is bound to an open FD. Regular files with additional
// links could alias excluded workspace paths, even when the path is local.
func readRegularFile(dir int, base string) ([]byte, error) {
	file, stat, err := openProtectedRegularFile(dir, base, MaxArtifactFileBytes)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, stat.Size+1))
	if err != nil {
		return nil, err
	}
	var end unix.Stat_t
	if err := unix.Fstatat(dir, base, &end, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return nil, err
	}
	if int64(len(data)) != stat.Size || !sameFileStat(stat, end) {
		return nil, ErrFileConflict
	}
	return data, nil
}

func artifactFileVersion(stat unix.Stat_t) string {
	identity := fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d", stat.Dev, stat.Ino, stat.Size,
		stat.Mtim.Sec, stat.Mtim.Nsec, stat.Ctim.Sec, stat.Ctim.Nsec)
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:])
}

// StatGuestArtifactFile inspects a bounded file without reading its bytes.
// The version changes if the inode identity, size, mtime or ctime changes.
func StatGuestArtifactFile(root *os.Root, name string) (ArtifactFileInfo, error) {
	if !ValidGuestFilePath(name) {
		return ArtifactFileInfo{}, ErrInvalid
	}
	dir, err := openWorkspaceDirectory(root, path.Dir(name))
	if err != nil {
		return ArtifactFileInfo{}, err
	}
	defer dir.Close()
	base := path.Base(name)
	file, stat, err := openProtectedRegularFile(int(dir.Fd()), base, MaxSandboxArtifactBytes)
	if err != nil {
		return ArtifactFileInfo{}, err
	}
	_ = file.Close()
	var end unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), base, &end, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return ArtifactFileInfo{}, err
	}
	if !sameFileStat(stat, end) {
		return ArtifactFileInfo{}, ErrFileConflict
	}
	return ArtifactFileInfo{Path: name, Size: stat.Size, Version: artifactFileVersion(stat)}, nil
}

// ReadGuestArtifactRange reads at most ArtifactRangeChunk bytes from one
// offset. It rejects torn reads before and after pread without loading the
// complete file or hashing it in the Guest.
func ReadGuestArtifactRange(root *os.Root, name string, offset, limit int64, version string) (ArtifactRangeReceipt, []byte, error) {
	if !ValidGuestFilePath(name) || offset < 0 || limit < 1 || limit > ArtifactRangeChunk || !ValidDigest(version) {
		return ArtifactRangeReceipt{}, nil, ErrInvalid
	}
	dir, err := openWorkspaceDirectory(root, path.Dir(name))
	if err != nil {
		return ArtifactRangeReceipt{}, nil, err
	}
	defer dir.Close()
	base := path.Base(name)
	file, stat, err := openProtectedRegularFile(int(dir.Fd()), base, MaxSandboxArtifactBytes)
	if err != nil {
		return ArtifactRangeReceipt{}, nil, err
	}
	defer file.Close()
	if artifactFileVersion(stat) != version {
		return ArtifactRangeReceipt{}, nil, ErrFileConflict
	}
	if offset > stat.Size {
		return ArtifactRangeReceipt{}, nil, ErrFileRange
	}
	length := min(limit, stat.Size-offset)
	data := make([]byte, length)
	if length > 0 {
		n, err := file.ReadAt(data, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return ArtifactRangeReceipt{}, nil, err
		}
		if int64(n) != length {
			return ArtifactRangeReceipt{}, nil, ErrFileConflict
		}
	}
	var after, end unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &after); err != nil {
		return ArtifactRangeReceipt{}, nil, err
	}
	if err := unix.Fstatat(int(dir.Fd()), base, &end, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return ArtifactRangeReceipt{}, nil, err
	}
	if !sameFileStat(stat, after) || !sameFileStat(stat, end) || artifactFileVersion(after) != version {
		return ArtifactRangeReceipt{}, nil, ErrFileConflict
	}
	return ArtifactRangeReceipt{Path: name, Size: stat.Size, Version: version, Offset: offset, Length: length}, data, nil
}

// ReplaceGuestFile serializes cooperating helpers in the same directory.
// Re-open the target after syncing the stage and fail closed on any mismatch.
// A nil expected digest is create-only even if the name appears during staging.
func ReplaceGuestFile(root *os.Root, name string, data []byte, expected *string, uid int) error {
	if !ValidGuestFilePath(name) || len(data) > MaxArtifactFileBytes || expected != nil && !ValidDigest(*expected) {
		return ErrInvalid
	}
	parent, err := openWorkspaceDirectory(root, path.Dir(name))
	if err != nil {
		return err
	}
	defer parent.Close()
	dir := int(parent.Fd())
	if err := unix.Flock(dir, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return ErrFileConflict
	}
	base := path.Base(name)
	mode := uint32(0600)
	if expected != nil {
		previous, err := readRegularFile(dir, base)
		if err != nil || FileDigest(previous) != *expected {
			return ErrFileConflict
		}
	}
	stage := stagePrefix + rand.Text()
	fd, err := unix.Openat(dir, stage, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), stage)
	defer file.Close()
	defer unix.Unlinkat(dir, stage, 0)
	if _, err := file.Write(data); err != nil {
		return err
	}
	if uid >= 0 {
		if err := file.Chown(uid, uid); err != nil {
			return err
		}
	}
	if err := file.Sync(); err != nil {
		return err
	}
	// A Guest cannot substitute the staged name with a link or another inode.
	var staged, linked unix.Stat_t
	if err := unix.Fstat(fd, &staged); err != nil {
		return err
	}
	if expected != nil {
		now, err := readRegularFile(dir, base)
		if err != nil || FileDigest(now) != *expected {
			return ErrFileConflict
		}
	}
	if err := unix.Fstatat(dir, stage, &linked, unix.AT_SYMLINK_NOFOLLOW); err != nil || linked.Dev != staged.Dev || linked.Ino != staged.Ino || linked.Nlink != 1 {
		return ErrFileConflict
	}
	if expected == nil {
		err = unix.Renameat2(dir, stage, dir, base, unix.RENAME_NOREPLACE)
		if errors.Is(err, unix.EEXIST) {
			return ErrFileConflict
		}
	} else {
		err = unix.Renameat(dir, stage, dir, base)
	}
	if err != nil {
		return err
	}
	if err := parent.Sync(); err != nil {
		return err
	}
	final, err := readRegularFile(dir, base)
	if err != nil || !bytes.Equal(final, data) {
		return ErrFileConflict
	}
	return nil
}
