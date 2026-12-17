package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// The caller binds the exact capture and the Host identity that consumed it.
// A continued resident VM uses its source ID instead of a restored VM ID.
type SnapshotReclaim struct {
	Manifest  NativeSnapshot
	Consumer  string
	Continued bool
}

type SnapshotReclaimer interface {
	ReclaimSnapshot(context.Context, SnapshotReclaim) error
}

func (c *NativeClient) ReclaimSnapshot(ctx context.Context, input SnapshotReclaim) error {
	r, err := c.call(ctx, nativeRequest{Action: "reclaim_snapshot", Reclaim: &input})
	if err != nil {
		return err
	}
	if r.Snapshot == nil || !sameSnapshot(*r.Snapshot, input.Manifest) {
		return nativeUnknown()
	}
	return nil
}

func sameSnapshot(a, b NativeSnapshot) bool {
	a.CreatedAt = a.CreatedAt.UTC()
	b.CreatedAt = b.CreatedAt.UTC()
	a.Deadline = a.Deadline.UTC()
	b.Deadline = b.Deadline.UTC()
	return a == b
}

func (n *Native) ReclaimSnapshot(ctx context.Context, input SnapshotReclaim) error {
	m := input.Manifest
	dir, err := n.snapshotDirectory(m.ID)
	if err != nil {
		return err
	}
	if m.Host != n.fingerprint || !nativeID.MatchString(input.Consumer) || !nativeID.MatchString(m.Source.ID) ||
		input.Continued && (!m.SourceRetained || input.Consumer != m.Source.ID) {
		return nativeProblem("SNAPSHOT_INCOMPATIBLE", "The snapshot owner does not match.", 409)
	}
	n.snapshotMu.Lock()
	defer n.snapshotMu.Unlock()
	if ctx.Err() != nil {
		return nativeUnknown()
	}
	return n.removeConsumed(ctx, input, dir)
}

// Atomic rename of a fully verified directory is the durable removal intent.
// Never interpret a missing snapshot by itself as success. After the rename,
// the private stage may be resumed only with the same manifest and consumer.
func (n *Native) removeConsumed(ctx context.Context, in SnapshotReclaim, dir string) error {
	invalid := nativeProblem("SNAPSHOT_UNVERIFIED", "The consumed snapshot could not be verified.", 409)
	data, err := json.Marshal(in)
	if err != nil {
		return invalid
	}
	sum := sha256.Sum256(data)
	root := filepath.Dir(dir)
	stage := filepath.Join(root, ".release-"+hex.EncodeToString(sum[:]))
	done := stage + ".done"
	marker := "consumed"
	if in.Continued {
		marker = "continued"
	}
	original, e1 := os.Lstat(dir)
	saved, e2 := os.Lstat(stage)
	receipt, e3 := os.Lstat(done)
	if e3 == nil {
		if !errors.Is(e1, os.ErrNotExist) || !receipt.Mode().IsRegular() || receipt.Size() != int64(len(sum)) {
			return invalid
		}
		value, err := os.ReadFile(done)
		if err != nil || !bytes.Equal(value, sum[:]) {
			return invalid
		}
		if e2 == nil && saved.IsDir() {
			if err = os.Remove(stage); err != nil {
				return nativeUnknown()
			}
		} else if !errors.Is(e2, os.ErrNotExist) {
			return invalid
		}
		return syncNativeDirectory(root)
	}
	if !errors.Is(e3, os.ErrNotExist) {
		return invalid
	}
	if e1 == nil {
		if !original.IsDir() || !errors.Is(e2, os.ErrNotExist) {
			return invalid
		}
		if err = checkReclaimFiles(dir, marker, true); err != nil {
			return err
		}
		value, err := os.ReadFile(filepath.Join(dir, marker))
		if err != nil || string(value) != in.Consumer {
			return invalid
		}
		actual, err := n.inspectManifest(ctx, dir, in.Manifest.ID, false)
		if err != nil || !sameSnapshot(actual, in.Manifest) || ctx.Err() != nil {
			return invalid
		}
		if unix.Renameat2(unix.AT_FDCWD, dir, unix.AT_FDCWD, stage, unix.RENAME_NOREPLACE) != nil {
			return nativeUnknown()
		}
	} else if !errors.Is(e1, os.ErrNotExist) || e2 != nil || !saved.IsDir() {
		return invalid
	}
	if syncNativeDirectory(root) != nil {
		return nativeUnknown()
	}
	if err = checkReclaimFiles(stage, marker, false); err != nil {
		return err
	}
	for _, name := range []string{"memory", "vmstate", "work.ext4", marker, "manifest.json"} {
		if err = os.Remove(filepath.Join(stage, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nativeUnknown()
		}
	}
	if syncNativeDirectory(stage) != nil {
		return nativeUnknown()
	}
	// Publish only an intact receipt. A previous interruption cannot leave a
	// truncated file at the final name.
	pending := stage + ".pending"
	if err = os.Remove(pending); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nativeUnknown()
	}
	if writeNewNativeFile(pending, sum[:]) != nil || os.Rename(pending, done) != nil || syncNativeDirectory(root) != nil || os.Remove(stage) != nil || syncNativeDirectory(root) != nil {
		return nativeUnknown()
	}
	return nil
}

func checkReclaimFiles(dir, marker string, complete bool) error {
	invalid := nativeProblem("SNAPSHOT_UNVERIFIED", "Unexpected or missing snapshot assets.", 409)
	entries, err := os.ReadDir(dir)
	if err != nil || complete && len(entries) != 5 {
		return invalid
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "manifest.json", "memory", "vmstate", "work.ext4", marker:
		default:
			return invalid
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || entry.Name() == marker && info.Size() > 256 {
			return invalid
		}
		if info.Sys().(*syscall.Stat_t).Nlink != 1 {
			return nativeProblem("SNAPSHOT_IN_USE", "A snapshot file is still linked.", 409)
		}
	}
	return nil
}
