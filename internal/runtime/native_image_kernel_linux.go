//go:build linux && amd64

package runtime

import (
	"context"
	"io"
	"os"
	"path/filepath"
)

func invalidImageKernel() error {
	return nativeProblem("IMAGE_KERNEL_INVALID", "An uncompressed x86_64 ELF kernel with the pinned size and digest is required.", 422)
}

// Revisions never share mutable files. The helper runs on the platform kernel
// before this revision is used for either verification or ordinary workloads.
func (n *Native) stageImageKernel(ctx context.Context, dir string, in ImageRequest, parent nativeImage) (NativeAsset, error) {
	if in.KernelRevisionID != "" {
		source, err := n.reusableKernel(in)
		if err != nil {
			return NativeAsset{}, err
		}
		parent = source
	}
	size, digest := in.KernelSize, in.KernelSHA256
	if parent.kernelBytes > 0 {
		size, digest = parent.kernelBytes, parent.kernel.SHA256
	}
	if size == 0 {
		return n.cfg.Kernel, nil
	}
	if !n.reserveStaging(size) {
		return NativeAsset{}, imageCapacity()
	}
	defer n.releaseStaging(size)
	asset := NativeAsset{Path: filepath.Join(dir, "vmlinux"), SHA256: digest}
	f, err := os.OpenFile(asset.Path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0400)
	if err != nil {
		return NativeAsset{}, imageCapacity()
	}
	defer f.Close()
	if parent.kernelBytes > 0 {
		err = copyNativeAsset(ctx, parent.kernel, f)
	} else {
		err = n.copyImageInput(ctx, in, "vmlinux", size, digest, f)
	}
	if ctx.Err() != nil {
		return NativeAsset{}, ctx.Err()
	}
	if err != nil || !ValidImageKernel(f, size) {
		return NativeAsset{}, invalidImageKernel()
	}
	if err = f.Sync(); err != nil {
		return NativeAsset{}, imageCapacity()
	}
	return asset, nil
}

// The platform checks publication and access before dispatch and again at
// commit. Under the factory lock, bind the exact local revision to its sealed
// receipt; neither an upload path nor a caller-supplied digest selects a file.
func (n *Native) reusableKernel(in ImageRequest) (nativeImage, error) {
	cfg := n.cfg.ImageFactory
	if cfg == nil || in.TenantID != cfg.TenantID || in.RuntimeInstanceID != cfg.RuntimeInstanceID ||
		in.BaseBuildRef != "" || !jobID.MatchString(in.KernelRevisionID) || in.KernelRevisionID == in.JobID {
		return nativeImage{}, invalidImageKernel()
	}
	dir := filepath.Join(n.imagesDir(), in.KernelRevisionID)
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		return nativeImage{}, invalidImageKernel()
	}
	if st, err := os.Lstat(filepath.Join(dir, "receipt.json")); err != nil || !st.Mode().IsRegular() {
		return nativeImage{}, invalidImageKernel()
	}
	img, err := n.readImage(in.KernelRevisionID)
	r := img.Receipt
	if err != nil || r.BuildRef != in.KernelBuildRef || r.KernelSizeBytes == 0 ||
		r.KernelSizeBytes != in.KernelSize || r.KernelSHA256 != in.KernelSHA256 {
		return nativeImage{}, invalidImageKernel()
	}
	return n.sealedRevision(dir, r), nil
}

func (n *Native) sealedRevision(path string, r ImageReceipt) nativeImage {
	kernel := n.cfg.Kernel
	if r.KernelSizeBytes != 0 {
		kernel = NativeAsset{Path: filepath.Join(path, "vmlinux"), SHA256: r.KernelSHA256}
	}
	return nativeImage{build: r.BuildRef, marker: r.MarkerSHA256, root: NativeAsset{Path: filepath.Join(path, "root.ext4"), SHA256: r.RootFSSHA256}, kernel: kernel, kernelBytes: r.KernelSizeBytes}
}

func (n *Native) validSealedKernel(path string, r ImageReceipt) bool {
	if r.KernelSizeBytes == 0 {
		return r.KernelSHA256 == n.cfg.Kernel.SHA256
	}
	if r.KernelSizeBytes < VMKernelMin || r.KernelSizeBytes > VMKernelMax {
		return false
	}
	asset := n.sealedRevision(path, r).kernel
	st, err := os.Lstat(asset.Path)
	return err == nil && st.Mode().IsRegular() && st.Size() == r.KernelSizeBytes && copyNativeAsset(context.Background(), asset, io.Discard) == nil
}
