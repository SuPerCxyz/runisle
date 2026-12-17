//go:build linux

package syncproof_test

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"runisle/internal/connector"
	"runisle/internal/platform"
)

const gitFile = "二进制.bin"
const dirtyV1 = "\x00dirty-v1"
const dirtyV2 = "\x00new-dirty-v2"

func (h *harness) git(root string, args ...string) string {
	h.Helper()
	cmd := exec.CommandContext(h.ctx, "/usr/bin/git", append([]string{"-C", root, "-c", "core.hooksPath=/dev/null", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false"}, args...)...)
	cmd.Env = []string{"HOME=" + root, "GIT_AUTHOR_DATE=2025-03-01T00:00:00Z", "GIT_COMMITTER_DATE=2025-03-01T00:00:00Z", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "PATH=/usr/bin:/bin", "GIT_ALLOW_PROTOCOL=file"}
	b, err := cmd.Output()
	if err != nil {
		h.Fatalf("fixture git %s failed", args[0])
	}
	return string(b)
}

func (h *harness) write(root, name, data string) {
	h.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
		h.Fatal(err)
	}
}

func (h *harness) fixture() string {
	root := h.TempDir()
	h.git(root, "init", "--object-format=sha256", "--initial-branch=main", "--template=")
	h.write(root, "original", "preserve rename")
	h.write(root, "deleted", "deleted Git file")
	h.write(root, gitFile, "\x00head")
	h.git(root, "add", "--", ".")
	h.git(root, "commit", "-m", "synthetic base")
	h.write(root, "unpublished", "local tip")
	h.git(root, "add", "--", "unpublished")
	h.git(root, "commit", "-m", "unpublished offline change")
	h.git(root, "mv", "--", "original", "renamed")
	h.write(root, gitFile, "\x00staged")
	h.git(root, "add", "--", gitFile)
	h.write(root, gitFile, dirtyV1)
	h.write(root, "untracked", "local only")
	if err := os.Symlink(gitFile, filepath.Join(root, "link")); err != nil {
		h.Fatal(err)
	}
	return root
}

func (h *harness) archive(root string) string {
	h.Helper()
	dest := filepath.Join(h.TempDir(), "archive")
	if err := connector.ArchiveGit(h.ctx, root, dest, connector.Policy{}); err != nil {
		h.Fatal(err)
	}
	return dest
}

func (h *harness) restore(project, repository, revision, head, status, dirty string) {
	h.Helper()
	dest := filepath.Join(h.TempDir(), "restored")
	if err := h.client.RestorePublishedGit(h.ctx, project, revision, repository, dest, connector.Policy{}); err != nil {
		h.Fatal(err)
	}
	if h.git(dest, "rev-parse", "HEAD") != head || h.git(dest, "rev-list", "--count", "HEAD") != "2\n" || h.git(dest, "branch", "--show-current") != "main\n" || h.git(dest, "status", "--porcelain=v1", "-z") != status || h.git(dest, "show", ":"+gitFile) != "\x00staged" || h.git(dest, "show", ":renamed") != "preserve rename" || h.git(dest, "show", "HEAD:"+gitFile) != "\x00head" {
		h.Fatal("restored HEAD, branch, rename or index diverged")
	}
	for name, want := range map[string]string{gitFile: dirty, "untracked": "local only", "unpublished": "local tip"} {
		data, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || string(data) != want {
			h.Fatal("restored overlay differs")
		}
	}
	if target, err := os.Readlink(filepath.Join(dest, "link")); err != nil || target != gitFile {
		h.Fatal("restored link differs")
	}
}

func (h *harness) preview(project, repo string, stage connector.PreparedGitImport) row {
	h.Helper()
	return h.call("POST", project+"/repository-sync-plans", 0, row{"repository_id": repo, "source_manifest_id": stage.ID, "base_generation": stage.Version}, 200)
}

func TestMixedSourcesAndWorkspaceConflicts(t *testing.T) {
	h, other := setup(t)
	id := h.call("POST", "/projects", 0, row{"name": "Mixed source proof", "project_kind": "mixed"}, 201)["project_id"].(string)
	api := "/projects/" + id
	docs := connector.DirectorySync{Root: t.TempDir(), ProjectID: id, MountPath: "docs"}
	h.write(docs.Root, "same", "original text")
	h.write(docs.Root, "old", "old doc")
	version, err := h.client.SyncDirectory(h.ctx, docs)
	if err != nil || version.UploadedBytes != int64(len("original textold doc")) {
		t.Fatalf("initial directory publish: %v", err)
	}
	docs.SourceID = version.SourceID

	root := h.fixture()
	head, status := h.git(root, "rev-parse", "HEAD"), h.git(root, "status", "--porcelain=v1", "-z")
	input := connector.GitUpload{ProjectID: id, ConnectorID: "synthetic", RepositoryRef: "repo", ArchiveDir: h.archive(root), BaseRevision: version.ID, MountPath: "code"}
	first, err := h.client.StageGitArchive(h.ctx, input)
	if err != nil || first.UploadedBytes <= 0 {
		t.Fatalf("initial Git stage: %v", err)
	}
	imported, err := h.client.ImportGitArchive(h.ctx, first)
	if err != nil || imported.SourceImport == nil {
		t.Fatalf("import: %v", err)
	}
	repo, base := imported.SourceImport.SourceID, imported.SourceImport.RevisionID
	if repo == docs.SourceID || base == version.ID || len(h.get(api + "/revisions/" + base)["items"].([]any)) != 2 {
		t.Fatal("incomplete mixed revision")
	}
	docs.BaseRevisionID = base
	same, err := h.client.SyncDirectory(h.ctx, docs)
	if err != nil || !same.Unchanged || same.ID != base || same.UploadedBytes != 0 {
		t.Fatalf("unchanged directory resent or republished: %v", err)
	}
	input.BaseRevision = base
	again, err := h.client.StageGitArchive(h.ctx, input)
	if err != nil || again.UploadedBytes != 0 {
		t.Fatalf("unchanged Git retransmission: %v", err)
	}

	h.write(root, gitFile, dirtyV2)
	if err := os.Remove(filepath.Join(root, "deleted")); err != nil {
		t.Fatal(err)
	}
	status2 := h.git(root, "status", "--porcelain=v1", "-z")
	input.ArchiveDir = h.archive(root)
	changed, err := h.client.StageGitArchive(h.ctx, input)
	if err != nil || changed.UploadedBytes != int64(len(dirtyV2)) {
		t.Fatalf("unexpected Git delta %d: %v", changed.UploadedBytes, err)
	}
	oldPlan := h.preview(api, repo, changed)
	if !slices.Equal(oldPlan["changed_files"].([]any), []any{gitFile}) || !slices.Equal(oldPlan["deleted_files"].([]any), []any{"deleted"}) || oldPlan["required_upload_bytes"] != float64(0) {
		t.Fatal("incorrect file preview")
	}
	oldPath := "/sync-plans/" + oldPlan["sync_plan_id"].(string)
	other.call("GET", oldPath, 0, nil, 404)
	other.call("POST", oldPath+"/apply", changed.Version, row{}, 404)
	overlap := input
	overlap.MountPath = "docs"
	conflictStage, err := h.client.StageGitArchive(h.ctx, overlap)
	if err != nil {
		t.Fatal(err)
	}
	collision := h.preview(api, repo, conflictStage)
	if !slices.Equal(collision["conflicts"].([]any), []any{"docs"}) {
		t.Fatal("missing mount conflict")
	}
	if e := h.call("POST", "/sync-plans/"+collision["sync_plan_id"].(string)+"/apply", conflictStage.Version, row{}, 409); e["code"] != "SYNC_CONFLICT" {
		t.Fatal("expected mount conflict")
	}

	if err := os.Remove(filepath.Join(docs.Root, "old")); err != nil {
		t.Fatal(err)
	}
	h.write(docs.Root, "new", "new doc")
	// A second local copy keeps its own edits while our revision advances.
	stale := docs
	stale.Root = h.TempDir()
	h.write(stale.Root, "same", "unpublished local")
	h.write(stale.Root, "old", "local delete conflict")
	update, err := h.client.SyncDirectory(h.ctx, docs)
	if err != nil || update.ID == base || update.UploadedBytes != int64(len("new doc")) || !slices.Equal(update.Tombstones, []string{"old"}) {
		t.Fatalf("directory delta: %v", err)
	}
	_, err = h.client.SyncDirectory(h.ctx, stale)
	var rejected *platform.Error
	if !errors.As(err, &rejected) || rejected.Code != "STALE_VERSION" {
		t.Fatal("stale local directory could silently replace current revision")
	}
	if content, err := os.ReadFile(filepath.Join(stale.Root, "old")); err != nil || string(content) != "local delete conflict" {
		t.Fatal("local edit was lost on stale base")
	}
	if e := h.call("POST", oldPath+"/apply", changed.Version, row{}, 409); e["code"] != "STALE_VERSION" {
		t.Fatal("accepted stale aggregate revision")
	}

	if h.get(api)["project_revision_manifest_id"] != update.ID {
		t.Fatal("a rejected plan advanced the baseline")
	}
	input.BaseRevision = update.ID
	fresh, err := h.client.StageGitArchive(h.ctx, input)
	if err != nil || fresh.UploadedBytes != 0 {
		t.Fatalf("restaging after conflict retransmitted data: %v", err)
	}
	plan := h.preview(api, repo, fresh)
	published := h.call("POST", "/sync-plans/"+plan["sync_plan_id"].(string)+"/apply", fresh.Version, row{}, 201)
	latest := published["result_source_import"].(row)["project_revision_manifest_id"].(string)
	if latest == update.ID || latest == base {
		t.Fatal("missing new mixed revision")
	}
	for source, deleted := range map[string]string{docs.SourceID: "old", repo: "deleted"} {
		route := api + "/revisions/" + latest + "/sources/" + source
		other.call("GET", route, 0, nil, 404)
		if !slices.Equal(h.get(route)["tombstones"].([]any), []any{deleted}) {
			t.Fatal("wrong source tombstone")
		}
	}
	var denied *connector.APIError
	forbidden := filepath.Join(t.TempDir(), "forbidden")
	if err := other.client.RestorePublishedGit(h.ctx, id, latest, repo, forbidden, connector.Policy{}); !errors.As(err, &denied) || denied.Status != 404 {
		t.Fatal("other tenant could access Git archive")
	}
	if _, err := os.Lstat(forbidden); !os.IsNotExist(err) {
		t.Fatal("failed Git download touched destination")
	}
	h.restore(id, repo, base, head, status, dirtyV1)
	h.restore(id, repo, latest, head, status2, dirtyV2)
	t.Logf("directory bytes initial=%d unchanged=%d delta=%d, Git bytes initial=%d unchanged=%d delta=%d replan=%d", version.UploadedBytes, same.UploadedBytes, update.UploadedBytes, first.UploadedBytes, again.UploadedBytes, changed.UploadedBytes, fresh.UploadedBytes)
	h.workspaceConflict(other, id, base, latest)
}

type saved struct{ id, path, checkpoint string }

func (h *harness) openAndSave(project, base, name, edit string) saved {
	h.Helper()
	ws := h.call("POST", "/workspaces", 0, row{"project_id": project, "base_revision": base, "name": name}, 201)
	id := ws["workspace_id"].(string)
	path := "/workspaces/" + id
	if edit != "" {
		data := []byte(edit)
		ref := platform.ObjectRef{SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Size: int64(len(data))}
		up := h.call("POST", "/uploads", 0, row{"project_id": project, "chunks": []platform.ObjectRef{ref}}, 201)
		upload := "/uploads/" + up["upload_id"].(string)
		if up["required_upload_bytes"] != float64(len(data)) {
			h.Fatal("wrong initial missing size")
		}
		wrong := bytes.Clone(data)
		wrong[0] ^= 1
		h.request("PUT", upload+"/chunks/0", 0, bytes.NewReader(wrong), 400).Body.Close()
		if h.get(upload)["required_upload_bytes"] != float64(len(data)) || h.get(path)["current_generation"] != float64(0) {
			h.Fatal("hash rejection activated changed bytes")
		}
		h.request("PUT", upload+"/chunks/0", 0, bytes.NewReader(data), 204).Body.Close()
		if h.get(upload)["required_upload_bytes"] != float64(0) {
			h.Fatal("correct bytes are still missing")
		}
		lease := h.call("POST", path+"/lease", 0, row{"ttl_seconds": 60}, 200)
		fence := row{"lease_id": lease["lease_id"], "fencing_epoch": lease["fencing_epoch"]}
		patch := maps.Clone(fence)
		patch["expected_generation"] = 0
		patch["changes"] = []platform.FileChange{{Path: "docs/same", File: &platform.File{Size: ref.Size, SHA256: ref.SHA256, Mode: 0600}}}
		h.call("PATCH", path+"/files", 0, patch, 200)
		ws = h.call("DELETE", path+"/lease", 0, fence, 200)
	}
	cp := h.call("POST", path+"/checkpoints", int(ws["version"].(float64)), row{"target_durability": "host_local"}, 201)
	if cp["durability"] != "saved_local" {
		h.Fatal("unexpected checkpoint level")
	}
	return saved{id, path, cp["checkpoint_id"].(string)}
}

func (h *harness) workspaceConflict(other *harness, project, old, base string) {
	h.Helper()
	prior := h.openAndSave(project, old, "old revision", "")
	fixed := h.openAndSave(project, base, "current baseline", "")
	left := h.openAndSave(project, base, "incoming", "incoming bytes")
	right := h.openAndSave(project, base, "local", "local bytes")
	plan := h.call("POST", right.path+"/merge-plans", 0, row{"source_workspace_id": left.id, "base_revision": base}, 200)
	if !slices.Equal(plan["conflicts"].([]any), []any{"docs/same"}) {
		h.Fatal("three-way conflict missing or unrelated paths included")
	}
	review := right.path + "/merge-plans/" + plan["merge_plan_id"].(string)
	other.call("GET", review, 0, nil, 404)
	apply := row{"merge_plan_id": plan["merge_plan_id"], "expected_target_generation": plan["target_generation"]}
	other.call("POST", right.path+"/merges", 0, apply, 404)
	if e := h.call("POST", right.path+"/merges", 0, apply, 409); e["code"] != "MERGE_CONFLICT" {
		h.Fatal("conflicting merge was accepted")
	}
	expected := map[string]string{"docs/new": "new doc", "docs/same": "original text", "code/" + gitFile: dirtyV2, "code/link": "symlink:" + gitFile, "code/renamed": "preserve rename", "code/untracked": "local only", "code/unpublished": "local tip"}
	for ws, version := range map[saved]string{prior: "original text", fixed: "original text", left: "incoming bytes", right: "local bytes"} {
		want := maps.Clone(expected)
		want["docs/same"] = version
		if ws == prior {
			delete(want, "docs/new")
			want["docs/old"] = "old doc"
			want["code/deleted"] = "deleted Git file"
			want["code/"+gitFile] = dirtyV1
		}
		if current := h.get(ws.path); current["last_checkpoint_id"] != ws.checkpoint || current["checkpoint_generation"] != current["current_generation"] {
			h.Fatal("conflict changed workspace generation or checkpoint")
		}
		if !maps.Equal(h.readArchive(ws.path, ws.checkpoint), want) {
			h.Fatalf("mixed %s export differs", version)
		}
		other.call("POST", ws.path+"/exports", 0, row{"checkpoint_id": ws.checkpoint, "format": "tar"}, 404)
	}
	h.Log("verified old and current aggregate, merge base, incoming and local checkpoint bytes and tenant isolation")
}
