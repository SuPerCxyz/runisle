package platform

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"runisle/internal/guestarchive"
)

func TestArtifactQuotaAndJSON(t *testing.T) {
	const gib = int64(1) << 30
	if MaxSandboxArtifactBytes != 10*gib || DefaultArtifactQuotaBytes != 10*gib || MaxArtifactQuotaBytes != 10240*gib {
		t.Fatal("artifact size or quota constants changed")
	}
	if !validArtifactQuota(0) || !validArtifactQuota(MaxArtifactQuotaBytes) || validArtifactQuota(-1) || validArtifactQuota(MaxArtifactQuotaBytes+1) {
		t.Fatal("artifact quota validation is wrong")
	}
	for _, ok := range []struct{ quota, used, reserved, size int64 }{
		{10 * gib, 0, 0, 10 * gib},
		{10 * gib, 5 * gib, 0, 5 * gib},
		{10 * gib, 5 * gib, 5 * gib, 0},
	} {
		if err := checkArtifactQuota(ok.quota, ok.used, ok.reserved, ok.size); err != nil {
			t.Fatalf("quota rejected valid reservation %+v: %v", ok, err)
		}
	}
	for _, bad := range []struct{ quota, used, reserved, size int64 }{
		{10 * gib, 5 * gib, 0, 5*gib + 1},
		{10 * gib, 10 * gib, 1, 0},
		{10 * gib, 5 * gib, 5 * gib, 1},
	} {
		err := checkArtifactQuota(bad.quota, bad.used, bad.reserved, bad.size)
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "ARTIFACT_QUOTA_EXCEEDED" || problem.Status != 429 {
			t.Fatalf("quota failure %+v = %v", bad, err)
		}
	}
	for _, size := range []int64{-1, MaxSandboxArtifactBytes + 1} {
		if err := checkArtifactQuota(10*gib, 0, 0, size); err == nil {
			t.Fatalf("invalid artifact size %d accepted", size)
		}
	}
	raw, err := json.Marshal(SandboxArtifact{ID: NewID("guest-export"), Expires: nil})
	if err != nil || !strings.Contains(string(raw), `"expires_at":null`) {
		t.Fatalf("permanent artifact JSON: %s %v", raw, err)
	}
}

func artifactDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestArtifactManifestAndVerifier(t *testing.T) {
	if manifest, err := parseArtifactManifest(10, nil, nil); err != nil || manifest != nil {
		t.Fatalf("legacy manifest rejected: %+v %v", manifest, err)
	}
	for _, bad := range []struct {
		size      int64
		chunkSize *int64
		raw       []byte
	}{
		{10, nil, []byte("[]")},
		{10, new(int64), []byte("[]")},
		{10, ptrInt64(4), []byte("{}")},
		{10, ptrInt64(4), mustJSON(t, []string{artifactDigest([]byte("a"))})},
		{10, ptrInt64(4), mustJSON(t, []string{"bad"})},
		{10, ptrInt64(ArtifactStorageChunkSize + 1), mustJSON(t, []string{artifactDigest([]byte("a"))})},
	} {
		if _, err := parseArtifactManifest(bad.size, bad.chunkSize, bad.raw); err == nil {
			t.Fatalf("invalid manifest accepted: %+v", bad)
		}
	}
	data := []byte("abcdefghij")
	chunkSize := int64(4)
	digests := []string{artifactDigest(data[0:4]), artifactDigest(data[4:8]), artifactDigest(data[8:10])}
	manifest, err := parseArtifactManifest(int64(len(data)), &chunkSize, mustJSON(t, digests))
	if err != nil {
		t.Fatal(err)
	}
	verifier := newArtifactVerifyingReader(bytes.NewReader(data), int64(len(data)), artifactDigest(data), manifest)
	var got bytes.Buffer
	buf := make([]byte, 3)
	for {
		n, err := verifier.Read(buf)
		got.Write(buf[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(got.Bytes(), data) || !verifier.verified || !verifier.done {
		t.Fatal("valid chunked artifact not verified")
	}
	for name, test := range map[string]struct {
		body   []byte
		size   int64
		digest string
	}{
		"corrupt":    {append([]byte("X"), data[1:]...), int64(len(data)), artifactDigest(data)},
		"truncated":  {data[:9], int64(len(data)), artifactDigest(data)},
		"wrong SHA":  {data, int64(len(data)), artifactDigest([]byte("other"))},
		"chunk hash": {[]byte("abcdXfghij"), int64(len(data)), artifactDigest([]byte("abcdXfghij"))},
	} {
		t.Run(name, func(t *testing.T) {
			v := newArtifactVerifyingReader(bytes.NewReader(test.body), test.size, test.digest, manifest)
			if _, err := io.ReadAll(v); err == nil || v.verified {
				t.Fatal("corrupt artifact accepted")
			}
		})
	}
	legacy := newArtifactVerifyingReader(bytes.NewReader(data), int64(len(data)), artifactDigest(data), nil)
	if _, err := io.ReadAll(legacy); err != nil || !legacy.verified {
		t.Fatal("legacy whole digest verification failed", err)
	}
}

func ptrInt64(value int64) *int64 { return &value }

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestArtifactObjectStreamingAndRange(t *testing.T) {
	ctx := t.Context()
	const tenant = "tenant-artifact"
	data := bytes.Repeat([]byte{0, 1, 2, 0xff, 'a', 'b'}, ((guestarchive.MaxArtifactFileBytes+8192)/6)+1)
	if int64(len(data)) <= int64(guestarchive.MaxArtifactFileBytes)+4096 {
		t.Fatal("fixture must exceed the legacy 8 MiB object limit")
	}
	sum := artifactDigest(data)
	root := filepath.Join(t.TempDir(), "objects")
	store, err := openLocalObjects(root)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	access := newObjectAccess(store, store.archiveScratch)
	name := NewID("guest-export")
	writer, err := access.createArtifact(ctx, tenant, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := access.verifyArtifact(ctx, tenant, name, int64(len(data))); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, tenant, name))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("artifact object mode: %v %v", info, err)
	}
	if _, err := access.openArtifactRange(ctx, tenant, name, int64(len(data)), 0, 0); err != nil {
		t.Fatal("full artifact open failed", err)
	}
	start := int64(guestarchive.MaxArtifactFileBytes - 123)
	reader, err := access.openArtifactRange(ctx, tenant, name, int64(len(data)), start, 4096)
	if err != nil {
		t.Fatal(err)
	}
	part, err := io.ReadAll(reader)
	closeErr := reader.Close()
	if err != nil || closeErr != nil || !bytes.Equal(part, data[start:start+4096]) {
		t.Fatalf("range read failed: %v %v", err, closeErr)
	}
	if _, err := access.openArtifactRange(ctx, tenant, name, int64(len(data)), int64(len(data)), 1); err == nil {
		t.Fatal("out-of-bounds artifact range accepted")
	}
	if _, err := access.openArtifactRange(ctx, tenant, name, MaxSandboxArtifactBytes+1, 0, 0); err == nil {
		t.Fatal("over-limit artifact range accepted")
	}
	if (ObjectRef{SHA256: sum, Size: int64(len(data))}).valid() {
		t.Fatal("generic content object limit was relaxed")
	}
	if err := access.read(ctx, objectKey{tenant, name}, ObjectRef{SHA256: sum, Size: int64(len(data))}, io.Discard); !errors.Is(err, errObjectUnavailable) {
		t.Fatalf("generic object read accepted a large artifact: %v", err)
	}

	// The test memory backend must implement the same streaming/range contract.
	shared := &memoryObjects{}
	memory := newObjectAccess(shared.client(), nil)
	memoryName := NewID("guest-export")
	writer, err = memory.createArtifact(ctx, tenant, memoryName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := memory.verifyArtifact(ctx, tenant, memoryName, int64(len(data))); err != nil {
		t.Fatal(err)
	}
	reader, err = memory.openArtifactRange(ctx, tenant, memoryName, int64(len(data)), start, 4096)
	if err != nil {
		t.Fatal(err)
	}
	part, err = io.ReadAll(reader)
	closeErr = reader.Close()
	if err != nil || closeErr != nil || !bytes.Equal(part, data[start:start+4096]) {
		t.Fatalf("memory range read failed: %v %v", err, closeErr)
	}
	if err := memory.remove(ctx, tenant, memoryName); err != nil {
		t.Fatal(err)
	}
	if err := memory.verifyArtifact(ctx, tenant, memoryName, int64(len(data))); !errors.Is(err, errObjectUnavailable) {
		t.Fatalf("removed artifact still visible: %v", err)
	}
	if err := access.remove(ctx, tenant, name); err != nil {
		t.Fatal(err)
	}
	if err := access.verifyArtifact(ctx, tenant, name, int64(len(data))); !errors.Is(err, errObjectUnavailable) {
		t.Fatalf("removed local artifact still visible: %v", err)
	}
}
