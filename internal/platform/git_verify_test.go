package platform

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"testing"
)

type testGitObject struct {
	kind byte
	data []byte
}

func gitTestOID(kind string, data []byte) string {
	digest := sha256.New()
	fmt.Fprintf(digest, "%s %d\x00", kind, len(data))
	digest.Write(data)
	return hex.EncodeToString(digest.Sum(nil))
}

func gitTestPack(t *testing.T, objects ...testGitObject) []byte {
	t.Helper()
	var data bytes.Buffer
	data.WriteString("PACK")
	if err := binary.Write(&data, binary.BigEndian, uint32(2)); err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(&data, binary.BigEndian, uint32(len(objects))); err != nil {
		t.Fatal(err)
	}
	for _, object := range objects {
		size := len(object.data)
		header := (object.kind << 4) | byte(size&15)
		for size >>= 4; size > 0; size >>= 7 {
			data.WriteByte(header | 128)
			header = byte(size & 127)
		}
		data.WriteByte(header)
		writer := zlib.NewWriter(&data)
		if _, err := writer.Write(object.data); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
	}
	digest := sha256.Sum256(data.Bytes())
	data.Write(digest[:])
	return data.Bytes()
}

func TestGitPackVerifierRejectsInvalidGraph(t *testing.T) {
	blob := testGitObject{kind: 3, data: []byte("staged bytes")}
	oid := gitTestOID("blob", blob.data)
	meta := GitArchiveManifest{ObjectFormat: "sha256", BranchRef: "refs/heads/new",
		Index: []GitIndexEntry{{Path: "file", Mode: "100644", OID: oid}}}
	ok := gitTestPack(t, blob)
	if err := verifyGitPack(context.Background(), bytes.NewReader(ok), meta); err != nil {
		t.Fatal(err)
	}
	other := testGitObject{kind: 3, data: []byte("other bytes")}
	badChecksum := bytes.Clone(ok)
	badChecksum[len(badChecksum)-1] ^= 1
	delta := blob
	delta.kind = 6
	tree := testGitObject{kind: 2, data: nil}
	treeOID := gitTestOID("tree", tree.data)
	secretRef, err := hex.DecodeString(oid)
	if err != nil {
		t.Fatal(err)
	}
	secretTree := testGitObject{kind: 2, data: append([]byte("100644 .env\x00"), secretRef...)}
	secretCommit := testGitObject{kind: 1, data: []byte("tree " + gitTestOID("tree", secretTree.data) +
		"\nauthor Fixture <a@example.invalid> 1700000000 +0000\ncommitter Fixture <a@example.invalid> 1700000000 +0000\n\nfixture\n")}
	for _, test := range []struct {
		name     string
		pack     []byte
		indexOID string
		head     string
	}{
		{"missing_index_blob", gitTestPack(t, other), oid, ""},
		{"unrelated_blob", gitTestPack(t, blob, other), oid, ""},
		{"wrong_index_object_type", gitTestPack(t, tree), treeOID, ""},
		{"forbidden_delta", gitTestPack(t, delta), oid, ""},
		{"corrupted_checksum", badChecksum, oid, ""},
		{"trailing_bytes", append(bytes.Clone(ok), 0), oid, ""},
		{"forbidden_history_path", gitTestPack(t, blob, secretTree, secretCommit), oid, gitTestOID("commit", secretCommit.data)},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := meta
			input.Index = []GitIndexEntry{{Path: "file", Mode: "100644", OID: test.indexOID}}
			input.HeadOID = test.head
			if err := verifyGitPack(t.Context(), bytes.NewReader(test.pack), input); err == nil {
				t.Fatal("invalid pack passed")
			}
		})
	}
}

func TestGitPackBoundariesPreserveObjectBytes(t *testing.T) {
	first := testGitObject{kind: 3, data: []byte("before")}
	second := testGitObject{kind: 3, data: []byte("after")}
	pack := gitTestPack(t, first, second)
	digest := sha256.Sum256(pack)
	meta := GitArchiveManifest{ObjectFormat: "sha256", BranchRef: "refs/heads/main",
		Files: []File{}, PackDigest: hex.EncodeToString(digest[:]), PackSize: int64(len(pack)), Index: []GitIndexEntry{
			{Path: "a", Mode: "100644", OID: gitTestOID("blob", first.data)},
			{Path: "b", Mode: "100644", OID: gitTestOID("blob", second.data)},
		}}
	ends, err := GitPackBoundaries(t.Context(), bytes.NewReader(pack), meta)
	if err != nil || len(ends) != 4 || ends[0] != gitPackHeaderBytes || ends[2] != int64(len(pack)-sha256.Size) || ends[3] != int64(len(pack)) {
		t.Fatalf("incorrect Git pack boundaries: %v %v", ends, err)
	}
	for i, object := range []testGitObject{first, second} {
		standalone := gitTestPack(t, object)
		if !bytes.Equal(pack[ends[i]:ends[i+1]], standalone[gitPackHeaderBytes:len(standalone)-sha256.Size]) {
			t.Fatalf("object %d boundaries do not match its packed representation", i)
		}
	}
	meta.PackSize--
	if _, err := GitPackBoundaries(t.Context(), bytes.NewReader(pack), meta); err == nil {
		t.Fatal("a pack with an incorrect advertised length was accepted")
	}
}
