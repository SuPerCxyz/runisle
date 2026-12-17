package guestarchive

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"testing"
)

var workspaceBinding = Binding{WorkspaceID: "workspace", IncarnationID: "incarnation", Generation: 3, LeaseEpoch: 7}

func TestVerifiedImportAndExport(t *testing.T) {
	ctx := context.Background()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	files := []tar.Header{
		{Name: "bin/run", Mode: 0750, Size: 4, Typeflag: tar.TypeReg},
		{Name: "latest", Mode: 0777, Linkname: "bin/run", Typeflag: tar.TypeSymlink},
	}
	input, receipt := archiveFixture(t, files)
	if err := Import(ctx, root, receipt, bytes.NewReader(input), -1, -1); err != nil {
		t.Fatal(err)
	}
	info, err := root.Stat("bin/run")
	if err != nil || info.Mode().Perm() != 0750 {
		t.Fatalf("restored mode: %v %v", info, err)
	}
	data, err := root.ReadFile("latest")
	if err != nil || string(data) != "test" {
		t.Fatalf("restored file: %q %v", data, err)
	}
	var output bytes.Buffer
	result, err := Export(ctx, root, workspaceBinding, []string{"bin/run", "latest"}, &output)
	if err != nil || result != receipt || !bytes.Equal(output.Bytes(), input) {
		t.Fatalf("export receipt: %+v %v", result, err)
	}
	if err := Import(ctx, root, receipt, bytes.NewReader(input), -1, -1); err != ErrBusy {
		t.Fatalf("expected populated destination refusal, got %v", err)
	}
}

func TestImportRejectsArchiveWithoutPublishing(t *testing.T) {
	for _, cases := range []struct {
		name    string
		headers []tar.Header
		alter   func([]byte, Receipt) ([]byte, Receipt)
	}{
		{name: "path outside root", headers: []tar.Header{{Name: "../escape", Mode: 0644, Size: 4}}},
		{name: "path inside link", headers: []tar.Header{
			{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "inside", Mode: 0777},
			{Name: "link/child", Typeflag: tar.TypeReg, Size: 4, Mode: 0644},
		}},
		{name: "link chain outside root", headers: []tar.Header{
			{Name: "nested/link", Typeflag: tar.TypeSymlink, Linkname: "../alias/../escape", Mode: 0777},
			{Name: "alias", Typeflag: tar.TypeSymlink, Linkname: ".", Mode: 0777},
		}},
		{name: "ordinary archive cannot write Git metadata", headers: []tar.Header{{Name: "source/.git/config", Mode: 0600, Size: 4}}},
		{name: "Git archive cannot include hooks", headers: []tar.Header{{Name: "source/.git/hooks/post-checkout", Mode: 0600, Size: 4}},
			alter: enableGitMetadata},
		{name: "Git archive rejects incomplete metadata", headers: []tar.Header{{Name: "source/.git/HEAD", Mode: 0600, Size: 4}},
			alter: enableGitMetadata},
		{name: "Git archive cannot write a linked configuration", headers: []tar.Header{{Name: ".git/config", Typeflag: tar.TypeSymlink,
			Mode: 0600, Linkname: "../original"}}, alter: enableGitMetadata},
		{name: "declared digest differs", alter: func(data []byte, receipt Receipt) ([]byte, Receipt) {
			receipt.SHA256 = fmt.Sprintf("%064d", 0)
			return data, receipt
		}},
		{name: "missing terminator", alter: func(data []byte, receipt Receipt) ([]byte, Receipt) {
			data = data[:len(data)-1024]
			receipt.Size, receipt.SHA256 = int64(len(data)), fmt.Sprintf("%x", sha256.Sum256(data))
			return data, receipt
		}},
	} {
		t.Run(cases.name, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			headers := append([]tar.Header{{Name: "original", Typeflag: tar.TypeReg, Mode: 0644, Size: 4}}, cases.headers...)
			input, receipt := archiveFixture(t, headers)
			if cases.alter != nil {
				input, receipt = cases.alter(input, receipt)
			}
			if err := Import(context.Background(), root, receipt, bytes.NewReader(input), -1, -1); err == nil {
				t.Fatal("archive unexpectedly accepted")
			}
			files, err := os.ReadDir(root.Name())
			if err != nil || len(files) != 0 {
				t.Fatalf("partial checkpoint present: %v %v", files, err)
			}
		})
	}
}

func enableGitMetadata(data []byte, receipt Receipt) ([]byte, Receipt) {
	receipt.GitMetadata = true
	return data, receipt
}

func archiveFixture(t *testing.T, headers []tar.Header) ([]byte, Receipt) {
	t.Helper()
	var buffer bytes.Buffer
	archive := tar.NewWriter(&buffer)
	for _, header := range headers {
		if err := archive.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if header.Size > 0 {
			if _, err := archive.Write([]byte("test")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	data := buffer.Bytes()
	return data, Receipt{Binding: workspaceBinding, Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
}
