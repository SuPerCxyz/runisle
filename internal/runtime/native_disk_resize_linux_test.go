package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeResizeTestAsset(t *testing.T, path string, data []byte) NativeAsset {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return NativeAsset{Path: path, SHA256: hex.EncodeToString(sum[:])}
}

func createExt4TestDisk(t *testing.T, path string, size int64) {
	t.Helper()
	if _, err := os.Stat("/usr/sbin/mke2fs"); err != nil {
		t.Skip("mke2fs is unavailable")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(size); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("/usr/sbin/mke2fs", "-q", "-t", "ext4", "-F", path).CombinedOutput(); err != nil {
		t.Skipf("mke2fs unavailable for ext4 test fixture: %v: %s", err, strings.TrimSpace(string(output)))
	}
}

func TestNativeCreateImageRejectsInvalidDiskSize(t *testing.T) {
	n := &Native{cfg: NativeConfig{MaxVMs: 1, MaxCPUCount: 1, MaxMemoryMB: 512, MaxDiskMB: 1024}, vms: map[string]*nativeVM{}}
	image := nativeImage{build: "sha256:" + strings.Repeat("a", 64)}
	for _, disk := range []int{1, NativeMinDiskMiB - 1, 1025} {
		_, err := n.createImage(t.Context(), CreateRequest{BuildRef: image.build, CreationKey: "create-test", Timeout: time.Minute, DiskSizeMB: disk}, NativeAsset{}, image, false)
		problem, ok := err.(*Error)
		if !ok || problem.Code != "INVALID_BUILD" || problem.Status != http.StatusUnprocessableEntity || !WasNotDispatched(err) {
			t.Fatalf("disk %d was not rejected before dispatch: %v", disk, err)
		}
	}
}

func TestNativeWorkDiskResize(t *testing.T) {
	if _, err := os.Stat("/usr/sbin/resize2fs"); err != nil {
		t.Skip("resize2fs is unavailable")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "work.ext4")
	const initial = 8 << 20
	const grown = 16 << 20
	createExt4TestDisk(t, path, initial)
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := resizeNativeWorkDisk(t.Context(), path, grown, false, 0, 0); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil || info.Size() != grown || info.Mode().Perm() != 0600 {
		t.Fatalf("resized work disk metadata mismatch: %+v %v", info, err)
	}
	if _, err := os.Stat("/usr/sbin/dumpe2fs"); err == nil {
		output, err := exec.Command("/usr/sbin/dumpe2fs", "-h", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		var blocks, blockSize int64
		for _, line := range strings.Split(string(output), "\n") {
			fields := strings.SplitN(line, ":", 2)
			if len(fields) != 2 {
				continue
			}
			switch strings.TrimSpace(fields[0]) {
			case "Block count":
				if _, err := fmt.Sscanf(strings.TrimSpace(fields[1]), "%d", &blocks); err != nil {
					t.Fatal(err)
				}
			case "Block size":
				if _, err := fmt.Sscanf(strings.TrimSpace(fields[1]), "%d", &blockSize); err != nil {
					t.Fatal(err)
				}
			}
		}
		if blocks*blockSize != grown {
			t.Fatalf("filesystem was not grown: %d blocks x %d", blocks, blockSize)
		}
	}
	if err := resizeNativeWorkDisk(t.Context(), path, grown, false, 0, 0); err != nil {
		t.Fatalf("equal size resize failed: %v", err)
	}
	if err := resizeNativeWorkDisk(t.Context(), path, initial, false, 0, 0); err == nil {
		t.Fatal("work disk shrink was accepted")
	}
	if info, err := os.Lstat(path); err != nil || info.Size() != grown {
		t.Fatalf("rejected shrink changed the file: %+v %v", info, err)
	}
	if err := resizeNativeWorkDisk(t.Context(), filepath.Join(dir, "missing.ext4"), grown, false, 0, 0); err == nil {
		t.Fatal("missing work disk accepted")
	}
}

func TestNativePrepareWithDiskGrowsWorkDisk(t *testing.T) {
	if _, err := os.Stat("/usr/sbin/mke2fs"); err != nil {
		t.Skip("mke2fs is unavailable")
	}
	if _, err := os.Stat("/usr/sbin/resize2fs"); err != nil {
		t.Skip("resize2fs is unavailable")
	}
	root := t.TempDir()
	kernel := writeResizeTestAsset(t, filepath.Join(root, "vmlinux"), []byte("test-kernel"))
	rootfs := writeResizeTestAsset(t, filepath.Join(root, "root.ext4"), []byte("test-root"))
	diskPath := filepath.Join(root, "template-work.ext4")
	createExt4TestDisk(t, diskPath, 8<<20)
	diskData, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatal(err)
	}
	diskSum := sha256.Sum256(diskData)
	disk := NativeAsset{Path: diskPath, SHA256: hex.EncodeToString(diskSum[:])}
	n := &Native{cfg: NativeConfig{Root: root, FirstUID: 1000000, FirstGID: 1000000}, direct: true}
	if err := os.Mkdir(filepath.Join(root, "vms"), 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "vms", "disk-test")
	vm := &nativeVM{image: nativeImage{build: "build", kernel: kernel, root: rootfs}, instance: Instance{ID: "disk-test"},
		dir: dir, jail: dir, slot: 0}
	if err := n.prepareWithDisk(t.Context(), vm, disk, 16); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(vm.jail, "work.ext4")
	info, err := os.Lstat(work)
	if err != nil || info.Size() != 16<<20 || info.Mode().Perm() != 0600 {
		t.Fatalf("prepared work disk mismatch: %+v %v", info, err)
	}
}
