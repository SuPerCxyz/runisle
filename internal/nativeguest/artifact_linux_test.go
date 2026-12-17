package nativeguest

import (
	"bytes"
	"os"
	"testing"

	"runisle/internal/guestarchive"
)

func TestAgentArtifactRange(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	data := bytes.Repeat([]byte("artifact-range-"), 1024)
	if err := root.WriteFile("result.bin", data, 0600); err != nil {
		t.Fatal(err)
	}
	a := &agent{root: root, ready: Ready{Incarnation: "guest", ProtectedFiles: true, LargeArtifacts: true}}
	statReq := Request{Action: "artifact_range", Incarnation: "guest", Artifact: &guestarchive.ArtifactRangeRequest{Path: "result.bin"}}
	response, body := a.artifactRange(statReq)
	if response.Error != "" || response.Artifact == nil || len(body) != 0 ||
		response.Artifact.Path != "result.bin" || response.Artifact.Size != int64(len(data)) ||
		!guestarchive.ValidDigest(response.Artifact.Version) || response.Artifact.Length != 0 {
		t.Fatalf("stat response %+v body=%d err=%q", response.Artifact, len(body), response.Error)
	}
	version := response.Artifact.Version
	rangeReq := Request{Action: "artifact_range", Incarnation: "guest",
		Artifact: &guestarchive.ArtifactRangeRequest{Path: "result.bin", Offset: 1024, Limit: 4096, Version: version}}
	response, body = a.artifactRange(rangeReq)
	if response.Error != "" || response.Artifact == nil || response.Artifact.Offset != 1024 ||
		response.Artifact.Length != 4096 || !bytes.Equal(body, data[1024:5120]) {
		t.Fatalf("range response %+v body=%d err=%q", response.Artifact, len(body), response.Error)
	}
	if err := root.WriteFile("result.bin", append(bytes.Clone(data), 0), 0600); err != nil {
		t.Fatal(err)
	}
	response, _ = a.artifactRange(rangeReq)
	if response.Error != "SYNC_CONFLICT" {
		t.Fatalf("stale version error = %q", response.Error)
	}
	a.running = true
	response, _ = a.artifactRange(statReq)
	if response.Error != "GUEST_BUSY" {
		t.Fatalf("busy error = %q", response.Error)
	}
	a.running = false
	response, _ = a.artifactRange(Request{Action: "artifact_range", Incarnation: "other", Artifact: &guestarchive.ArtifactRangeRequest{Path: "result.bin"}})
	if response.Error != "SYNC_CONFLICT" {
		t.Fatalf("incarnation error = %q", response.Error)
	}
	response, _ = a.artifactRange(Request{Action: "artifact_range", Incarnation: "guest", Artifact: &guestarchive.ArtifactRangeRequest{Path: "missing"}})
	if response.Error != "PROVIDER_NOT_FOUND" {
		t.Fatalf("missing error = %q", response.Error)
	}
	response, _ = a.artifactRange(Request{Action: "artifact_range", Incarnation: "guest", Artifact: &guestarchive.ArtifactRangeRequest{Path: "../bad"}})
	if response.Error != "INVALID_ARGUMENT" {
		t.Fatalf("invalid error = %q", response.Error)
	}
	a.ready.LargeArtifacts = true
	if !a.dispatch(Request{Action: "ready", Tag: ArtifactRangeV1}).Ready.LargeArtifacts {
		t.Fatal("large artifact capability not advertised to tagged probe")
	}
	if a.dispatch(Request{Action: "ready"}).Ready.LargeArtifacts {
		t.Fatal("large artifact capability leaked to older Host probe")
	}
}
