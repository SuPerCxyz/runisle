package connector

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"runisle/internal/platform"
)

func TestGitPackUploadFallsBackAtChunkLimit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git is unavailable")
	}
	source := t.TempDir()
	gitAt(t, source, "init", "--object-format=sha1", "-b", "work")
	for i := range maxChunks - 1 {
		name := fmt.Sprintf("file-%04d", i)
		writeFile(t, source, name, name, 0600)
	}
	gitAt(t, source, "add", "--", ".")
	for i := range maxChunks - 1 {
		if err := os.Remove(filepath.Join(source, fmt.Sprintf("file-%04d", i))); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(t.TempDir(), "archive")
	if err := ArchiveGit(t.Context(), source, archive, Policy{}); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	data, err := root.ReadFile("manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	input := platform.GitConnectorUpload{ConnectorID: "test-connector", Repository: "test-repository", MountPath: "."}
	if err := json.Unmarshal(data, &input.Archive); err != nil {
		t.Fatal(err)
	}
	body, locations, err := prepareGitPackUpload(t.Context(), root, input)
	if err != nil {
		t.Fatal(err)
	}
	var sent platform.GitConnectorUpload
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	ref := platform.ObjectRef{SHA256: input.Archive.PackDigest, Size: input.Archive.PackSize}
	if len(sent.Pack.Chunks) != 0 || len(locations) != 1 || locations[ref.SHA256].ObjectRef != ref {
		t.Fatal("too many object chunks should fall back to uploading the original pack")
	}
}
