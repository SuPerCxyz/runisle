package guestarchive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// DirectoryRequest is shared by the trusted Native agent and the E2B helper.
// Cursor identifies a snapshot of this directory, never a path to open.
type DirectoryRequest struct {
	Action    string  `json:"action"`
	Path      string  `json:"path"`
	Scope     string  `json:"scope"`
	Cursor    string  `json:"cursor,omitempty"`
	Limit     int     `json:"limit,omitempty"`
	Tag       string  `json:"tag,omitempty"`
	Recursive bool    `json:"recursive,omitempty"`
	Expected  *string `json:"expected_sha256,omitempty"`
}

type DirectoryEntry struct {
	Path     string     `json:"path"`
	Type     string     `json:"type"`
	Size     int64      `json:"size_bytes"`
	Mode     string     `json:"mode,omitempty"`
	Modified *time.Time `json:"modified_at,omitempty"`
}

type DirectoryResult struct {
	Items   []DirectoryEntry `json:"items"`
	Next    *string          `json:"next_cursor"`
	Changed bool             `json:"changed,omitempty"`
}

var (
	ErrDirectoryConflict = errors.New("DIRECTORY_CONFLICT")
	ErrDirectoryLimit    = errors.New("DIRECTORY_LIMIT")
	ErrDirectoryCursor   = errors.New("DIRECTORY_CURSOR")
)

func DirectoryPath(name string) bool {
	if name == "." {
		return true
	}
	if !validPath(name) {
		return false
	}
	switch CheckpointExclusion(name) {
	case "repository_metadata", "potential_secret":
		return false
	}
	return true
}

func (q DirectoryRequest) Valid() bool {
	if !DirectoryPath(q.Path) || !ValidDigest(q.Scope) || len(q.Cursor) > 2048 {
		return false
	}
	switch q.Action {
	case "list", "watch":
		return q.Limit >= 1 && q.Limit <= 200 && q.Tag == "" && q.Expected == nil && !q.Recursive
	case "mkdir", "delete":
		return q.Path != "." && ValidDigest(q.Tag) && q.Limit == 0 && q.Cursor == "" &&
			(q.Expected == nil || q.Action == "delete" && ValidDigest(*q.Expected)) && (!q.Recursive || q.Action == "delete")
	}
	return false
}

// Resolve only one component at a time. os.Root confines symlinks to the
// workspace but can still follow them into a forbidden in-workspace directory.
func openWorkspaceDirectory(root *os.Root, name string) (*os.File, error) {
	if !DirectoryPath(name) {
		return nil, ErrInvalid
	}
	current, err := root.OpenFile(".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil || name == "." {
		return current, err
	}
	for part := range strings.SplitSeq(name, "/") {
		child, err := openSubdirectory(current, part)
		current.Close()
		if err != nil {
			return nil, err
		}
		current = child
	}
	return current, nil
}

func openSubdirectory(parent *os.File, base string) (*os.File, error) {
	if base == "." || base == ".." || base == "" || strings.Contains(base, "/") {
		return nil, ErrInvalid
	}
	fd, err := unix.Openat(int(parent.Fd()), base, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return nil, ErrInvalid
	}
	if err != nil {
		return nil, &os.PathError{Op: "openat", Path: base, Err: err}
	}
	return os.NewFile(uintptr(fd), base), nil
}

func directoryEntry(name string, stat fs.FileInfo) (DirectoryEntry, bool) {
	entry := DirectoryEntry{Path: name, Size: stat.Size(), Mode: fmt.Sprintf("%04o", stat.Mode().Perm())}
	modified := stat.ModTime().UTC()
	if modified.Year() >= 1 && modified.Year() <= 9999 {
		entry.Modified = &modified
	}
	switch {
	case stat.IsDir():
		entry.Type = "directory"
	case stat.Mode().IsRegular():
		entry.Type = "file"
	case stat.Mode()&os.ModeSymlink != 0:
		entry.Type = "symlink"
	default:
		return DirectoryEntry{}, false
	}
	return entry, entry.Size >= 0 && entry.Size <= 1<<40
}

func ReadDirectory(ctx context.Context, root *os.Root, q DirectoryRequest) (DirectoryResult, error) {
	page := DirectoryResult{Items: []DirectoryEntry{}}
	if !q.Valid() || q.Action != "list" && q.Action != "watch" {
		return page, ErrInvalid
	}
	file, err := openWorkspaceDirectory(root, q.Path)
	if err != nil {
		return page, err
	}
	defer file.Close()
	// Go on Linux obtains each entry's metadata via lstatat on this FD.
	infos, err := file.Readdir(maxFiles + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return page, err
	}
	if len(infos) > maxFiles {
		return page, ErrDirectoryLimit
	}
	slices.SortFunc(infos, func(a, b fs.FileInfo) int { return strings.Compare(a.Name(), b.Name()) })
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	prefix := q.Action + "." + q.Scope + "."
	if err := enc.Encode([]string{prefix, q.Path}); err != nil {
		return page, err
	}
	var entries []DirectoryEntry
	total := 0
	for _, info := range infos {
		if err := ctx.Err(); err != nil {
			return page, err
		}
		name := path.Join(q.Path, info.Name())
		if !DirectoryPath(name) {
			continue
		}
		entry, ok := directoryEntry(name, info)
		if !ok {
			continue
		}
		total += len(name)
		if total > 8<<20 {
			return page, ErrDirectoryLimit
		}
		if err := enc.Encode(entry); err != nil {
			return page, err
		}
		entries = append(entries, entry)
	}
	fingerprint := hex.EncodeToString(hash.Sum(nil))
	if q.Action == "watch" {
		cursor := prefix + fingerprint
		if q.Cursor != "" {
			prior, ok := strings.CutPrefix(q.Cursor, prefix)
			if !ok || !ValidDigest(prior) {
				return page, ErrInvalid
			}
			page.Changed = q.Cursor != cursor
		}
		page.Next = &cursor
		return page, nil
	}
	start := 0
	if q.Cursor != "" {
		remaining, ok := strings.CutPrefix(q.Cursor, prefix)
		previous, raw, split := strings.Cut(remaining, ".")
		if !ok || !split || !ValidDigest(previous) {
			return page, ErrInvalid
		}
		if previous != fingerprint {
			return page, ErrDirectoryCursor
		}
		start, err = strconv.Atoi(raw)
		if err != nil || start < 1 || start >= len(entries) || strconv.Itoa(start) != raw {
			return page, ErrInvalid
		}
	}
	// Keep encoded pages below envd's bounded stdout and Native's frame cap.
	size := 0
	for i := start; i < len(entries); i++ {
		entry := entries[i]
		size += len(entry.Path)*6 + 192
		if len(page.Items) == q.Limit || size > 192<<10 {
			next := prefix + fingerprint + "." + strconv.Itoa(i)
			page.Next = &next
			break
		}
		page.Items = append(page.Items, entry)
	}
	return page, nil
}

func MakeDirectory(root *os.Root, q DirectoryRequest, uid, gid int) (DirectoryEntry, error) {
	if !q.Valid() || q.Action != "mkdir" {
		return DirectoryEntry{}, ErrInvalid
	}
	parent, err := openWorkspaceDirectory(root, path.Dir(q.Path))
	if err != nil {
		return DirectoryEntry{}, err
	}
	defer parent.Close()
	base := path.Base(q.Path)
	if err := unix.Mkdirat(int(parent.Fd()), base, 0700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return DirectoryEntry{}, ErrDirectoryConflict
		}
		return DirectoryEntry{}, &os.PathError{Op: "mkdirat", Path: base, Err: err}
	}
	child, err := openSubdirectory(parent, base)
	if err != nil {
		return DirectoryEntry{}, err
	}
	defer child.Close()
	if uid >= 0 && gid >= 0 {
		if err := child.Chown(uid, gid); err != nil {
			// The name may already have been replaced: never unlink it on failure.
			return DirectoryEntry{}, err
		}
	}
	return inspectOpenDirectory(child, q.Path)
}

func InspectDirectory(root *os.Root, name string) (DirectoryEntry, error) {
	if name == "." {
		return DirectoryEntry{}, ErrInvalid
	}
	dir, err := openWorkspaceDirectory(root, name)
	if err != nil {
		return DirectoryEntry{}, err
	}
	defer dir.Close()
	return inspectOpenDirectory(dir, name)
}

func inspectOpenDirectory(dir *os.File, name string) (DirectoryEntry, error) {
	info, err := dir.Stat()
	if err != nil {
		return DirectoryEntry{}, err
	}
	entry, ok := directoryEntry(name, info)
	if !ok || entry.Type != "directory" {
		return DirectoryEntry{}, ErrInvalid
	}
	return entry, nil
}
