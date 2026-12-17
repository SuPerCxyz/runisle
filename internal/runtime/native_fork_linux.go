package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"
)

func (n *Native) AllowsDiskFork() bool { return n.cfg.FullSnapshot }

// ForkDisk copies a verified frozen working disk into a fresh VM. A memory
// restore consumes the snapshot. This path never opens a VM from saved state.
func (n *Native) ForkDisk(ctx context.Context, source DiskForkSource, request CreateRequest) (Instance, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	n.snapshotMu.Lock()
	defer n.snapshotMu.Unlock()

	disk, deadline, err := n.frozenWorkDisk(ctx, source, request)
	if err != nil {
		var problem *Error
		if !errors.As(err, &problem) {
			problem = nativeProblem("SNAPSHOT_ARTIFACT_UNAVAILABLE", "The frozen working disk could not be verified.", 409)
		}
		// Verification ran before the child claim. No VM can need recovery.
		failure := *problem
		failure.NotDispatched = true
		return Instance{}, &failure
	}
	if request.HardDeadline.IsZero() || request.HardDeadline.After(deadline) {
		request.HardDeadline = deadline
	}
	return n.createWithDisk(ctx, request, disk)
}

func (n *Native) frozenWorkDisk(ctx context.Context, source DiskForkSource, request CreateRequest) (NativeAsset, time.Time, error) {
	var empty NativeAsset
	var zero time.Time
	if !nativeID.MatchString(source.Ref.ID) || source.Ref.CreationKey != source.Ref.ID || request.CreationKey == source.Ref.ID || request.NativeWorkspace != nil || request.Volume != nil {
		return empty, zero, nativeProblem("INVALID_ARGUMENT", "A fresh execution identity and an independent work disk are required.", 400)
	}
	directory, err := n.snapshotDirectory(source.SnapshotID)
	if err != nil {
		return empty, zero, err
	}
	for _, marker := range []string{"consumed", "continued"} {
		if _, err := os.Lstat(filepath.Join(directory, marker)); !errors.Is(err, os.ErrNotExist) {
			return empty, zero, nativeProblem("SNAPSHOT_SOURCE_CONTINUED", "The Native snapshot can no longer be cloned.", 409)
		}
	}
	var snapshot NativeSnapshot
	if source.Retained {
		snapshot, err = n.GetCapturedSnapshot(ctx, source.Ref, source.SnapshotID)
	} else {
		snapshot, err = n.GetSnapshot(ctx, source.Ref, source.SnapshotID)
	}
	if err != nil {
		return empty, zero, err
	}
	if snapshot.SourceRetained != source.Retained || snapshot.WorkDisk != source.WorkDisk || request.BuildRef != snapshot.BuildRef ||
		request.CPUCount != snapshot.CPUCount || request.MemoryMB != snapshot.MemoryMB {
		return empty, zero, nativeProblem("SNAPSHOT_INCOMPATIBLE", "The sealed disk or the immutable source configuration changed.", 409)
	}
	if time.Until(snapshot.Deadline) < time.Second {
		return empty, zero, nativeProblem("EXPIRED", "The source snapshot has expired.", 409)
	}
	return NativeAsset{Path: filepath.Join(directory, "work.ext4"), SHA256: snapshot.WorkDisk.SHA256}, snapshot.Deadline, nil
}
