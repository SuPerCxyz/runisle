package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"runisle/internal/nativeguest"
)

const nativeSnapshotFormat = "11.0.0"

type NativeSnapshot struct {
	ID             string
	Source         Ref
	Host           string
	Release        string
	Format         string
	BuildRef       string
	HostKernel     string
	CPUFeatures    string
	CPUCount       int
	MemoryMB       int
	Memory         SnapshotArtifact
	State          SnapshotArtifact
	WorkDisk       SnapshotArtifact
	Deadline       time.Time
	CreatedAt      time.Time
	SourceRetained bool
	Networked      bool
}

type SnapshotArtifact struct {
	Size   int64
	SHA256 string
}

func (n *Native) AllowsFullSnapshot() bool { return n.cfg.FullSnapshot }

func (n *Native) snapshotDirectory(id string) (string, error) {
	if !n.AllowsFullSnapshot() {
		return "", nativeProblem("UNSUPPORTED_CAPABILITY", "Full snapshots are unavailable on this Native Host.", 422)
	}
	if !nativeID.MatchString(id) {
		return "", nativeProblem("INVALID_ARGUMENT", "The Native snapshot identifier is invalid.", 400)
	}
	return filepath.Join(n.cfg.Root, "snapshots", id), nil
}

func (n *Native) GetSnapshot(ctx context.Context, ref Ref, id string) (NativeSnapshot, error) {
	directory, err := n.snapshotDirectory(id)
	if err != nil {
		return NativeSnapshot{}, err
	}
	snapshot, err := n.readSnapshot(ctx, directory, id)
	if errors.Is(err, os.ErrNotExist) {
		return NativeSnapshot{}, nativeMissing()
	}
	if err != nil {
		return NativeSnapshot{}, err
	}
	if snapshot.Source != ref {
		return NativeSnapshot{}, nativeMissing()
	}
	instance, err := n.Get(ctx, ref)
	if err != nil || instance.State != "stopped" {
		return NativeSnapshot{}, nativeProblem("SOURCE_NOT_FENCED", "The Native snapshot source has no verified stop receipt.", 409)
	}
	return snapshot, nil
}

func (n *Native) GetCapturedSnapshot(ctx context.Context, ref Ref, id string) (NativeSnapshot, error) {
	directory, err := n.snapshotDirectory(id)
	if err != nil {
		return NativeSnapshot{}, err
	}
	saved, err := n.readSnapshot(ctx, directory, id)
	if errors.Is(err, os.ErrNotExist) {
		return NativeSnapshot{}, nativeMissing()
	}
	if err != nil {
		return NativeSnapshot{}, err
	}
	if saved.Source != ref || !saved.SourceRetained {
		return NativeSnapshot{}, nativeMissing()
	}
	if _, err := os.Lstat(filepath.Join(directory, "continued")); err == nil {
		return NativeSnapshot{}, nativeProblem("SNAPSHOT_SOURCE_CONTINUED", "The original Native instance continued from this capture.", 409)
	} else if !errors.Is(err, os.ErrNotExist) {
		return NativeSnapshot{}, err
	}
	if err := syncNativeDirectory(filepath.Dir(directory)); err != nil {
		return NativeSnapshot{}, nativeUnknown()
	}
	current, err := n.Get(ctx, ref)
	if err != nil || current.State != "paused" && current.State != "stopped" {
		return NativeSnapshot{}, nativeProblem("SOURCE_NOT_FENCED", "The Native snapshot source has no confirmed paused or stopped state.", 409)
	}
	return saved, nil
}

func (n *Native) Hibernate(ctx context.Context, ref Ref, id string) (snapshot NativeSnapshot, returnErr error) {
	return n.captureSnapshot(ctx, ref, id, false)
}

func (n *Native) CaptureSnapshot(ctx context.Context, ref Ref, id string) (NativeSnapshot, error) {
	return n.captureSnapshot(ctx, ref, id, true)
}

func (n *Native) captureSnapshot(ctx context.Context, ref Ref, id string, retain bool) (snapshot NativeSnapshot, returnErr error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	destination, err := n.snapshotDirectory(id)
	if err != nil {
		return snapshot, err
	}
	n.snapshotMu.Lock()
	defer n.snapshotMu.Unlock()
	if _, err := os.Lstat(destination); err == nil {
		prior, err := n.readSnapshot(ctx, destination, id)
		if err != nil {
			return snapshot, err
		}
		if prior.Source != ref || retain != prior.SourceRetained {
			return snapshot, nativeProblem("IDEMPOTENCY_CONFLICT", "The Native snapshot has a different source.", 409)
		}
		if err := syncNativeDirectory(filepath.Dir(destination)); err != nil {
			return snapshot, nativeUnknown()
		}
		current, err := n.Get(ctx, ref)
		if err != nil {
			return snapshot, err
		}
		if retain {
			if current.State == "stopped" || current.State == "paused" {
				return prior, nil
			}
			return snapshot, nativeProblem("SOURCE_NOT_FENCED", "The Native snapshot source has no confirmed paused or stopped state.", 409)
		}
		switch current.State {
		case "paused":
			if err := n.Kill(ctx, ref); err != nil {
				return snapshot, nativeUnknown()
			}
		case "stopped":
		default:
			return snapshot, nativeProblem("SOURCE_NOT_FENCED", "The Native snapshot source changed after capture.", 409)
		}
		return prior, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return snapshot, err
	}
	instance, err := n.Get(ctx, ref)
	if err != nil {
		return snapshot, err
	}
	if instance.Volume != nil {
		return snapshot, nativeProblem("UNSUPPORTED_CAPABILITY", "Snapshots cannot include an attached mutable volume.", 422)
	}
	if instance.State != "running" {
		return snapshot, nativeProblem("INVALID_STATE", "The Native snapshot source must be running.", 409)
	}
	ctx, stopAtDeadline := context.WithDeadline(ctx, instance.EndAt)
	defer stopAtDeadline()
	vm, err := n.lookup(ref)
	if err != nil {
		return snapshot, err
	}
	vm.mu.Lock()
	settings := vm.settings
	vm.mu.Unlock()
	networked, err := snapshotCaptureState(settings)
	if err != nil {
		return snapshot, err
	}
	root := filepath.Dir(destination)
	if err := os.Mkdir(root, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return snapshot, err
	}
	if err := syncNativeDirectory(n.cfg.Root); err != nil {
		return snapshot, err
	}
	stage, err := os.MkdirTemp(root, ".snapshot-")
	if err != nil {
		return snapshot, err
	}
	defer os.RemoveAll(stage)
	kernel, cpu, err := snapshotCompatibility()
	if err != nil {
		return snapshot, err
	}
	sourceVM, lookupErr := n.lookup(ref)
	if lookupErr != nil {
		return snapshot, lookupErr
	}
	snapshot = NativeSnapshot{ID: id, Source: ref, Host: n.fingerprint, Release: NativeFirecrackerVersion, Format: nativeSnapshotFormat,
		BuildRef: sourceVM.image.build, HostKernel: kernel, CPUFeatures: cpu, CPUCount: instance.CPUCount, MemoryMB: instance.MemoryMB, Deadline: instance.EndAt,
		CreatedAt: time.Now().UTC(), SourceRetained: retain, Networked: networked}
	sealed, paused := false, false
	defer func() {
		if returnErr == nil || sealed || !time.Now().Before(instance.EndAt) {
			return
		}
		cleanup, deadline := context.WithDeadline(context.WithoutCancel(ctx), instance.EndAt)
		defer deadline()
		cleanup, stop := context.WithTimeout(cleanup, 8*time.Second)
		defer stop()
		if paused {
			vm.mu.Lock()
			err := setNativeVMState(cleanup, vm, "Resumed")
			vm.mu.Unlock()
			if err != nil {
				returnErr = nativeUnknown()
				return
			}
		}
		if _, err := n.guest(cleanup, ref, nativeguest.Request{Action: "snapshot_release", Tag: id}); err != nil {
			returnErr = nativeUnknown()
			return
		}
		vm.mu.Lock()
		vm.snapshotting = false
		vm.mu.Unlock()
	}()
	if _, err := n.guest(ctx, ref, nativeguest.Request{Action: "snapshot_prepare", Tag: id}); err != nil {
		if !IsUncertain(err) {
			sealed = true
		}
		return snapshot, err
	}
	vm.mu.Lock()
	settings = vm.settings
	vm.mu.Unlock()
	if settings != nil {
		settings.mu.Lock()
		defer settings.mu.Unlock()
	}
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if vm.cleaned || !time.Now().Before(vm.instance.EndAt) {
		return snapshot, nativeMissing()
	}
	networked, err = snapshotCaptureStateLocked(settings)
	if err != nil {
		return snapshot, err
	}
	snapshot.Networked = networked
	vm.snapshotting = true
	paused = true
	if err := setNativeVMState(ctx, vm, "Paused"); err != nil {
		return snapshot, err
	}
	if err := n.captureSnapshotFiles(ctx, vm, stage, &snapshot); err != nil {
		return snapshot, err
	}
	manifest, err := json.Marshal(snapshot)
	if err != nil {
		return snapshot, err
	}
	if err := writeNewNativeFile(filepath.Join(stage, "manifest.json"), manifest); err != nil {
		return snapshot, err
	}
	if err := os.Rename(stage, destination); err != nil {
		return snapshot, err
	}
	sealed = true
	if retain {
		vm.capturedSnapshot = id
	}
	if err := syncNativeDirectory(root); err != nil {
		return snapshot, nativeUnknown()
	}
	if retain {
		return snapshot, nil
	}
	if err := n.stopLocked(ctx, vm); err != nil {
		return snapshot, nativeUnknown()
	}
	return snapshot, nil
}

func (n *Native) resumeCapturedVM(ctx context.Context, vm *nativeVM, ref Ref, id string) error {
	directory, err := n.snapshotDirectory(id)
	if err != nil {
		return err
	}
	vm.mu.Lock()
	if vm.cleaned || vm.capturedSnapshot != id || !time.Now().Before(vm.instance.EndAt) {
		vm.mu.Unlock()
		return nativeMissing()
	}
	continued := filepath.Join(directory, "continued")
	created := false
	if err := writeNewNativeFile(continued, []byte(ref.ID)); err == nil {
		created = true
	} else if !errors.Is(err, os.ErrExist) {
		vm.mu.Unlock()
		return err
	}
	if err := syncNativeDirectory(directory); err != nil {
		if created {
			if removeErr := removeRestoreMarker(continued, ref.ID); removeErr != nil {
				vm.mu.Unlock()
				return nativeUnknown()
			}
		}
		vm.mu.Unlock()
		return err
	}
	err = setNativeVMState(ctx, vm, "Resumed")
	vm.mu.Unlock()
	if err != nil {
		probe, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		instance, observeErr := n.Get(probe, ref)
		stop()
		if observeErr == nil && instance.State == "paused" {
			if removeErr := removeRestoreMarker(continued, ref.ID); removeErr != nil {
				return nativeUnknown()
			}
			return err
		}
		if observeErr != nil || instance.State != "running" {
			return nativeUnknown()
		}
		return err
	}
	if _, err := n.guest(ctx, ref, nativeguest.Request{Action: "snapshot_release", Tag: id}); err != nil {
		return err
	}
	vm.mu.Lock()
	vm.snapshotting, vm.capturedSnapshot = false, ""
	vm.mu.Unlock()
	return nil
}

func (n *Native) captureSnapshotFiles(ctx context.Context, vm *nativeVM, stage string, snapshot *NativeSnapshot) error {
	memoryName, stateName := "memory-"+snapshot.ID, "vmstate-"+snapshot.ID
	memoryPath, statePath := filepath.Join(vm.jail, memoryName), filepath.Join(vm.jail, stateName)
	defer os.Remove(memoryPath)
	defer os.Remove(statePath)
	if err := nativeAPI(ctx, vm, http.MethodPut, "/snapshot/create", map[string]string{
		"snapshot_type": "Full", "mem_file_path": memoryName, "snapshot_path": stateName,
	}, nil); err != nil {
		return err
	}
	for name, input := range map[string]string{"memory": memoryPath, "vmstate": statePath} {
		path := filepath.Join(stage, name)
		if err := os.Rename(input, path); err != nil {
			return err
		}
		if err := os.Chown(path, os.Geteuid(), os.Getegid()); err != nil {
			return err
		}
		if err := os.Chmod(path, 0444); err != nil {
			return err
		}
	}
	var err error
	snapshot.Memory, err = inspectSnapshotAsset(ctx, filepath.Join(stage, "memory"), true)
	if err != nil {
		return err
	}
	if snapshot.Memory.Size != int64(snapshot.MemoryMB)<<20 {
		return errors.New("snapshot memory length differs from Guest memory")
	}
	snapshot.State, err = inspectSnapshotAsset(ctx, filepath.Join(stage, "vmstate"), true)
	if err != nil {
		return err
	}
	work := filepath.Join(vm.jail, "work.ext4")
	snapshot.WorkDisk, err = inspectSnapshotAsset(ctx, work, false)
	if err != nil {
		return err
	}
	output, err := os.OpenFile(filepath.Join(stage, "work.ext4"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0444)
	if err != nil {
		return err
	}
	return errors.Join(copyNativeAsset(ctx, NativeAsset{Path: work, SHA256: snapshot.WorkDisk.SHA256}, output), output.Sync(), output.Close())
}

func (n *Native) RestoreSnapshot(ctx context.Context, id string, request CreateRequest) (instance Instance, returnErr error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	directory, err := n.snapshotDirectory(id)
	if err != nil {
		return instance, err
	}
	n.snapshotMu.Lock()
	defer n.snapshotMu.Unlock()
	snapshot, err := n.readSnapshot(ctx, directory, id)
	if err != nil {
		return instance, err
	}
	if err := validateSnapshotRestoreConfig(snapshot, request); err != nil {
		return instance, err
	}
	if !nativeID.MatchString(request.CreationKey) || request.CreationKey == snapshot.Source.ID || request.BuildRef != snapshot.BuildRef ||
		request.Timeout < time.Second || request.Timeout > 24*time.Hour ||
		request.CPUCount != 0 && request.CPUCount != snapshot.CPUCount || request.MemoryMB != 0 && request.MemoryMB != snapshot.MemoryMB {
		return instance, nativeProblem("SNAPSHOT_INCOMPATIBLE", "The requested Native restore differs from the source configuration.", 409)
	}
	end := time.Now().Add(request.Timeout)
	if snapshot.Deadline.Before(end) {
		end = snapshot.Deadline
	}
	if time.Until(end) < time.Second {
		return instance, nativeProblem("EXPIRED", "The Native snapshot's runtime deadline has elapsed.", 409)
	}
	ctx, stopAtDeadline := context.WithDeadline(ctx, end)
	defer stopAtDeadline()
	if _, err := os.Lstat(filepath.Join(directory, "continued")); err == nil {
		return instance, nativeProblem("SNAPSHOT_SOURCE_CONTINUED", "The original Native instance continued from this capture.", 409)
	} else if !errors.Is(err, os.ErrNotExist) {
		return instance, err
	}
	old, err := n.Get(ctx, snapshot.Source)
	if err == nil && old.State == "paused" && snapshot.SourceRetained {
		vm, lookupErr := n.lookup(snapshot.Source)
		if lookupErr != nil {
			return instance, lookupErr
		}
		vm.mu.Lock()
		if vm.capturedSnapshot != id {
			vm.mu.Unlock()
			return instance, nativeProblem("SOURCE_NOT_FENCED", "The paused Native source belongs to another capture.", 409)
		}
		stopErr := n.stopLocked(ctx, vm)
		old = vm.instance
		vm.mu.Unlock()
		if stopErr != nil {
			return instance, nativeUnknown()
		}
	}
	if err != nil || old.State != "stopped" {
		return instance, nativeProblem("SOURCE_NOT_FENCED", "The Native snapshot source has no verified stop receipt.", 409)
	}
	ref := Ref{ID: request.CreationKey, CreationKey: request.CreationKey}
	consumed := filepath.Join(directory, "consumed")
	if data, err := os.ReadFile(consumed); err == nil {
		if string(data) != ref.ID {
			return instance, nativeProblem("SNAPSHOT_ALREADY_RESTORED", "This Native memory snapshot has already been consumed.", 409)
		}
		if _, claimErr := n.loadClaim(ref.ID); errors.Is(claimErr, os.ErrNotExist) {
			if err := removeRestoreMarker(consumed, ref.ID); err != nil {
				return instance, nativeUnknown()
			}
		} else {
			return n.Connect(ctx, ref, 0)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return instance, err
	}
	instance = Instance{ID: ref.ID, State: "starting", CPUCount: snapshot.CPUCount, MemoryMB: snapshot.MemoryMB, EndAt: end}
	image, ok := n.revision(snapshot.BuildRef)
	if !ok {
		return instance, nativeUnknown()
	}
	vm, err := n.reserveImage(instance, nil, image, false)
	if err != nil {
		return Instance{}, err
	}
	locked := true
	defer func() {
		if locked {
			vm.mu.Unlock()
		}
		if returnErr != nil {
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
			defer stop()
			if err := n.Kill(cleanup, ref); err != nil {
				returnErr = nativeUnknown()
				return
			}
			if err := n.removeStoppedClaim(ref.ID); err != nil {
				returnErr = nativeUnknown()
				return
			}
			if err := removeRestoreMarker(consumed, ref.ID); err != nil {
				returnErr = nativeUnknown()
			}
		}
	}()
	disk := NativeAsset{Path: filepath.Join(directory, "work.ext4"), SHA256: snapshot.WorkDisk.SHA256}

	if err := n.prepareWithDisk(ctx, vm, disk, 0); err != nil {
		return Instance{}, err
	}
	for _, name := range []string{"memory", "vmstate"} {
		if err := os.Link(filepath.Join(directory, name), filepath.Join(vm.jail, name)); err != nil {
			return Instance{}, err
		}
	}
	if snapshot.Networked {
		if err := n.prepareRestoreNetwork(ctx, vm, *request.Config); err != nil {
			return Instance{}, err
		}
	}
	if err := n.launch(ctx, vm); err != nil {
		return Instance{}, err
	}
	if err := waitNativeAPI(ctx, vm); err != nil {
		return Instance{}, err
	}
	if err := nativeAPI(ctx, vm, http.MethodPut, "/snapshot/load", snapshotLoadBody(snapshot.Networked), nil); err != nil {
		return Instance{}, err
	}
	if !time.Now().Before(end) {
		return Instance{}, nativeProblem("EXPIRED", "The Native restore ran out of time before resume.", 409)
	}
	// Consume before dispatch. An interrupted attempt cannot fork the same saved memory.
	if err := writeNewNativeFile(consumed, []byte(ref.ID)); err != nil {
		return Instance{}, err
	}
	if err := setNativeVMState(ctx, vm, "Resumed"); err != nil {
		return Instance{}, err
	}
	vm.expiry = time.AfterFunc(time.Until(end), func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_ = n.Kill(cleanup, ref)
	})
	locked = false
	vm.mu.Unlock()
	probe, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	if err := n.rebindRestoredGuest(probe, ref, snapshot.Source.ID, id); err != nil {
		return Instance{}, err
	}
	return n.Connect(probe, ref, 0)
}

func snapshotGuestStateLocked(settings *guestSettings) (managedFiles, networked bool) {
	if settings == nil {
		return false, false
	}
	return settings.files != "", settings.gateway != nil
}

func snapshotCaptureStateLocked(settings *guestSettings) (networked bool, err error) {
	managedFiles, networked := snapshotGuestStateLocked(settings)
	if managedFiles {
		return false, nativeProblem("UNSUPPORTED_CAPABILITY", "Configured Guests with managed HOME files require a cold boot.", 422)
	}
	return networked, nil
}

func snapshotGuestState(settings *guestSettings) (managedFiles, networked bool) {
	if settings != nil {
		settings.mu.Lock()
		defer settings.mu.Unlock()
	}
	return snapshotGuestStateLocked(settings)
}

func snapshotCaptureState(settings *guestSettings) (networked bool, err error) {
	if settings != nil {
		settings.mu.Lock()
		defer settings.mu.Unlock()
	}
	return snapshotCaptureStateLocked(settings)
}

func validateSnapshotRestoreConfig(snapshot NativeSnapshot, request CreateRequest) error {
	if snapshot.Networked {
		if request.Config == nil || !request.Config.NetworkEnabled || !validGuestIdentity(*request.Config) || len(request.Config.HomeFiles) != 0 {
			return badGuestConfig()
		}
		return nil
	}
	if request.Config != nil {
		return badGuestConfig()
	}
	return nil
}

func snapshotLoadBody(networked bool) map[string]any {
	body := map[string]any{
		"snapshot_path": "vmstate", "mem_backend": map[string]string{"backend_type": "File", "backend_path": "memory"},
		"vsock_override": map[string]string{"uds_path": "v.sock"}, "resume_vm": false,
	}
	if networked {
		body["network_overrides"] = []map[string]string{{"iface_id": "eth0", "host_dev_name": tapDevice}}
	}
	return body
}

func (n *Native) prepareRestoreNetwork(ctx context.Context, vm *nativeVM, cfg GuestConfig) error {
	if n.direct || os.Getenv("RUNISLE_NATIVE_EGRESS") != "1" {
		return nativeProblem("UNSUPPORTED_CAPABILITY", "This host has no managed egress.", 422)
	}
	settings := newSettings(cfg)
	gateway, err := openGateway(ctx, n.cfg.FirstUID+vm.slot)
	if err != nil {
		return networkUnavailable()
	}
	settings.gateway = gateway
	vm.settings = settings
	return nil
}

func removeRestoreMarker(path, consumer string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || string(data) != consumer {
		return errors.New("the Native restore marker could not be released")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncNativeDirectory(filepath.Dir(path))
}

func (n *Native) removeStoppedClaim(id string) error {
	receipt, err := n.loadClaim(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || receipt.Resource.State != "stopped" {
		return errors.New("the Native restore claim could not be released")
	}
	directory := filepath.Join(n.cfg.Root, "claims")
	if err := os.Remove(filepath.Join(directory, id+".json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncNativeDirectory(directory)
}

func (n *Native) rebindRestoredGuest(ctx context.Context, ref Ref, oldID, token string) error {
	ticker := time.NewTicker(75 * time.Millisecond)
	defer ticker.Stop()
	for {
		attempt, stop := context.WithTimeout(ctx, 500*time.Millisecond)
		prior, err := n.guest(attempt, ref, nativeguest.Request{Action: "ready"})
		stop()
		if err == nil {
			if prior.Ready == nil || prior.Ready.Incarnation != oldID || prior.Ready.MarkerSHA256 != n.imageMarker(ref) {
				return nativeProblem("GUEST_NOT_READY", "The restored Native Guest did not prove its source incarnation.", 409)
			}
			_, err := n.guest(ctx, ref, nativeguest.Request{Action: "snapshot_rebind", Tag: token, Incarnation: ref.ID})
			return err
		}
		if !IsUncertain(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return nativeUnknown()
		case <-ticker.C:
		}
	}
}

func setNativeVMState(ctx context.Context, vm *nativeVM, state string) error {
	return nativeAPI(ctx, vm, http.MethodPatch, "/vm", map[string]string{"state": state}, nil)
}

func inspectSnapshotAsset(ctx context.Context, path string, flush bool) (SnapshotArtifact, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return SnapshotArtifact{}, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return SnapshotArtifact{}, err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 16<<30 {
		return SnapshotArtifact{}, errors.New("invalid Native snapshot artifact")
	}
	sum := sha256.New()
	read, err := io.Copy(sum, &contextReader{ctx, io.LimitReader(f, info.Size()+1)})
	if err != nil || read != info.Size() {
		return SnapshotArtifact{}, errors.New("Native snapshot file length could not be verified")
	}
	if flush {
		if err := f.Sync(); err != nil {
			return SnapshotArtifact{}, err
		}
	}
	return SnapshotArtifact{Size: read, SHA256: hex.EncodeToString(sum.Sum(nil))}, nil
}

func (n *Native) readSnapshot(ctx context.Context, directory, id string) (NativeSnapshot, error) {
	return n.inspectManifest(ctx, directory, id, true)
}

// Reclamation verifies the original manifest and all file hashes. The removed
// image need not be bootable, but a restore still requires full compatibility.
func (n *Native) inspectManifest(ctx context.Context, directory, id string, restore bool) (NativeSnapshot, error) {
	var snapshot NativeSnapshot
	fd, err := unix.Open(filepath.Join(directory, "manifest.json"), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return snapshot, err
	}
	f := os.NewFile(uintptr(fd), "manifest.json")
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 8192 {
		return snapshot, errors.New("invalid Native snapshot manifest")
	}
	data, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil || len(data) > 8192 || json.Unmarshal(data, &snapshot) != nil {
		return snapshot, errors.New("invalid Native snapshot manifest")
	}
	if restore {
		kernel, cpu, err := snapshotCompatibility()
		if err != nil {
			return snapshot, err
		}
		_, knownBuild := n.revision(snapshot.BuildRef)
		limits := n.limitsSnapshot()
		if snapshot.ID != id || snapshot.Host != n.fingerprint || snapshot.Release != NativeFirecrackerVersion || snapshot.Format != nativeSnapshotFormat ||
			!knownBuild || snapshot.HostKernel != kernel || snapshot.CPUFeatures != cpu || snapshot.CPUCount < 1 ||
			snapshot.CPUCount > limits.MaxVCPU || snapshot.MemoryMB < NativeMinMemoryMiB || snapshot.MemoryMB > limits.MaxMemoryMB ||
			snapshot.Memory.Size != int64(snapshot.MemoryMB)<<20 {
			return snapshot, nativeProblem("SNAPSHOT_INCOMPATIBLE", "The Native snapshot is incompatible with this host or immutable build.", 409)
		}
	}
	for name, expected := range map[string]SnapshotArtifact{"memory": snapshot.Memory, "vmstate": snapshot.State, "work.ext4": snapshot.WorkDisk} {
		actual, err := inspectSnapshotAsset(ctx, filepath.Join(directory, name), false)
		if err != nil || actual != expected {
			return snapshot, nativeProblem("SNAPSHOT_ARTIFACT_UNAVAILABLE", "A Native snapshot file is missing or does not match the manifest.", 409)
		}
	}
	return snapshot, nil
}

func snapshotCompatibility() (string, string, error) {
	release, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return "", "", err
	}
	raw, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return "", "", err
	}
	first, _, _ := strings.Cut(string(raw), "\n\n")
	var components []string
	for _, line := range strings.Split(first, "\n") {
		key, value, _ := strings.Cut(line, ":")
		switch strings.TrimSpace(key) {
		case "vendor_id", "cpu family", "model", "stepping", "microcode", "flags":
			components = append(components, strings.TrimSpace(key)+":"+strings.TrimSpace(value))
		}
	}
	if len(components) == 0 {
		return "", "", errors.New("Native CPU compatibility could not be verified")
	}
	sum := sha256.Sum256([]byte(strings.Join(components, "\n")))
	return strings.TrimSpace(string(release)), hex.EncodeToString(sum[:]), nil
}
