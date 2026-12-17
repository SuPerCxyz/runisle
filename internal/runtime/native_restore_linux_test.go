package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResumeCapturedRequiresLiveCapture(t *testing.T) {
	n := &Native{cfg: NativeConfig{Root: t.TempDir(), FullSnapshot: true}, fingerprint: "host"}
	directory, err := n.snapshotDirectory("snapshot-example")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	vm := &nativeVM{cleaned: true}
	if err := n.resumeCapturedVM(context.Background(), vm, Ref{ID: "source-example"}, "snapshot-example"); !IsMissing(err) {
		t.Fatalf("stale VM was not rejected: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(directory, "continued")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("continued marker was written before validating the parent VM: %v", err)
	}
}

func TestRemoveRestoreMarker(t *testing.T) {
	directory := t.TempDir()
	marker := filepath.Join(directory, "consumed")
	if err := os.WriteFile(marker, []byte("restore-example"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := removeRestoreMarker(marker, "different-restore"); err == nil {
		t.Fatal("foreign restore marker was removed")
	}
	if _, err := os.Lstat(marker); err != nil {
		t.Fatalf("foreign marker disappeared: %v", err)
	}
	if err := removeRestoreMarker(marker, "restore-example"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owned restore marker remains: %v", err)
	}
	if err := removeRestoreMarker(marker, "restore-example"); err != nil {
		t.Fatalf("missing marker was not treated as already released: %v", err)
	}
}

func TestRemoveStoppedClaimForRestoreRetry(t *testing.T) {
	root := t.TempDir()
	claims := filepath.Join(root, "claims")
	if err := os.Mkdir(claims, 0700); err != nil {
		t.Fatal(err)
	}
	n := &Native{cfg: NativeConfig{Root: root}, fingerprint: "host"}
	write := func(id, state string) {
		t.Helper()
		raw, err := json.Marshal(nativeClaim{Resource: Instance{ID: id, State: state}, Host: "host"})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(claims, id+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("restore-failed", "stopped")
	if err := n.removeStoppedClaim("restore-failed"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(claims, "restore-failed.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stopped restore claim remains: %v", err)
	}
	write("restore-active", "running")
	if err := n.removeStoppedClaim("restore-active"); err == nil {
		t.Fatal("active claim was released")
	}
	if _, err := os.Lstat(filepath.Join(claims, "restore-active.json")); err != nil {
		t.Fatalf("active claim disappeared: %v", err)
	}
}
