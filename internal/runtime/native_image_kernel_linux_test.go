//go:build linux && amd64

package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func imageKernelFixture() []byte {
	b := make([]byte, VMKernelMin)
	copy(b, "\x7fELF\x02\x01\x01")
	e := binary.LittleEndian
	e.PutUint16(b[16:], 2)
	e.PutUint16(b[18:], 62)
	e.PutUint32(b[20:], 1)
	e.PutUint64(b[24:], 0x1000000)
	e.PutUint64(b[32:], 64)
	e.PutUint16(b[52:], 64)
	e.PutUint16(b[54:], 56)
	e.PutUint16(b[56:], 1)
	p := b[64:]
	e.PutUint32(p, 1)
	e.PutUint32(p[4:], 5)
	e.PutUint64(p[24:], 0x1000000)
	e.PutUint64(p[32:], 512)
	e.PutUint64(p[40:], 512)
	return b
}

func TestImageKernelEnvelope(t *testing.T) {
	b := imageKernelFixture()
	valid := func() bool { return ValidImageKernel(bytes.NewReader(b), int64(len(b))) }
	if !valid() {
		t.Fatal("valid physical entry rejected")
	}
	for _, i := range []int{0, 4, 5, 16, 18, 20, 27, 36, 52, 54, 56, 64, 68, 79, 102, 103} {
		saved := b[i]
		b[i] ^= 0xff
		if valid() {
			t.Errorf("malformed ELF accepted at %d", i)
		}
		b[i] = saved
	}
}

func TestNativeImageKernelInheritance(t *testing.T) {
	store := t.TempDir()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	must(os.Chmod(store, 0700))
	platform := NativeAsset{SHA256: strings.Repeat("c", 64), Path: "/platform"}
	n := Native{cfg: NativeConfig{Kernel: platform, Root: t.TempDir(), ImageFactory: &NativeImageConfig{Store: store, UploadUID: os.Getuid()}}}
	data := imageKernelFixture()
	in := ImageRequest{TenantID: "studio", JobID: "vmimg_kernel", TemplateRevisionID: "vmimg_kernel", RuntimeInstanceID: "rocky-local", SourceSHA256: platform.SHA256, SourceSize: 16 << 20, KernelSize: int64(len(data)), KernelSHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	must(checkImageInputs(in))
	dir := filepath.Join(store, in.TenantID, in.JobID)
	must(os.MkdirAll(dir, 0700))
	must(os.WriteFile(filepath.Join(dir, "vmlinux"), data, 0600))
	dst := t.TempDir()
	kernel, err := n.stageImageKernel(context.Background(), dst, in, nativeImage{})
	must(err)
	r := ImageReceipt{KernelSHA256: kernel.SHA256, KernelSizeBytes: in.KernelSize}
	custom := n.imageBuildRef(r)
	if !n.validSealedKernel(dst, r) {
		t.Fatal("uploaded kernel missing")
	}
	parent := n.sealedRevision(dst, r)
	child := t.TempDir()
	inherited, err := n.stageImageKernel(context.Background(), child, ImageRequest{}, parent)
	must(err)
	if inherited.Path == kernel.Path || inherited.SHA256 != kernel.SHA256 {
		t.Fatal("child did not pin a private copy")
	}
	must(os.Remove(kernel.Path))
	if n.validSealedKernel(dst, r) || !n.validSealedKernel(child, r) {
		t.Fatal("invalid revision isolation")
	}
	r.KernelSHA256 = platform.SHA256
	if custom == n.imageBuildRef(r) || n.validSealedKernel(child, r) {
		t.Fatal("wrong kernel accepted")
	}
	r.KernelSizeBytes = 0
	if n.sealedRevision(child, r).kernel != platform || !n.validSealedKernel(child, r) {
		t.Fatal("legacy kernel unavailable")
	}
	in.SourceSHA256 = ""
	in.SourceSize = 0
	in.BaseBuildRef = custom
	in.Script = "true"
	if checkImageInputs(in) == nil {
		t.Fatal("child replaced pinned kernel")
	}
}

func TestNativeImageKernelReuse(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	digest := strings.Repeat("f", 64)
	cfg := &NativeImageConfig{TenantID: "studio", RuntimeInstanceID: "fixture", GuestAgentSHA256: digest}
	n := Native{cfg: NativeConfig{Root: t.TempDir(), ImageFactory: cfg, Kernel: NativeAsset{SHA256: digest}}, fingerprint: digest, build: "sha256:" + digest}
	dir := filepath.Join(n.imagesDir(), "vmimg_origin")
	must(os.MkdirAll(dir, 0700))
	data := imageKernelFixture()
	must(os.WriteFile(filepath.Join(dir, "vmlinux"), data, 0400))
	must(os.WriteFile(filepath.Join(dir, "root.ext4"), []byte("original"), 0400))
	r := ImageReceipt{ColdBoots: 2, SizeBytes: 8, KernelSHA256: fmt.Sprintf("%x", sha256.Sum256(data)), KernelSizeBytes: int64(len(data)), RootFSSHA256: digest, GuestAgentSHA256: digest, MarkerSHA256: digest}
	r.BuildRef = n.imageBuildRef(r)
	r.ProbeSHA256 = imageDigest(r)
	img := sealedImage{Host: n.fingerprint, JobID: "vmimg_origin", TenantID: cfg.TenantID, RequestDigest: digest, Receipt: r}
	must(saveSealedImage(dir, img))
	in := ImageRequest{TenantID: cfg.TenantID, RuntimeInstanceID: cfg.RuntimeInstanceID, JobID: "vmimg_target", TemplateRevisionID: "vmimg_target", SourceSHA256: digest, SourceSize: 48 << 20, KernelRevisionID: img.JobID, KernelBuildRef: r.BuildRef, KernelSize: r.KernelSizeBytes, KernelSHA256: r.KernelSHA256}
	must(checkImageInputs(in))
	for _, change := range []func(*ImageRequest){
		func(v *ImageRequest) { v.KernelRevisionID = "" },
		func(v *ImageRequest) { v.KernelBuildRef = "" },
		func(v *ImageRequest) { v.KernelRevisionID = "../vmimg_origin" },
		func(v *ImageRequest) { v.KernelRevisionID = v.JobID },
		func(v *ImageRequest) { v.KernelSize = 0 },
		func(v *ImageRequest) { v.KernelSHA256 = "" },
		func(v *ImageRequest) { v.BaseBuildRef = n.build },
	} {
		q := in
		change(&q)
		if checkImageInputs(q) == nil {
			t.Fatal("ambiguous or invalid source accepted")
		}
	}
	must(os.Symlink(dir, filepath.Join(n.imagesDir(), "vmimg_link")))
	for _, change := range []func(*ImageRequest){
		func(v *ImageRequest) { v.KernelBuildRef = n.build },
		func(v *ImageRequest) { v.KernelRevisionID = "vmimg_missing" },
		func(v *ImageRequest) { v.KernelRevisionID = "vmimg_link" },
		func(v *ImageRequest) { v.KernelSize++ },
		func(v *ImageRequest) { v.KernelSHA256 = digest },
		func(v *ImageRequest) { v.TenantID = "other" },
		func(v *ImageRequest) { v.RuntimeInstanceID = "other" },
	} {
		q := in
		change(&q)
		if _, err := n.reusableKernel(q); err == nil {
			t.Fatal("unbound source accepted")
		}
	}
	n.stagingBytes = 1 << 60
	if _, err := n.stageImageKernel(t.Context(), t.TempDir(), in, nativeImage{}); err == nil || err.(*Error).Code != "IMAGE_CAPACITY" {
		t.Fatal("staging reservation bypass")
	}
	n.stagingBytes = 0
	dst := t.TempDir()
	copy, err := n.stageImageKernel(t.Context(), dst, in, nativeImage{})
	must(err)
	if copy.SHA256 != r.KernelSHA256 || n.stagingBytes != 0 {
		t.Fatal("unbound kernel copy or leaked reservation")
	}
	if _, err := os.Stat(filepath.Join(dst, "root.ext4")); !os.IsNotExist(err) {
		t.Fatal("source root must never be reused")
	}
	before, err := os.Stat(filepath.Join(dir, "vmlinux"))
	must(err)
	after, err := os.Stat(copy.Path)
	must(err)
	if os.SameFile(before, after) {
		t.Fatal("kernel copy aliases parent")
	}
	must(os.Remove(filepath.Join(dir, "vmlinux")))
	if _, err := n.reusableKernel(in); err == nil {
		t.Fatal("missing source accepted")
	}
	if !n.validSealedKernel(dst, r) {
		t.Fatal("independent copy not retained")
	}
}
