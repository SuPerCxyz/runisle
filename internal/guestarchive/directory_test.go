package guestarchive

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestDirectoryBoundariesAndWatch(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	q := DirectoryRequest{Action: "list", Scope: strings.Repeat("a", 64), Limit: 1, Path: "."}
	for _, name := range []string{"alpha", ".env", "b✨"} {
		if err := root.WriteFile(name, []byte("content"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.Symlink("../", "escape"); err != nil {
		t.Fatal(err)
	}
	first, err := ReadDirectory(t.Context(), root, q)
	if err != nil || len(first.Items) != 1 || first.Items[0].Path != "alpha" || first.Next == nil {
		t.Fatal(first, err)
	}
	q.Cursor = *first.Next
	second, err := ReadDirectory(t.Context(), root, q)
	if err != nil || second.Items[0].Path != "b✨" || second.Next == nil {
		t.Fatal(second, err)
	}
	q.Cursor = *second.Next
	third, err := ReadDirectory(t.Context(), root, q)
	if err != nil || third.Items[0].Type != "symlink" || third.Next != nil {
		t.Fatal(third, err)
	}
	w := DirectoryRequest{Action: "watch", Scope: q.Scope, Path: ".", Limit: 1}
	base, err := ReadDirectory(t.Context(), root, w)
	if err != nil || base.Changed || base.Next == nil {
		t.Fatal(base, err)
	}
	w.Cursor = *base.Next
	again, err := ReadDirectory(t.Context(), root, w)
	if err != nil || again.Changed || *again.Next != w.Cursor {
		t.Fatal(again, err)
	}
	mkdir := DirectoryRequest{Action: "mkdir", Scope: q.Scope, Tag: strings.Repeat("c", 64), Path: "开发"}
	entry, err := MakeDirectory(root, mkdir, -1, -1)
	if err != nil || entry.Type != "directory" || entry.Path != mkdir.Path {
		t.Fatal(entry, err)
	}
	if _, err := MakeDirectory(root, mkdir, -1, -1); !errors.Is(err, ErrDirectoryConflict) {
		t.Fatal(err)
	}
	changed, err := ReadDirectory(t.Context(), root, w)
	if err != nil || !changed.Changed || *changed.Next == w.Cursor {
		t.Fatal(changed, err)
	}
	if _, err := ReadDirectory(t.Context(), root, q); !errors.Is(err, ErrDirectoryCursor) {
		t.Fatal(err)
	}
	q.Cursor = ""
	for _, name := range []string{"escape", "../", "/x", "x/../../", ".git", "keys/.env", "lost+found", "."} {
		mkdir.Path = name + "/sub"
		if _, err := MakeDirectory(root, mkdir, -1, -1); err == nil {
			t.Fatalf("created under %q", name)
		}
		q.Path = name
		if _, err := ReadDirectory(t.Context(), root, q); err == nil && name != "." {
			t.Fatalf("read directory %q", name)
		}
	}
	w.Scope = strings.Repeat("f", 64)
	if _, err := ReadDirectory(t.Context(), root, w); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestDirectoryDescriptorRejectsRedirectedParents(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, dir := range []string{"visible", ".ssh", ".ssh/child"} {
		if err := root.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	parent, err := openWorkspaceDirectory(root, "visible")
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if err := root.Rename("visible", "moved"); err != nil {
		t.Fatal(err)
	}
	if err := root.Symlink(".ssh", "visible"); err != nil {
		t.Fatal(err)
	}
	if child, err := openSubdirectory(parent, "child"); err == nil {
		child.Close()
		t.Fatal("open descriptor followed redirected path")
	}
	q := DirectoryRequest{Scope: strings.Repeat("a", 64), Action: "list", Limit: 5, Path: "visible/child"}
	if _, err := ReadDirectory(t.Context(), root, q); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := InspectDirectory(root, q.Path); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	q.Action, q.Limit, q.Path, q.Tag = "mkdir", 0, "visible/new", strings.Repeat("b", 64)
	if _, err := MakeDirectory(root, q, -1, -1); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := root.Lstat(".ssh/new"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created directory behind parent symlink")
	}
	q.Path = "moved/created"
	if _, err := MakeDirectory(root, q, os.Getuid(), os.Getgid()); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectDirectory(root, q.Path); err != nil {
		t.Fatal(err)
	}
}
