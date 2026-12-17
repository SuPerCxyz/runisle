package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestRemoteFetchAuthorizationAndLimits(t *testing.T) {
	for _, alg := range []string{"sha1", "sha256"} {
		t.Run(alg, func(t *testing.T) {
			tip := strings.Repeat("a", gitObjectLength(alg)*2)
			header := gitPacket("# service=git-upload-pack\n") + "0000"
			line := gitPacket(tip + " refs/heads/main\x00object-format=" + alg + "\n")
			msg := []byte(header + line + "0000")
			if got, err := advertisedFetchHead(msg, "refs/heads/main", alg); err != nil || got != tip {
				t.Fatal("valid tip rejected", err)
			}
			other := "sha1"
			if alg == other {
				other = "sha256"
			}
			if _, err := advertisedFetchHead(msg, "refs/heads/main", other); err == nil {
				t.Fatal("wrong object format")
			}
			if _, err := advertisedFetchHead(msg, "refs/heads/dev", alg); err == nil {
				t.Fatal("unadvertised branch")
			}
			if _, err := advertisedFetchHead([]byte(header+line+line+"0000"), "refs/heads/main", alg); err == nil {
				t.Fatal("duplicate branch")
			}
		})
	}
	for _, s := range []string{"../outside", "file:///repo", "refs/tags/main", "main.lock", "dev:refs/heads/private", "-x@{0}"} {
		if normalizeFetchRef(s) != "" {
			t.Fatal("accepted unsupported branch")
		}
	}
	b := newFetchBudget()
	blob := testGitObject{kind: 3, data: []byte("single object")}
	raw := gitTestPack(t, blob)
	meta := GitArchiveManifest{ObjectFormat: "sha256", BranchRef: "refs/heads/main", Index: []GitIndexEntry{{Path: "file", Mode: "100644", OID: gitTestOID("blob", blob.data)}}, Files: []File{{Size: int64(len(blob.data))}}}
	b.files = int64(len(blob.data))
	b.expanded = b.files
	b.entries = 2
	if err := b.verifyCached(t.Context(), bytes.NewReader(raw), meta); err != nil || b.expanded != 0 || b.files != 0 || b.entries != 0 {
		t.Fatal("aggregate accounting", err)
	}
	for _, b := range []fetchBudget{{files: 1, expanded: 100, entries: 100}, {files: 100, expanded: 1, entries: 100}, {files: 100, expanded: 100, entries: 1}} {
		if !errors.Is(b.verifyCached(t.Context(), bytes.NewReader(raw), meta), errInvalidGitArchive) {
			t.Fatal("cached object bypassed aggregate limit")
		}
	}
	b = newFetchBudget()
	b.expanded = 1
	if !errors.Is(receiveFetchPack(t.Context(), &gitRepack{width: 32}, bytes.NewReader(raw), b, "", remoteReadRequest{}), errInvalidGitArchive) {
		t.Fatal("accepted compressed overflow")
	}
	var discard bytes.Buffer
	wire := &archiveWriter{destination: &discard, limit: 4}
	if _, err := wire.Write(make([]byte, 5)); err == nil || !wire.exceeded || discard.Len() != 0 {
		t.Fatal("accepted wire overflow")
	}
}

func TestRemoteFetchDelta(t *testing.T) {
	base := []byte("abcdef")
	good := []byte{6, 4, 0x91, 1, 3, 1, 'x'}
	if data, err := applyFetchDelta(base, good, 4); err != nil || string(data) != "bcdx" {
		t.Fatal("valid copy plus insert")
	}
	for _, v := range [][]byte{nil, {6, 4, 0}, {6, 4, 4, 'a'}, {6, 4, 0x91, 5, 4}, {6, 4, 0x80}, {6, 4, 0x91, 1}, {5, 1, 1, 'x'}, good} {
		if _, err := applyFetchDelta(base, v, 3); err == nil {
			t.Fatal("accepted oversized or invalid delta")
		}
	}
	for _, v := range [][]byte{{6, 4, 0}, {6, 4, 4, 'a'}, {6, 4, 0x91, 5, 4}, {6, 4, 0x80}, {6, 4, 0x91, 1}, {5, 1, 1, 'x'}} {
		if _, err := applyFetchDelta(base, v, 4); err == nil {
			t.Fatal("accepted invalid delta")
		}
	}
}

func TestRemoteFetchProductionGuard(t *testing.T) {
	// Production transport always rejects loopback. This test intentionally
	// leaves the local mock HTTP client out of the production helper path.
	binary := os.Getenv("RUNISLE_TEST_BINARY")
	if os.Geteuid() == 0 || binary == "" {
		t.Skip("non-root built helper required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req := remoteReadRequest{Remote: "https://127.0.0.1:1/read.git", Username: "reader", Token: NewID("ephemeral"), Ref: "refs/heads/main", Format: "sha256", Expires: time.Now().Add(time.Minute)}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "repository-fetch-internal")
	cmd.Dir = "/"
	cmd.Env = []string{}
	cmd.Stdin = bytes.NewReader(raw)
	if out, err := cmd.Output(); err == nil || ctx.Err() != nil || len(out) != 0 || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 {
		t.Fatal("production request did not fail closed")
	}
}
