//go:build linux

package connector

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestConnectorBoundFD(t *testing.T) {
	parent, state := t.TempDir(), t.TempDir()
	if os.Chmod(state, 0700) != nil {
		t.Fatal("state mode")
	}
	source := filepath.Join(parent, "input")
	if os.Mkdir(source, 0700) != nil {
		t.Fatal("source")
	}
	input := LocalAccess{Root: source, AuthorizedRoot: parent, State: state}
	d := &directoryGrant{input: input}
	root, f, err := d.access(true)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	f.Close()
	if root.WriteFile("file", []byte("content"), 0600) != nil {
		t.Fatal("file")
	}
	snapshot, err := scan(t.Context(), root, Policy{bound: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if os.Link(filepath.Join(source, "file"), filepath.Join(state, "alias")) != nil {
		t.Fatal("link")
	}
	if _, err := scan(t.Context(), root, Policy{bound: true}, nil); !errors.Is(err, errDirectoryAuthorization) {
		t.Fatal("hard link scanned")
	}
	for _, part := range snapshot.chunks {
		if _, err := chunkReader(root, part); !errors.Is(err, errDirectoryAuthorization) {
			t.Fatal("hard link uploaded")
		}
	}
	for _, name := range []string{"copy", "link"} {
		target := filepath.Join(parent, name)
		if name == "copy" {
			err = os.Mkdir(target, 0700)
		} else {
			err = os.Symlink(source, target)
		}
		if err != nil {
			t.Fatal("test destination")
		}
		d.input.Root = target
		if _, err := d.open(); err == nil {
			t.Fatal("directory replacement allowed")
		}
	}
	d.input.Root = source
	d.input.AuthorizedRoot = source
	if _, err := d.open(); err == nil {
		t.Fatal("different authorization root allowed")
	}
	d.input = input
	d.input.State = t.TempDir()
	if os.Chmod(d.input.State, 0700) != nil || os.WriteFile(filepath.Join(d.input.State, grantFile), nil, 0600) != nil {
		t.Fatal("second state")
	}
	if _, err := d.open(); err == nil {
		t.Fatal("credential file copy allowed")
	}
	d.input = input
	if os.Chmod(filepath.Join(input.State, grantFile), 0644) != nil {
		t.Fatal("mode")
	}
	if _, err := d.open(); err == nil {
		t.Fatal("shared state readable")
	}
}
