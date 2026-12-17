package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeReclaim(t *testing.T) {
	n := &Native{cfg: NativeConfig{FullSnapshot: true, Root: t.TempDir()}, fingerprint: "host"}
	m := NativeSnapshot{ID: "snapshot-example", Host: n.fingerprint, Source: Ref{ID: "sandbox-example"}, BuildRef: "archived"}
	dir, err := n.snapshotDirectory(m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(s string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, s), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for name, asset := range map[string]*SnapshotArtifact{"vmstate": &m.State, "work.ext4": &m.WorkDisk, "memory": &m.Memory} {
		write(name, []byte(name))
		*asset, err = inspectSnapshotAsset(t.Context(), filepath.Join(dir, name), false)
		if err != nil {
			t.Fatal(err)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	write("manifest.json", b)
	in := SnapshotReclaim{Consumer: "restore-test", Manifest: m}
	if n.ReclaimSnapshot(t.Context(), in) == nil {
		t.Fatal("missing marker")
	}
	write("consumed", []byte(in.Consumer))
	linked := filepath.Join(n.cfg.Root, "running")
	if err = os.Link(filepath.Join(dir, "memory"), linked); err != nil {
		t.Fatal(err)
	}
	if n.ReclaimSnapshot(t.Context(), in) == nil {
		t.Fatal("linked memory")
	}
	if err = os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	write("memory", []byte("broken"))
	if n.ReclaimSnapshot(t.Context(), in) == nil {
		t.Fatal("tamper")
	}
	write("memory", []byte("memory"))
	for range 2 {
		if err = n.ReclaimSnapshot(t.Context(), in); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("assets after success")
	}
	in.Consumer = "restore-different"
	if n.ReclaimSnapshot(t.Context(), in) == nil {
		t.Fatal("non-identical replay")
	}
}
