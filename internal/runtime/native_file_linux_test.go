package runtime

import (
	"bytes"
	"testing"

	"runisle/internal/guestarchive"
)

func TestNativeFileResponseIntegrity(t *testing.T) {
	data := []byte("safe file")
	q := guestarchive.FileRequest{Path: "note", Limit: 32}
	file := GuestFile{Path: q.Path, Size: int64(len(data)), SHA256: guestarchive.FileDigest(data)}
	bad := file
	if err := receiveNativeFile(bytes.NewReader(data[:1]), q, &bad); err == nil {
		t.Fatal("short body accepted")
	}
	if err := receiveNativeFile(bytes.NewReader([]byte("wrongdata")), q, &bad); err == nil {
		t.Fatal("corrupt body accepted")
	}
	bad.Size = guestarchive.MaxArtifactFileBytes + 1
	if err := receiveNativeFile(bytes.NewReader(nil), q, &bad); err == nil {
		t.Fatal("oversized receipt accepted")
	}
	if err := receiveNativeFile(bytes.NewReader(data), q, &file); err != nil || !bytes.Equal(file.Content, data) {
		t.Fatal("valid binary reply rejected")
	}
}

func TestNativeArtifactRangeReceipt(t *testing.T) {
	version := guestarchive.FileDigest([]byte("version"))
	q := guestarchive.ArtifactRangeRequest{Path: "large.bin"}
	stat := guestarchive.ArtifactRangeReceipt{Path: "large.bin", Size: guestarchive.MaxSandboxArtifactBytes, Version: version}
	if err := validateArtifactReceipt(q, stat); err != nil {
		t.Fatal("valid stat receipt rejected", err)
	}
	badStat := stat
	badStat.Length = 1
	if err := validateArtifactReceipt(q, badStat); err == nil {
		t.Fatal("stat receipt with body accepted")
	}
	rangeQ := guestarchive.ArtifactRangeRequest{Path: "large.bin", Offset: guestarchive.MaxSandboxArtifactBytes - 10, Limit: guestarchive.ArtifactRangeChunk, Version: version}
	rangeReceipt := guestarchive.ArtifactRangeReceipt{Path: "large.bin", Size: guestarchive.MaxSandboxArtifactBytes, Version: version,
		Offset: rangeQ.Offset, Length: 10}
	if err := validateArtifactReceipt(rangeQ, rangeReceipt); err != nil {
		t.Fatal("valid tail range rejected", err)
	}
	bad := rangeReceipt
	bad.Version = guestarchive.FileDigest([]byte("changed"))
	if err := validateArtifactReceipt(rangeQ, bad); err == nil {
		t.Fatal("changed file version accepted")
	}
	bad = rangeReceipt
	bad.Length = 11
	if err := validateArtifactReceipt(rangeQ, bad); err == nil {
		t.Fatal("oversized range receipt accepted")
	}
	bad = rangeReceipt
	bad.Size = guestarchive.MaxSandboxArtifactBytes + 1
	if err := validateArtifactReceipt(q, guestarchive.ArtifactRangeReceipt{Path: "large.bin", Size: bad.Size, Version: version}); err == nil {
		t.Fatal("over-limit artifact size accepted")
	}
}
