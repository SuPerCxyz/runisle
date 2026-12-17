package platform_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"runisle/internal/platform"
)

func TestPostgresObjectPeerHTTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f, importSource := remoteImportActor(t, ctx)
	peer, fail := platform.ObjectPeer(t, ctx, f.Service)
	a := pushConsoleServer(t, f.RepositoryPushFixture)
	b := pushConsoleServer(t, &platform.RepositoryPushFixture{Service: peer})
	_, other, err := peer.Bootstrap(ctx, platform.NewID("other"), "Another tenant", "Owner")
	if err != nil {
		t.Fatal(err)
	}

	call := func(api *httptest.Server, token, method, path string, version int, body any, want int) (fetchArgs, []byte) {
		t.Helper()
		payload, raw := body.([]byte)
		if !raw && body != nil {
			var err error
			payload, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, api.URL+"/api/v1"+path, bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if !raw && body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if method == "POST" || method == "PATCH" {
			req.Header.Set("Idempotency-Key", platform.NewID("request"))
		}
		if version != 0 {
			req.Header.Set("If-Match", strconv.Quote(strconv.Itoa(version)))
		}
		resp, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		var result fetchArgs
		_ = json.Unmarshal(data, &result)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s %s want %d got %d, code %v", method, path, want, resp.StatusCode, result["code"])
		}
		return result, data
	}
	auth := func(api *httptest.Server, method, path string, version int, body any, want int) fetchArgs {
		t.Helper()
		result, _ := call(api, f.Token, method, path, version, body, want)
		return result
	}

	const original = "authorized Git source\n"
	f.AddSHA1Commit(t, ctx, original)
	op := importSource("http", "initial", nil, 201)
	published := op["result_source_import"].(fetchArgs)
	revision := published["project_revision_manifest_id"].(string)
	f.CheckRemoteImport(t, ctx, revision, original)
	reads := f.Reads.Load()
	// This service has no credential sources or remote Git client configured.
	worker := auth(b, "POST", "/workspaces", 0, fetchArgs{"project_id": f.Input.Project, "base_revision": revision, "name": "Portable"}, 201)
	ws := "/workspaces/" + worker["workspace_id"].(string)

	data := []byte("uncommitted workspace bytes\n")
	hash := sha256.Sum256(data)
	ref := platform.ObjectRef{SHA256: hex.EncodeToString(hash[:]), Size: int64(len(data))}
	plan := auth(a, "POST", "/uploads", 0, fetchArgs{"project_id": f.Input.Project, "chunks": []platform.ObjectRef{ref}}, 201)
	upload := "/uploads/" + plan["upload_id"].(string)
	auth(b, "PUT", upload+"/chunks/0", 0, data[:4], 400)
	if auth(a, "GET", upload, 0, nil, 200)["required_upload_bytes"] != float64(len(data)) {
		t.Fatal("truncated upload visible")
	}
	auth(b, "PUT", upload+"/chunks/0", 0, data, 204)
	if auth(a, "GET", upload, 0, nil, 200)["required_upload_bytes"] != float64(0) {
		t.Fatal("peer required redundant upload")
	}
	call(a, other, "GET", upload, 0, nil, 404)
	lease := auth(a, "POST", ws+"/lease", 0, fetchArgs{"ttl_seconds": 60}, 200)
	fence := platform.WriteFence{LeaseID: lease["lease_id"].(string), Epoch: int64(lease["fencing_epoch"].(float64))}
	changes := []platform.FileChange{{Path: "note.txt", File: &platform.File{Size: ref.Size, SHA256: ref.SHA256, Mode: 0644}}}
	changed := auth(b, "PATCH", ws+"/files", 0, fetchArgs{"lease_id": fence.LeaseID, "fencing_epoch": fence.Epoch, "expected_generation": 0, "changes": changes}, 200)
	version := int(changed["version"].(float64))
	auth(a, "POST", ws+"/checkpoints", version, fetchArgs{"target_durability": "replicated", "writer": fence}, 422)
	cp := auth(a, "POST", ws+"/checkpoints", version, fetchArgs{"target_durability": "host_local", "writer": fence}, 201)
	id := cp["checkpoint_id"].(string)
	check := ws + "/storage?checkpoint_id=" + id
	call(b, other, "GET", check, 0, nil, 404)
	preview := auth(a, "GET", check, 0, nil, 200)
	if cp["durability"] != "saved_local" || preview["durability_scope"] != "host_local" || preview["recovery_state"] != "verified" {
		t.Fatal("invalid local proof")
	}
	for _, failure := range []struct{ fault, want string }{{"truncated", "damaged"}, {"extended", "damaged"}, {"bitrot", "damaged"}, {"readClose", "unavailable"}, {"open", "unavailable"}, {"", "verified"}} {
		fail(failure.fault)
		proof := auth(b, "GET", check, 0, nil, 200)
		if proof["storage_ref"] != preview["storage_ref"] || proof["recovery_state"] != failure.want || (proof["verified_bytes"] != nil) != (failure.want == "verified") {
			t.Fatal("proof failure", failure.fault, proof["recovery_state"])
		}
	}
	restored := auth(b, "POST", ws+"/restore", int(cp["workspace_version"].(float64)), fetchArgs{"checkpoint_id": id, "mode": "new_workspace"}, 200)
	copyID := restored["resource_id"].(string)
	if copyID == worker["workspace_id"] {
		t.Fatal("workspace was reused")
	}
	copyPath := "/workspaces/" + copyID
	copyPoint := restored["result_checkpoint"].(fetchArgs)
	if copyPoint["durability"] != "saved_local" {
		t.Fatal("unexpected durability")
	}
	copyCheckpoint := copyPoint["checkpoint_id"]
	_, archive := call(a, f.Token, "POST", copyPath+"/exports", 0, fetchArgs{"format": "tar", "checkpoint_id": copyCheckpoint}, 200)
	files := map[string][]byte{}
	stream := tar.NewReader(bytes.NewReader(archive))
	for {
		h, err := stream.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		files[h.Name], err = io.ReadAll(stream)
		if err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(files["note.txt"], data) || string(files["README"]) != original {
		t.Fatal("restored worktree bytes differ")
	}
	bundle := auth(b, "POST", copyPath+"/exports", 0, fetchArgs{"format": "git_bundle", "repository_id": f.Input.Repository, "checkpoint_id": copyCheckpoint}, 200)
	path := copyPath + "/exports/" + bundle["artifact_id"].(string)
	call(a, other, "GET", path, 0, nil, 404)
	_, git := call(a, f.Token, "GET", path, 0, nil, 200)
	sha := sha256.Sum256(git)
	if !bytes.Contains(git, []byte(f.Heads[0])) || !bytes.Contains(git, []byte("PACK")) || bundle["sha256"] != hex.EncodeToString(sha[:]) || reads != f.Reads.Load() {
		t.Fatal("offline bundle invalid or upstream contacted")
	}
	t.Logf("two independent API services, 0 B re-upload, recovered %d file(s), git bundle %d B, local scope", len(files), len(git))
}
