package guestarchive

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProtectedFileBoundaries(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"bucket", ".ssh", ".git"} {
		if err := root.Mkdir(name, 0700); err != nil {
			t.Fatal(err)
		}
	}
	prior, newValue := []byte("before"), []byte("after")
	digest := FileDigest(prior)
	if err := root.WriteFile(".ssh/hidden", prior, 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Link(".ssh/hidden", "alias"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink(".ssh", "parent"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink(".ssh/hidden", "leaf"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"parent/hidden", "leaf", "alias", ".ssh/hidden", ".git/config", "bucket/.env", "../forbidden", "/target"} {
		if _, err := ReadGuestFile(root, name); err == nil {
			t.Fatalf("read forbidden path %q", name)
		}
		for _, expected := range []*string{nil, &digest} {
			if err := ReplaceGuestFile(root, name, newValue, expected, -1); err == nil {
				t.Fatalf("published forbidden path %q", name)
			}
		}
	}
	if hidden, err := root.ReadFile(".ssh/hidden"); err != nil || !bytes.Equal(hidden, prior) {
		t.Fatal("protected target changed")
	}
	if err := ReplaceGuestFile(root, "bucket/item", prior, nil, -1); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceGuestFile(root, "bucket/item", newValue, nil, -1); !errors.Is(err, ErrFileConflict) {
		t.Fatal("expected create conflict")
	}
	if err := ReplaceGuestFile(root, "bucket/item", newValue, &digest, -1); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceGuestFile(root, "bucket/item", prior, &digest, -1); !errors.Is(err, ErrFileConflict) {
		t.Fatal("expected stale CAS conflict")
	}
	if found, err := ReadGuestFile(root, "bucket/item"); err != nil || !bytes.Equal(found, newValue) {
		t.Fatal("unexpected final bytes")
	}
}

func TestProtectedFileSize(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	data := bytes.Repeat([]byte{0, 255}, MaxArtifactFileBytes/2)
	if err := ReplaceGuestFile(root, "max.bin", data, nil, -1); err != nil {
		t.Fatal(err)
	}
	if found, err := ReadGuestFile(root, "max.bin"); err != nil || !bytes.Equal(found, data) {
		t.Fatal("8 MiB boundary failed")
	}
	data = append(data, 0)
	if err := ReplaceGuestFile(root, "too-large.bin", data, nil, -1); err == nil {
		t.Fatal("oversized write accepted")
	}
	if err := root.WriteFile("too-large.bin", data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadGuestFile(root, "too-large.bin"); !errors.Is(err, ErrFileLimit) {
		t.Fatal("oversized read accepted")
	}
}

func TestProtectedArtifactRange(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"bucket", ".ssh", ".git"} {
		if err := root.Mkdir(name, 0700); err != nil {
			t.Fatal(err)
		}
	}
	data := bytes.Repeat([]byte("0123456789abcdef"), 512*1024) // 8 MiB
	if err := root.WriteFile("result.bin", data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("linked.bin", data[:64], 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(".ssh/hidden", data[:64], 0600); err != nil {
		t.Fatal(err)
	}
	if err := root.Link("linked.bin", "alias"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink("result.bin", "link"); err != nil {
		t.Fatal(err)
	}
	info, err := StatGuestArtifactFile(root, "result.bin")
	if err != nil || info.Path != "result.bin" || info.Size != int64(len(data)) || !ValidDigest(info.Version) {
		t.Fatalf("stat failed: %+v %v", info, err)
	}
	for _, name := range []string{"..", "../x", "alias", "link", ".ssh/hidden", ".git/config", "bucket/.env", "missing"} {
		if _, err := StatGuestArtifactFile(root, name); err == nil {
			t.Fatalf("forbidden stat %q accepted", name)
		}
		if _, _, err := ReadGuestArtifactRange(root, name, 0, 1024, info.Version); err == nil {
			t.Fatalf("forbidden range %q accepted", name)
		}
	}
	receipt, part, err := ReadGuestArtifactRange(root, "result.bin", int64(len(data))-4096, 4096, info.Version)
	if err != nil || receipt.Path != "result.bin" || receipt.Offset != int64(len(data))-4096 || receipt.Length != 4096 ||
		!bytes.Equal(part, data[len(data)-4096:]) {
		t.Fatalf("range read failed: %+v %v", receipt, err)
	}
	if _, _, err := ReadGuestArtifactRange(root, "result.bin", int64(len(data))+1, ArtifactRangeChunk, info.Version); !errors.Is(err, ErrFileRange) {
		t.Fatalf("past-EOF range accepted: %v", err)
	}
	if _, _, err := ReadGuestArtifactRange(root, "result.bin", 0, ArtifactRangeChunk, info.Version); err != nil {
		t.Fatal("8 MiB range rejected", err)
	}
	if _, _, err := ReadGuestArtifactRange(root, "result.bin", 0, ArtifactRangeChunk+1, info.Version); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized range request accepted: %v", err)
	}
	if err := root.WriteFile("result.bin", append(bytes.Clone(data), 0), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadGuestArtifactRange(root, "result.bin", 0, 4096, info.Version); !errors.Is(err, ErrFileConflict) {
		t.Fatalf("stale version accepted: %v", err)
	}
	if err := root.WriteFile("large-sparse.bin", nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Sparse metadata only: verifies the 10 GiB boundary without allocating disk.
	if err := os.Truncate(filepath.Join(dir, "large-sparse.bin"), MaxSandboxArtifactBytes); err != nil {
		t.Fatal(err)
	}
	large, err := StatGuestArtifactFile(root, "large-sparse.bin")
	if err != nil || large.Size != MaxSandboxArtifactBytes {
		t.Fatalf("10 GiB stat rejected: %+v %v", large, err)
	}
	if _, _, err := ReadGuestArtifactRange(root, "large-sparse.bin", large.Size-4, 4, large.Version); err != nil {
		t.Fatalf("tail range rejected: %v", err)
	}
	if _, _, err := ReadGuestArtifactRange(root, "result.bin", 0, 1, "not-a-digest"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid version accepted: %v", err)
	}
	if err := os.Truncate(filepath.Join(dir, "large-sparse.bin"), MaxSandboxArtifactBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := StatGuestArtifactFile(root, "large-sparse.bin"); !errors.Is(err, ErrFileLimit) {
		t.Fatalf("over-limit stat accepted: %v", err)
	}
	for _, q := range []ArtifactRangeRequest{
		{Path: "result.bin", Offset: 0, Limit: 0},
		{Path: "result.bin", Offset: 0, Limit: ArtifactRangeChunk, Version: info.Version},
	} {
		if !q.Valid() {
			t.Fatalf("valid artifact request rejected: %+v", q)
		}
	}
	for _, q := range []ArtifactRangeRequest{
		{Path: "../x", Offset: 0, Limit: 0},
		{Path: "result.bin", Offset: 1, Limit: 0},
		{Path: "result.bin", Offset: -1, Limit: 1, Version: info.Version},
		{Path: "result.bin", Offset: 0, Limit: ArtifactRangeChunk + 1, Version: info.Version},
		{Path: "result.bin", Offset: 0, Limit: 1},
		{Path: "result.bin", Offset: 0, Limit: 1, Version: "bad"},
	} {
		if q.Valid() {
			t.Fatalf("invalid artifact request accepted: %+v", q)
		}
	}
}
