package platform

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"runisle/internal/guestarchive"
)

func TestCheckpointRejectsUnexpectedOrIncompleteGitArchive(t *testing.T) {
	repositories := []GitRepositoryRevision{{
		RevisionItem: RevisionItem{RepositoryID: "repo", RevisionID: "rev", MountPath: "src", SourceType: "git"},
		Archive:      GitArchiveManifest{ObjectFormat: "sha256"},
	}}
	pack, digest := emptyCheckpointGitPack()
	meta := GitArchiveManifest{ObjectFormat: "sha256", BranchRef: "refs/heads/initial",
		Index: []GitIndexEntry{}, Files: []File{}, PackSize: int64(len(pack)), PackDigest: digest}
	for _, scenario := range []string{"valid", "unknown-mount", "duplicate-entry", "missing-pack", "wrong-format", "corrupt-pack", "extra-config"} {
		t.Run(scenario, func(t *testing.T) {
			var payload bytes.Buffer
			writer := tar.NewWriter(&payload)
			mount := "src"
			if scenario == "unknown-mount" {
				mount = "elsewhere"
			}
			move := meta
			if scenario == "wrong-format" {
				move.ObjectFormat = "sha1"
			}
			document, err := json.Marshal(move)
			if err != nil {
				t.Fatal(err)
			}
			stage := func(filename string, body []byte) {
				t.Helper()
				if err := writer.WriteHeader(&tar.Header{Name: guestarchive.GitCheckpointPath(mount, filename),
					Mode: 0600, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Write(body); err != nil {
					t.Fatal(err)
				}
			}
			stage(guestarchive.GitCheckpointManifest, document)
			if scenario == "duplicate-entry" {
				stage(guestarchive.GitCheckpointManifest, document)
			}
			if scenario != "missing-pack" {
				archive := bytes.Clone(pack)
				if scenario == "corrupt-pack" {
					archive[len(archive)-1] ^= 1
				}
				stage(guestarchive.GitCheckpointPack, archive)
			}
			if scenario == "extra-config" {
				stage("config", []byte("[core]\nfilemode=true\n"))
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			parsed, err := readCheckpointCapture(t.Context(), bytes.NewReader(payload.Bytes()), int64(payload.Len()), repositories)
			if scenario != "valid" {
				if !errors.Is(err, guestarchive.ErrInvalid) {
					t.Fatalf("invalid Git archive was accepted: %v", err)
				}
				return
			}
			if err != nil || len(parsed.git) != 1 || parsed.git[0].RepositoryID != "repo" || parsed.git[0].SourceRevision != "rev" ||
				parsed.git[0].Pack.SHA256 != digest || len(parsed.files) != 0 {
				t.Fatalf("verified pack did not bind to the fixed repository: %v %+v", err, parsed.git)
			}
		})
	}
}

func emptyCheckpointGitPack() ([]byte, string) {
	header := []byte{'P', 'A', 'C', 'K', 0, 0, 0, 2, 0, 0, 0, 0}
	checksum := sha256.Sum256(header)
	pack := append(header, checksum[:]...)
	return pack, fmt.Sprintf("%x", sha256.Sum256(pack))
}
