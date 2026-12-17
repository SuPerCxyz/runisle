package platform

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"testing"
)

// File conflicts in workspaces compare already-authorized snapshots at one
// project revision. Nothing here chooses an upstream repository or branch.
func TestWorkspaceThreeWayRetainsBothInputs(t *testing.T) {
	file := func(path, content string, mode uint32) File {
		return File{Path: path, Size: int64(len(content)), Mode: mode, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(content)))}
	}
	link := func(path, target string) File { return File{Path: path, LinkTarget: target, Mode: 0777} }
	old := file("app/图标.bin", "\x00\xfe1", 0644)
	source := file(old.Path, "\x00\x002", 0644)
	target := file(old.Path, "\x00\xfe2", 0644)
	mode := file(old.Path, "\x00\xfe1", 0755)
	extra := file("notes/café", "notes\n", 0640)
	left := file(old.Path, "\x00", 0644)
	right := file(old.Path, "\x002", 0644)
	chunked := source
	chunked.Chunks = []ObjectRef{{SHA256: left.SHA256, Size: left.Size}, {SHA256: right.SHA256, Size: right.Size}}
	base := []File{old}
	for _, tc := range []struct {
		name                       string
		base, source, target, want []File
		changes, conflicts         []string
	}{
		{"independent", base, []File{source}, []File{old, extra}, []File{source, extra}, []string{old.Path}, nil},
		{"chunked_binary", base, []File{chunked}, []File{old, extra}, []File{chunked, extra}, []string{old.Path}, nil},
		{"binary_collision", base, []File{source}, []File{target}, nil, nil, []string{old.Path}},
		{"same_binary", base, []File{source}, []File{source}, []File{source}, nil, nil},
		{"mode_only", base, []File{mode}, base, []File{mode}, []string{old.Path}, nil},
		{"mode_collision", base, []File{mode}, []File{source}, nil, nil, []string{old.Path}},
		{"source_delete", base, nil, base, nil, []string{old.Path}, nil},
		{"target_delete", base, base, nil, nil, nil, nil},
		{"concurrent_delete", base, nil, nil, nil, nil, nil},
		{"source_delete_target_edit", base, nil, []File{target}, nil, nil, []string{old.Path}},
		{"target_delete_source_edit", base, []File{source}, nil, nil, nil, []string{old.Path}},
		{"partial_application_forbidden", base, []File{source, extra}, []File{target}, nil, []string{extra.Path}, []string{old.Path}},
		{"parent_child", nil, []File{file("app", "entry", 0644)}, []File{old}, nil, []string{"app"}, []string{"app", old.Path}},
		{"symlink_and_regular", base, []File{link(old.Path, "a")}, []File{source}, nil, nil, []string{old.Path}},
		{"composed_cycle", nil, []File{link("a", "b")}, []File{link("b", "a")}, nil, []string{"a"}, []string{"a", "b"}},
		{"different_link_targets", nil, []File{link("a", "in")}, []File{link("a", "out")}, nil, nil, []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs := [][]File{tc.base, tc.source, tc.target}
			original := make([][]File, len(inputs))
			for i, files := range inputs {
				if err := ValidateSourceManifest(files); err != nil {
					t.Fatalf("invalid input %d: %v", i, err)
				}
				original[i] = slices.Clone(files)
				for j := range files {
					original[i][j].Chunks = slices.Clone(files[j].Chunks)
				}
			}
			merged, changed, conflicts := mergeWorkspaceFiles(tc.base, tc.source, tc.target)
			equal := func(a, b File) bool {
				return a.Path == b.Path && a.Size == b.Size && a.SHA256 == b.SHA256 && a.Mode == b.Mode && a.LinkTarget == b.LinkTarget && slices.Equal(a.Chunks, b.Chunks)
			}
			if !slices.EqualFunc(merged, tc.want, equal) || !slices.Equal(changed, tc.changes) || !slices.Equal(conflicts, tc.conflicts) {
				t.Fatalf("result entries=%d changes=%v conflicts=%v", len(merged), changed, conflicts)
			}
			for i, files := range inputs {
				if !slices.EqualFunc(original[i], files, equal) {
					t.Fatalf("input %d was mutated", i)
				}
			}
		})
	}
}
