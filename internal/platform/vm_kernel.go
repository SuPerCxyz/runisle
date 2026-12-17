package platform

import (
	"os"
	"syscall"

	"runisle/internal/runtime"
)

const (
	VMKernelMin = runtime.VMKernelMin
	VMKernelMax = runtime.VMKernelMax
)

// Check the loadable ELF envelope without parsing untrusted sections or
// allocating from file-controlled lengths. The Host independently checks
// the bytes it received and has to boot this exact kernel twice.
func validateVMKernel(path string, size int64) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if !runtime.ValidImageKernel(f, size) {
		return conflicts("IMAGE_KERNEL_INVALID", "A compatible uncompressed x86_64 vmlinux is required.")
	}
	return nil
}

// An uploaded kernel may equal the platform bytes, but a platform receipt
// must never satisfy the uploaded-kernel contract (or vice versa).
func (v vmRow) matchesKernel(cfg RuntimeBinding, r runtime.ImageReceipt) bool {
	switch v.KernelSource {
	case "", "platform":
		return v.Kernel == nil && v.KernelSize == 0 && r.KernelSizeBytes == 0 && cfg.CatalogArtifact.KernelDigest == "sha256:"+r.KernelSHA256
	case "uploaded", "reused":
		if v.KernelSize < VMKernelMin || v.KernelSize > VMKernelMax || r.KernelSizeBytes != v.KernelSize || !digestPattern.MatchString(r.KernelSHA256) {
			return false
		}
		if v.KernelSource == "reused" && (!ValidID(v.KernelRevision) || v.Kernel != nil || v.KernelSHA != r.KernelSHA256) {
			return false
		}
		if v.Kind == "base" {
			if v.KernelSource == "reused" {
				return v.Parent == ""
			}
			return v.Parent == "" && v.Kernel != nil && v.Kernel.Name == "vmlinux" && v.Kernel.Size == v.KernelSize && v.Kernel.Digest == r.KernelSHA256
		}
		return v.Kind == "custom" && v.Parent != "" && v.Kernel == nil && v.KernelSHA == r.KernelSHA256
	}
	return false
}
