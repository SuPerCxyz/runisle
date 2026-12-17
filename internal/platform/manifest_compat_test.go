package platform

import (
	"errors"
	"strings"
	"testing"
)

func TestManifestPOSIXCompatibility(t *testing.T) {
	file := File{Path: "C:local", SHA256: strings.Repeat("0", 64), Size: 1, Mode: 0600}
	old := file
	old.Path = "C:/old"
	prior := []File{old}
	// Reconstruct a version accepted before portable export validation.
	files, err := sortedManifest(fileIndex(prior))
	if err != nil || len(files) != 1 || files[0].Path != old.Path {
		t.Fatal("old POSIX name not preserved")
	}
	expectViolation := func(err error) {
		t.Helper()
		var p *Error
		if !errors.As(err, &p) || p.Code != "WORKSPACE_PATH_VIOLATION" {
			t.Fatal("ambiguous path allowed")
		}
	}
	_, err = workspaceExportAllowedFiles(prior)
	expectViolation(err)
	_, _, err = applyChanges(nil, []FileChange{{Path: old.Path, File: &old}})
	expectViolation(err)
	got, _, err := applyChanges(prior, []FileChange{{Path: file.Path, File: &file}})
	if err != nil || len(got) != 2 || got[0].Path != old.Path || got[1].Path != file.Path {
		t.Fatal("unrelated edit corrupted legacy POSIX names")
	}
	_, _, err = applyChanges(prior, []FileChange{{Path: old.Path, File: &old}})
	expectViolation(err)
	_, _, err = applyChanges(nil, []FileChange{{Path: old.Path, Delete: true}})
	expectViolation(err)
	clean, deleted, err := applyChanges(got, []FileChange{{Path: old.Path, Delete: true}})
	if err != nil || len(deleted) != 1 || deleted[0] != old.Path || len(clean) != 1 {
		t.Fatal("explicit deletion of old path failed")
	}
	if allowed, err := workspaceExportAllowedFiles(clean); err != nil || allowed[0].Path != file.Path {
		t.Fatal("local relative name changed")
	}
}
