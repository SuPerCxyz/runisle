//go:build linux && amd64

package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNativeVolumeLifecycle(t *testing.T) {
	ctx := context.Background()
	n := &Native{cfg: NativeConfig{Root: t.TempDir(), Volumes: true, GracefulStop: true}, direct: true}
	if err := n.initVolumes(); err != nil {
		t.Fatal(err)
	}
	info := VolumeRequest{Action: "create", TenantID: "tenant", VolumeID: "vol_" + strings.Repeat("1", 24), FilesystemID: strings.Repeat("f", 32), SizeMiB: 64}
	run := func(a VolumeRequest) VolumeReceipt {
		t.Helper()
		out, err := n.Volume(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	reject := func(a VolumeRequest) {
		t.Helper()
		if _, err := n.Volume(ctx, a); err == nil {
			t.Fatal("unexpected success", a.Action)
		}
	}
	small := info
	small.SizeMiB = 1
	reject(small)
	if run(info) != run(info) {
		t.Fatal("non-idempotent creation")
	}
	vm := &nativeVM{instance: Instance{ID: "guest", Volume: &VolumeBinding{TenantID: info.TenantID, SandboxID: "sandbox", VolumeID: info.VolumeID, Epoch: 1, SizeMiB: info.SizeMiB, FilesystemID: info.FilesystemID}}, jail: t.TempDir()}
	if err := n.mountVolume(vm); err != nil {
		t.Fatal(err)
	}
	info.Epoch = 1
	info.Action = "observe"
	if got := run(info); got.OwnerID != vm.instance.ID || got.Epoch != info.Epoch {
		t.Fatal("missing owner")
	}
	other := &nativeVM{instance: Instance{ID: "other", Volume: vm.instance.Volume}, jail: t.TempDir()}
	if err := n.mountVolume(other); err == nil {
		t.Fatal("second writer succeeded")
	}
	info.Action = "delete"
	info.NotAfter = time.Now().Add(time.Minute)
	reject(info)
	if err := n.returnVolume(vm.jail, vm.instance, nil); err == nil {
		t.Fatal("active writer displaced after host restart")
	}
	if err := vm.volumeLock.Close(); err != nil {
		t.Fatal(err)
	}
	// Reconstruct a host after receiving the physical receipt but before publication.
	n = &Native{cfg: n.cfg, direct: true}
	work := filepath.Join(vm.jail, "work.ext4")
	if err := os.Rename(work, work+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(work, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(work, int64(info.SizeMiB)<<20); err != nil {
		t.Fatal(err)
	}
	if err := n.returnVolume(vm.jail, vm.instance, nil); err == nil {
		t.Fatal("replaced disk imported after restart")
	}
	if err := os.Rename(work+".saved", work); err != nil {
		t.Fatal(err)
	}
	if err := n.returnVolume(vm.jail, vm.instance, nil); err != nil {
		t.Fatal(err)
	}
	if err := n.returnVolume(vm.jail, vm.instance, nil); err != nil {
		t.Fatal(err)
	}
	if err := n.mountVolume(other); err == nil {
		t.Fatal("stale fencing epoch accepted")
	}
	info.Action = "extend"
	info.SizeMiB = 96
	if got := run(info); got.SizeMiB != 96 || run(info) != got {
		t.Fatal("growth receipt")
	}
	info.SizeMiB = 64
	reject(info)
	info.SizeMiB = 96
	info.Action = "verify"
	original := run(info)
	b := info
	b.Action = "backup"
	b.SourceID = info.VolumeID
	b.VolumeID = "bak_" + strings.Repeat("b", 24)
	backup := run(b)
	if backup.SHA256 != original.SHA256 || backup != run(b) {
		t.Fatal("backup mismatch")
	}
	restore := b
	restore.Action = "restore"
	restore.SourceID = b.VolumeID
	restore.SourceSHA256 = backup.SHA256
	restore.VolumeID = "vol_" + strings.Repeat("c", 24)
	restore.Epoch = 0
	if got := run(restore); got.SHA256 != backup.SHA256 || run(restore) != got {
		t.Fatal("restored disk diverges")
	}
	path := func(v VolumeRequest) string {
		dir, err := n.volumeDirectory(v.TenantID, v.VolumeID)
		if err != nil {
			t.Fatal(err)
		}
		return filepath.Join(dir, "disk.ext4")
	}
	alter := func(p string) {
		f, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err = f.WriteAt([]byte("after"), 0); err != nil {
			t.Fatal(err)
		}
	}
	alter(path(restore))
	restored := restore
	restored.Action = "verify"
	restored.SourceSHA256 = ""
	if run(restored).SHA256 == original.SHA256 || run(info) != original {
		t.Fatal("restored disk shares source")
	}
	alter(path(b))
	restore.VolumeID = "vol_" + strings.Repeat("d", 24)
	reject(restore)
	b.Action = "verify"
	b.Epoch = 0
	b.SourceSHA256 = backup.SHA256
	reject(b)
	p := path(info)
	if err := os.Link(p, p+".alias"); err != nil {
		t.Fatal(err)
	}
	reject(info)
	if err := os.Remove(p + ".alias"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(p, p+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p+".saved", p); err != nil {
		t.Fatal(err)
	}
	reject(info)
	if err := os.Rename(p+".saved", p); err != nil {
		t.Fatal(err)
	}
	if run(info) != original {
		t.Fatal("old disk damaged")
	}
	info.Action = "fence"
	info.Epoch = 2
	if run(info).Epoch != 2 || run(info).Epoch != 2 {
		t.Fatal("fencing a declined launch failed")
	}
	info.Action = "delete"
	dir := filepath.Dir(path(info))
	info.ObserveOnly = true
	reject(info)
	info.ObserveOnly = false
	info.NotAfter = time.Now().Add(-time.Minute)
	reject(info)
	info.NotAfter = time.Now().Add(time.Minute)
	if err := os.Rename(dir, dir+".deleting"); err != nil {
		t.Fatal(err)
	}
	run(info)
	info.ObserveOnly = true
	run(info)
	info.Epoch++
	reject(info)
	info.Action = "create"
	reject(info)
}
