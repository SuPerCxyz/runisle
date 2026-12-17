//go:build linux && amd64

package runtime

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
	"runisle/internal/nativeguest"
)

func imageInvalid() *Error {
	return nativeProblem("INVALID_IMAGE_INPUT", "Expected a pinned raw ext4 image or an approved Native build and offline script.", 422)
}
func imageCapacity() *Error {
	return nativeProblem("IMAGE_CAPACITY", "Insufficient space for the private disk, verification copies and host reserve.", 409)
}
func imageKey() string {
	var r [16]byte
	_, _ = rand.Read(r[:])
	return "image-" + hex.EncodeToString(r[:])
}
func checkImageInputs(in ImageRequest) error {
	if in.JobID != in.TemplateRevisionID || !jobID.MatchString(in.JobID) || !imageID.MatchString(in.TenantID) || !imageID.MatchString(in.RuntimeInstanceID) {
		return imageInvalid()
	}
	if in.KernelBuildRef != "" || in.KernelRevisionID != "" {
		if !ValidNativeBuildRef(in.KernelBuildRef) || !jobID.MatchString(in.KernelRevisionID) || in.KernelRevisionID == in.JobID || in.KernelSize == 0 {
			return invalidImageKernel()
		}
	}
	if in.KernelSHA256 != "" || in.KernelSize != 0 {
		if in.BaseBuildRef != "" || !nativeDigest.MatchString(in.KernelSHA256) || in.KernelSize < VMKernelMin || in.KernelSize > VMKernelMax {
			return invalidImageKernel()
		}
	}
	if in.BaseBuildRef == "" {
		if !nativeDigest.MatchString(in.SourceSHA256) || in.SourceSize < 16<<20 || in.SourceSize > 8<<30 || in.SourceSize%512 != 0 || in.Script != "" || len(in.Packages) != 0 {
			return imageInvalid()
		}
		return nil
	}
	if !ValidNativeBuildRef(in.BaseBuildRef) || in.SourceSize != 0 || in.SourceSHA256 != "" || strings.TrimSpace(in.Script) == "" || len(in.Script) > 16<<10 || strings.ContainsRune(in.Script, 0) || len(in.Packages) > 8 || in.AutoCleanup {
		return imageInvalid()
	}
	names := map[string]bool{}
	for _, p := range in.Packages {
		if names[p.Name] || !imagePackageName.MatchString(p.Name) || p.Size < 1 || p.Size > 64<<20 || !nativeDigest.MatchString(p.SHA256) {
			return imageInvalid()
		}
		names[p.Name] = true
	}
	return nil
}

// Traverse directly from a pinned store descriptor. Symlinks, hardlinks,
// non-regular files and caller-supplied paths cannot redirect the Host read.
func (n *Native) copyImageInput(ctx context.Context, in ImageRequest, key string, size int64, digest string, w io.Writer) error {
	cfg := n.cfg.ImageFactory
	dir, err := unix.Openat2(unix.AT_FDCWD, cfg.Store, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS})
	if err != nil {
		return imageInvalid()
	}
	defer unix.Close(dir)
	var st unix.Stat_t
	if unix.Fstat(dir, &st) != nil || int(st.Uid) != cfg.UploadUID || st.Mode&0777 != 0700 {
		return imageInvalid()
	}
	fd, err := unix.Openat2(dir, filepath.Join(in.TenantID, in.JobID, key), &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV})
	if err != nil {
		return imageInvalid()
	}
	f := os.NewFile(uintptr(fd), "image-input")
	defer f.Close()
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != cfg.UploadUID || st.Mode&0077 != 0 || st.Nlink != 1 || st.Size != size {
		return imageInvalid()
	}
	h := sha256.New()
	count, err := io.Copy(io.MultiWriter(w, h), &contextReader{ctx, io.LimitReader(f, size+1)})
	if err != nil || count != size || hex.EncodeToString(h.Sum(nil)) != digest {
		return imageInvalid()
	}
	return nil
}

func (n *Native) buildImage(ctx context.Context, in ImageRequest, dest string) (*ImageReceipt, error) {
	cfg := n.cfg.ImageFactory
	if err := checkImageInputs(in); err != nil {
		return nil, err
	}
	if cfg.RuntimeInstanceID != in.RuntimeInstanceID {
		return nil, imageInvalid()
	}
	dir, err := os.MkdirTemp(n.imagesDir(), ".building-")
	if err != nil {
		return nil, imageCapacity()
	}
	defer os.RemoveAll(dir)
	size := in.SourceSize
	var disk NativeAsset
	var parent nativeImage
	if in.BaseBuildRef != "" {
		base, ok := n.revision(in.BaseBuildRef)
		if !ok {
			return nil, imageInvalid()
		}
		parent = base
		disk = base.root
		st, err := os.Lstat(disk.Path)
		if err != nil {
			return nil, imageInvalid()
		}
		size = st.Size()
	}
	kernelSize := in.KernelSize + parent.kernelBytes
	if !n.roomForImages(2*(size+kernelSize) + 1<<30) {
		return nil, imageCapacity()
	}
	kernel, err := n.stageImageKernel(ctx, dir, in, parent)
	if err != nil {
		return nil, err
	}
	if in.BaseBuildRef == "" {
		disk = NativeAsset{Path: filepath.Join(dir, "source.ext4"), SHA256: in.SourceSHA256}
		f, err := os.OpenFile(disk.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0400)
		if err != nil {
			return nil, imageCapacity()
		}
		if !n.reserveStaging(size) {
			_ = f.Close()
			return nil, imageCapacity()
		}
		e := n.copyImageInput(ctx, in, "root.ext4", size, disk.SHA256, f)
		n.releaseStaging(size)
		if errors.Join(e, f.Sync(), f.Close()) != nil {
			return nil, imageInvalid()
		}
	} else {
		// A fresh helper reboot separates script execution from trusted sealing.
		disk, err = n.prepareImageVM(ctx, in, disk, filepath.Join(dir, "prepared.ext4"), "")
		if err != nil {
			return nil, err
		}
	}
	marker := "runisle/factory/1 " + imageDigest(in) + "\n"
	sealed, err := n.prepareImageVM(ctx, in, disk, filepath.Join(dir, "root.ext4"), marker)
	if err != nil {
		return nil, err
	}
	if err = os.Remove(disk.Path); err != nil {
		return nil, err
	}
	rec := ImageReceipt{SizeBytes: size, RootFSSHA256: sealed.SHA256, KernelSHA256: kernel.SHA256, KernelSizeBytes: kernelSize, GuestAgentSHA256: cfg.sealAgent(), MarkerSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(marker)))}
	rec.BuildRef = n.imageBuildRef(rec)
	rec, err = n.verifyImage(ctx, dir, rec)
	if err != nil {
		return nil, err
	}
	img := sealedImage{TenantID: in.TenantID, JobID: in.JobID, Host: n.fingerprint, RequestDigest: imageDigest(in), Receipt: rec}
	if err = saveSealedImage(dir, img); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if err = os.Rename(dir, dest); err != nil {
		return nil, err
	}
	if err = syncNativeDirectory(n.imagesDir()); err != nil {
		return nil, err
	}
	n.rememberImage(dest, rec)
	return &rec, nil
}

// The same single-disk budget applies to base, factory and ordinary guests.
// Count outstanding copies before the filesystem reflects their full size.
func (n *Native) reserveStaging(bytes int64) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.roomForImages(n.stagingBytes + bytes) {
		return false
	}
	n.stagingBytes += bytes
	return true
}
func (n *Native) releaseStaging(bytes int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stagingBytes -= bytes
}
func (n *Native) roomForImages(bytes int64) bool {
	var fs unix.Statfs_t
	return bytes > 0 && unix.Statfs(n.cfg.Root, &fs) == nil && fs.Ffree > 4096 && fs.Bavail*uint64(fs.Bsize) > uint64(bytes)+(512<<20)
}
func (n *Native) cleanupImageVM(ref Ref) error {
	cancelCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return n.Kill(cancelCtx, ref)
}

// Only complete, fixed responses from the platform helper may cross the
// boundary as specific failures. Never include guest-controlled text.
func imageHelperFailure(line []byte, readErr error, installing bool) *Error {
	if readErr == nil {
		switch string(line) {
		case "dirty\n":
			return nativeProblem("IMAGE_RUNTIME_DIR_NOT_EMPTY", "A runtime mount directory failed the empty-directory check.", 422)
		case "identity\n":
			return nativeProblem("IMAGE_IDENTITY_REJECTED", "The system disk failed the machine identity check.", 422)
		case "cleanup\n":
			return nativeProblem("IMAGE_CLEANUP_FAILED", "Automatic cleanup of the copied system disk failed.", 422)
		}
	}
	if installing {
		return nativeProblem("IMAGE_SCRIPT_FAILED", "The offline package or initialization step failed.", 422)
	}
	return nativeProblem("IMAGE_SEAL_FAILED", "The isolated guest could not prepare a clean ext4 system disk.", 422)
}

func (n *Native) prepareImageVM(parent context.Context, in ImageRequest, disk NativeAsset, dest, marker string) (out NativeAsset, err error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Minute)
	defer cancel()
	image := nativeImage{helper: true, kernel: n.cfg.Kernel, root: n.cfg.ImageFactory.Helper, build: n.build}
	key := imageKey()
	ref := Ref{ID: key, CreationKey: key}
	limits := n.limitsSnapshot()
	_, err = n.createImage(ctx, CreateRequest{BuildRef: n.build, CreationKey: key, Timeout: 10 * time.Minute, CPUCount: 1, MemoryMB: min(1024, limits.MaxMemoryMB)}, disk, image, true)
	if err != nil {
		return out, err
	}
	defer func() {
		if e := n.cleanupImageVM(ref); e != nil {
			err = e
		}
	}()
	vm, err := n.lookup(ref)
	if err != nil {
		return out, err
	}
	conn, reader, err := n.waitFactory(ctx, vm, ref)
	if err != nil {
		return out, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	action := nativeguest.ImageAction{Marker: marker, AutoCleanup: in.AutoCleanup}
	expected := "sealed"
	if marker == "" {
		expected = "prepared"
		action.Script = in.Script
		for _, p := range in.Packages {
			action.Packages = append(action.Packages, nativeguest.ImageInput{Name: p.Name, SHA256: p.SHA256, Size: p.Size})
		}
	}
	if err = json.NewEncoder(conn).Encode(action); err != nil {
		return out, nativeUnknown()
	}
	for _, p := range action.Packages {
		if err = n.copyImageInput(ctx, in, "packages/"+p.Name, p.Size, p.SHA256, conn); err != nil {
			return out, err
		}
	}
	line, e := reader.ReadSlice('\n')
	if e != nil || string(line) != expected+"\n" {
		return out, imageHelperFailure(line, e, marker == "")
	}
	if _, err = conn.Write([]byte{1}); err != nil {
		return out, nativeUnknown()
	}
	select {
	case <-vm.done:
	case <-ctx.Done():
		return out, ctx.Err()
	case <-time.After(12 * time.Second):
		return out, nativeProblem("IMAGE_SHUTDOWN_TIMEOUT", "The preparation VM did not shut down.", 503)
	}
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if vm.cleaned || vm.command.ProcessState == nil || !vm.command.ProcessState.Success() {
		return out, nativeUnknown()
	}
	if err = os.Rename(filepath.Join(vm.jail, "work.ext4"), dest); err != nil {
		return out, err
	}
	f, err := os.Open(dest)
	if err != nil {
		return out, err
	}
	defer f.Close()
	if err = errors.Join(f.Chown(os.Geteuid(), os.Getegid()), f.Chmod(0400), f.Sync()); err != nil {
		return out, err
	}
	h := sha256.New()
	if _, err = io.Copy(h, &contextReader{ctx, f}); err != nil {
		return out, err
	}
	return NativeAsset{Path: dest, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}
func (n *Native) waitFactory(ctx context.Context, vm *nativeVM, ref Ref) (net.Conn, *bufio.Reader, error) {
	limit, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(80 * time.Millisecond)
	defer ticker.Stop()
	for {
		conn, reader, e := n.dialGuest(limit, ref)
		if e == nil {
			if end, ok := ctx.Deadline(); ok {
				_ = conn.SetDeadline(end)
			}
			return conn, reader, nil
		}
		select {
		case <-vm.done:
			return nil, nil, nativeProblem("IMAGE_HELPER_FAILED", "Image preparation VM stopped early.", 422)
		case <-limit.Done():
			return nil, nil, nativeUnknown()
		case <-ticker.C:
		}
	}
}
