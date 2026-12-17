package platform

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrivateObjectDirectories(t *testing.T) {
	parent := t.TempDir()
	target := filepath.Join(parent, "owner")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if store, err := openLocalObjects(filepath.Join(link, "child")); err == nil {
		store.root.Close()
		t.Fatal("storage followed a symlinked parent")
	}
	if _, err := os.Stat(filepath.Join(target, "child")); !os.IsNotExist(err) {
		t.Fatal("rejected root modified the symlink destination")
	}
	if err := os.Chmod(parent, 0100); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(parent, 0700)
	if os.Geteuid() != 0 {
		if _, err := os.ReadDir(parent); !os.IsPermission(err) {
			t.Fatal("fixture must not permit parent enumeration", err)
		}
	}
	if store, err := openLocalObjects(link); err == nil {
		store.root.Close()
		t.Fatal("storage followed a symlink at the root")
	}
	if store, err := openLocalObjects(filepath.Join(link, "child")); err == nil {
		store.root.Close()
		t.Fatal("storage followed a symlink under a search-only parent")
	}
	if err := os.Chmod(parent, 0000); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if store, err := openLocalObjects(target); err == nil {
			store.root.Close()
			t.Fatal("search permission was not enforced")
		}
	}
	if err := os.Chmod(parent, 0100); err != nil {
		t.Fatal(err)
	}
	store, err := openLocalObjects(filepath.Join(target, "one", "two"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.root.Close()
	if err := store.root.Chmod(0755); err != nil {
		t.Fatal(err)
	}
	if _, err := store.tenantDir("test", true); err == nil {
		t.Fatal("public root accepted after startup")
	}
	if err := store.root.Chmod(0000); err != nil {
		t.Fatal(err)
	}
	defer store.root.Chmod(0700)
	if _, err := store.tenantDir("test", true); err == nil {
		t.Fatal("inaccessible root reported as private storage")
	}
}

func TestForeignObjectOwner(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("run as an unprivileged service account")
	}
	path := os.Getenv("RUNISLE_TEST_FOREIGN_OBJECT_ROOT")
	if path == "" {
		t.Skip("requires an isolated root-owned 0700 directory")
	}
	owner, err := os.Stat(path)
	if err != nil || !owner.IsDir() || owner.Mode().Perm() != 0700 {
		t.Fatal("invalid fixture")
	}
	if store, err := openLocalObjects(path); err == nil {
		store.root.Close()
		t.Fatal("accepted object directory owned by another UID")
	}
}

func TestLocalRecoveryGitExpansion(t *testing.T) {
	pack := gitTestPack(t, testGitObject{kind: 3, data: bytes.Repeat([]byte{'a'}, 64<<10)})
	remaining := int64(8192)
	if _, err := inspectGitObjectsBounded(t.Context(), bytes.NewReader(pack), GitArchiveManifest{ObjectFormat: "sha256"}, nil, &remaining); err != errCheckLimit {
		t.Fatal("Git expansion did not stop at the remaining recovery budget", err)
	}
}

func TestLocalRecoveryLimits(t *testing.T) {
	dir, err := openLocalObjects(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	defer dir.root.Close()
	s := &Service{objects: newObjectAccess(dir, dir.archiveScratch)}
	for range cap(s.objects.checks) {
		s.objects.checks <- struct{}{}
	}
	var info WorkspaceStorage
	s.checkRecoveryPoint(context.Background(), Actor{}, workspaceRecord{}, &info)
	if info.Recovery != "busy" || info.CheckedAt != nil {
		t.Fatal("busy check returned a proof")
	}
	<-s.objects.checks
	c := Checkpoint{}
	for i := 0; i <= maxRecoveryCheckBytes/MaxObjectSize; i++ {
		c.Files = append(c.Files, File{Path: "data", SHA256: strings.Repeat("b", 64), Size: MaxObjectSize, Mode: 0600})
	}
	c.ManifestDigest, err = contentDigest(c.Files)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.verifyRecovery(context.Background(), Actor{}, c); err != errCheckLimit {
		t.Fatal("oversized proof issued", err)
	}
}
