package nativeguest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"

	"golang.org/x/sys/unix"
	"runisle/internal/guestarchive"
)

type directoryReceipt struct {
	input  [32]byte
	result guestarchive.DirectoryResult
}

func (a *agent) directory(req Request) Response {
	if req.Directory == nil || !req.Directory.Valid() || req.Incarnation == "" {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	q := *req.Directory
	a.mu.Lock()
	defer a.mu.Unlock()
	if req.Incarnation != a.ready.Incarnation {
		return Response{Error: "SYNC_CONFLICT"}
	}
	if a.running || a.poisoned || a.snapshotToken != "" || a.shuttingDown {
		return Response{Error: "GUEST_BUSY"}
	}
	if q.Action == "list" || q.Action == "watch" {
		result, err := guestarchive.ReadDirectory(context.Background(), a.root, q)
		if err != nil {
			return directoryError(err)
		}
		return Response{Directory: &result}
	}
	encoded, _ := json.Marshal(q)
	input := sha256.Sum256(encoded)
	if prior, ok := a.directories[q.Tag]; ok {
		if prior.input != input {
			return Response{Error: "IDEMPOTENCY_CONFLICT"}
		}
		return Response{Directory: &prior.result}
	}
	if len(a.directories) >= maxReceipts {
		return Response{Error: "GUEST_FILE_LIMIT"}
	}
	var entry guestarchive.DirectoryEntry
	var err error
	a.workspaceUsed = true
	if q.Action == "mkdir" {
		entry, err = guestarchive.MakeDirectory(a.root, q, credential, credential)
	} else {
		entry, err = a.removeFile(q)
	}
	if err != nil {
		return directoryError(err)
	}
	result := guestarchive.DirectoryResult{Items: []guestarchive.DirectoryEntry{entry}}
	if a.directories == nil {
		a.directories = make(map[string]directoryReceipt)
	}
	a.directories[q.Tag] = directoryReceipt{input, result}
	return Response{Directory: &result}
}

func directoryError(err error) Response {
	switch {
	case errors.Is(err, guestarchive.ErrDirectoryCursor):
		return Response{Error: "STALE_CURSOR"}
	case errors.Is(err, guestarchive.ErrDirectoryConflict), errors.Is(err, unix.ENOTEMPTY):
		return Response{Error: "SYNC_CONFLICT"}
	case errors.Is(err, guestarchive.ErrDirectoryLimit):
		return Response{Error: "GUEST_FILE_LIMIT"}
	case errors.Is(err, guestarchive.ErrInvalid):
		return Response{Error: "INVALID_ARGUMENT"}
	default:
		return fileError(err)
	}
}

// No untrusted program can run while the agent holds its mutation fence.
// Validate the entire deletion set before removing anything. Even recursive
// requests never follow a link or silently remove a protected subtree.
func (a *agent) removeFile(q guestarchive.DirectoryRequest) (guestarchive.DirectoryEntry, error) {
	entry := guestarchive.DirectoryEntry{Path: q.Path}
	if parent := path.Dir(q.Path); parent != "." {
		if _, err := guestarchive.InspectDirectory(a.root, parent); err != nil {
			return entry, err
		}
	}
	info, err := a.root.Lstat(q.Path)
	if err != nil {
		return entry, err
	}
	entry.Size = info.Size()
	switch {
	case info.Mode().IsRegular():
		entry.Type = "file"
		if q.Expected != nil {
			file, err := a.read(q.Path)
			if err != nil {
				return entry, err
			}
			if file.SHA256 != *q.Expected {
				return entry, guestarchive.ErrDirectoryConflict
			}
		}
	case info.IsDir():
		entry.Type = "directory"
		if q.Expected != nil {
			return entry, guestarchive.ErrDirectoryConflict
		}
		if q.Recursive {
			count := 10000
			if err := a.checkDeleteTree(q.Path, &count, 0); err != nil {
				return entry, err
			}
			return entry, a.root.RemoveAll(q.Path)
		}
	default:
		return entry, guestarchive.ErrInvalid
	}
	return entry, a.root.Remove(q.Path)
}

func (a *agent) checkDeleteTree(name string, remaining *int, depth int) error {
	if depth >= 64 {
		return guestarchive.ErrDirectoryLimit
	}
	dir, err := a.root.OpenFile(name, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	names, err := dir.Readdirnames(*remaining + 1)
	_ = dir.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(names) > *remaining {
		return guestarchive.ErrDirectoryLimit
	}
	*remaining -= len(names)
	for _, base := range names {
		child := path.Join(name, base)
		if !guestarchive.DirectoryPath(child) {
			return guestarchive.ErrInvalid
		}
		info, err := a.root.Lstat(child)
		if err != nil {
			return err
		}
		if info.IsDir() {
			if err := a.checkDeleteTree(child, remaining, depth+1); err != nil {
				return err
			}
		} else if !info.Mode().IsRegular() {
			return guestarchive.ErrInvalid
		}
	}
	return nil
}
