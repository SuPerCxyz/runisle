package platform

import (
	"runisle/internal/runtime"
	"strings"
	"testing"
)

func TestVMKernelUploadBoundary(t *testing.T) {
	root := VMFile{Name: "root.ext4", Size: vmImageLimit}
	kernel := VMFile{Name: "vmlinux", Size: 42<<20 + 512}
	in := VMCreate{Name: "kernel", Source: &root, Kernel: &kernel}
	if err := in.validate("base"); err != nil {
		t.Fatal(err)
	}
	p, k := newVMPart(root), newVMPart(kernel)
	if len(p.Missing) != 2048 || p.Missing[2047] != 2047 || len(k.Missing) != 11 {
		t.Fatal("incorrect upload extent")
	}
	v := vmRow{VMImage: VMImage{Kernel: &k, Source: &p}}
	p.Missing = nil
	if v.complete() {
		t.Fatal("kernel skipped")
	}
	k.Missing = nil
	if !v.complete() {
		t.Fatal("failed to finalize complete pair")
	}
	root.Size += 512
	if in.validate("base") == nil {
		t.Fatal("oversized root")
	}
	root.Size -= 512
	for _, size := range []int64{0, VMKernelMin - 1, VMKernelMax + 1} {
		kernel.Size = size
		if in.validate("base") == nil {
			t.Fatal("invalid kernel accepted")
		}
	}
	kernel.Size = VMKernelMax
	if in.validate("base") != nil {
		t.Fatal("upper bound refused")
	}
	in.Source = nil
	in.Parent = "base"
	in.Script = "true"
	if in.validate("custom") == nil {
		t.Fatal("child substituted kernel")
	}
	// Both import orders fit after the first upload finishes; no disk floor is waived.
	big, small := int64(vmImageLimit+VMKernelMax), int64(2<<30+VMKernelMax)
	if big+3*small > vmTenantQuota || small+3*big > vmTenantQuota || big+small+2*big+8*(64<<20) > vmTenantQuota {
		t.Fatal("quota mismatch")
	}
}

func TestVMKernelReceiptIdentity(t *testing.T) {
	hash := strings.Repeat("b", 64)
	cfg := RuntimeBinding{CatalogArtifact: PinnedEnvironmentArtifact{KernelDigest: "sha256:" + hash}}
	r := runtime.ImageReceipt{KernelSHA256: hash, SizeBytes: vmImageLimit}
	v := vmRow{VMImage: VMImage{Kind: "base"}}
	if !v.matchesKernel(cfg, r) {
		t.Fatal("legacy image rejected")
	}
	v.KernelSource = "uploaded"
	v.KernelSize = VMKernelMin
	v.Kernel = &VMPart{VMFile: VMFile{Name: "vmlinux", Digest: hash, Size: VMKernelMin}}
	if v.matchesKernel(cfg, r) {
		t.Fatal("silent fallback to platform bytes")
	}
	r.KernelSizeBytes = VMKernelMin
	if !v.matchesKernel(cfg, r) || v.matchesKernel(cfg, runtime.ImageReceipt{KernelSizeBytes: VMKernelMin, KernelSHA256: strings.Repeat("a", 64)}) {
		t.Fatal("digest mismatch")
	}
	v.Kind, v.Parent, v.Kernel, v.KernelSHA = "custom", "parent", nil, hash
	if !v.matchesKernel(cfg, r) {
		t.Fatal("pinned child rejected")
	}
	v.receipt = &r
	if v.binding(cfg).vmBytes != vmImageLimit+VMKernelMin {
		t.Fatal("capacity excludes kernel")
	}
	r.KernelSizeBytes++
	if v.matchesKernel(cfg, r) {
		t.Fatal("size change accepted")
	}
}

func TestVMKernelLaunchScope(t *testing.T) {
	var b sandboxRecord
	b.ProviderKind, b.TemplateRevisionID = runtime.NativeKind, "vmimg_example"
	if !factoryLaunch("sandbox.create", b) || !factoryLaunch(sandboxStart, b) || !factoryLaunch(sandboxReboot, b) || factoryLaunch(sandboxStop, b) || factoryLaunch("sandbox.exec", b) {
		t.Fatal("factory launch operation scope")
	}
	b.ProviderKind = runtime.E2BKind
	if factoryLaunch("sandbox.create", b) {
		t.Fatal("E2B timeout changed")
	}
	b.ProviderKind, b.TemplateRevisionID = runtime.NativeKind, "default"
	if factoryLaunch("sandbox.create", b) {
		t.Fatal("platform timeout changed")
	}
}

func TestVMKernelCheckedInputProjection(t *testing.T) {
	a := Actor{TenantID: "test", Role: "admin"}
	declared := strings.Repeat("a", 64)
	v := vmRow{tenant: a.TenantID, VMImage: VMImage{State: "failed", Kind: "base", Source: &VMPart{VMFile: VMFile{Digest: declared}}, Kernel: &VMPart{VMFile: VMFile{Digest: declared}}}}
	old := v.view(a)
	if old.Source.Digest != "" || old.Kernel.Digest != "" || v.Source.Digest != declared || v.Kernel.Digest != declared {
		t.Fatal("legacy failure declaration leaked or changed")
	}
	v.inputsChecked = true
	checked := v.view(a)
	if checked.Source.Digest != declared || checked.Kernel.Digest != declared || checked.KernelSHA != "" || checked.GuestKernel != "" {
		t.Fatal("input evidence and boot evidence were confused")
	}
	viewer := v.view(Actor{TenantID: "test", Role: "viewer"})
	if viewer.Kernel != nil || viewer.Source != nil {
		t.Fatal("private inputs disclosed")
	}
}
