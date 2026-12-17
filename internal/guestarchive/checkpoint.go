package guestarchive

import (
	"context"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
)

// CheckpointSelection controls whether paths beyond the current published manifest are collected.
type CheckpointSelection struct {
	IncludeNew bool     `json:"include_new"`
	KnownPaths []string `json:"known_paths,omitempty"`
	GitMounts  []string `json:"git_mounts,omitempty"`
}

// CheckpointExclusion applies the default content collection policy to a relative project path.
func CheckpointExclusion(name string) string {
	reason := ""
	for item := range strings.SplitSeq(strings.ToLower(name), "/") {
		switch item {
		case ".git", ".hg", ".svn":
			return "repository_metadata"
		case ".ssh", ".aws", ".gnupg", ".netrc", "_netrc", ".npmrc", ".pypirc", ".git-credentials", "credentials.json",
			"secrets.json", "secrets.yaml", "secrets.yml", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519":
			return "potential_secret"
		case "node_modules", "__pycache__", ".cache", ".pytest_cache", ".mypy_cache", ".tox", ".venv":
			reason = "generated_cache"
		}
		if item == ".env" || strings.HasPrefix(item, ".env.") || strings.HasSuffix(item, ".pem") ||
			strings.HasSuffix(item, ".key") || strings.HasSuffix(item, ".p12") || strings.HasSuffix(item, ".pfx") {
			return "potential_secret"
		}
	}
	return reason
}

func CheckpointPath(name string) bool { return validPath(name) && CheckpointExclusion(name) == "" }

// ExportCheckpoint exports the complete allowed selection with a stability check before acknowledging it.
func ExportCheckpoint(ctx context.Context, root *os.Root, binding Binding, selection CheckpointSelection, output io.Writer) (Receipt, error) {
	return ExportCheckpointWithGit(ctx, root, binding, selection, nil, output)
}

func ExportCheckpointWithGit(ctx context.Context, root *os.Root, binding Binding, selection CheckpointSelection, git []GitCapture, output io.Writer) (Receipt, error) {
	if len(selection.KnownPaths) > maxFiles || selection.IncludeNew && len(selection.KnownPaths) != 0 ||
		!gitCapturesFit(selection.GitMounts, git) {
		return Receipt{}, ErrInvalid
	}
	known := make(map[string]bool, len(selection.KnownPaths))
	for _, name := range selection.KnownPaths {
		if !CheckpointPath(name) || known[name] {
			return Receipt{}, ErrInvalid
		}
		known[name] = true
	}
	visible := make(map[string]bool)
	for _, capture := range git {
		for _, name := range capture.Visible {
			if CheckpointPath(name) {
				visible[path.Join(capture.Mount, name)] = true
			}
		}
		for _, name := range capture.Tracked {
			if CheckpointPath(name) {
				known[path.Join(capture.Mount, name)] = true
			}
		}
	}
	included := func(name string) bool {
		for _, mount := range selection.GitMounts {
			if mount == "." || strings.HasPrefix(name, mount+"/") {
				return visible[name] && (selection.IncludeNew || known[name])
			}
		}
		return selection.IncludeNew || known[name]
	}
	before, err := checkpointFiles(ctx, root, included)
	if err != nil {
		return Receipt{}, err
	}
	names := slices.Sorted(maps.Keys(before))
	receipt, err := exportFiles(ctx, root, binding, names, git, output)
	if err != nil {
		return Receipt{}, err
	}
	after, err := checkpointFiles(ctx, root, included)
	if err != nil {
		return Receipt{}, err
	}
	if !maps.EqualFunc(before, after, func(a, b fs.FileInfo) bool {
		return os.SameFile(a, b) && a.Size() == b.Size() && a.Mode() == b.Mode() && a.ModTime().Equal(b.ModTime())
	}) {
		return Receipt{}, ErrBusy
	}
	return receipt, nil
}

func checkpointFiles(ctx context.Context, root *os.Root, included func(string) bool) (map[string]fs.FileInfo, error) {
	files := make(map[string]fs.FileInfo)
	visited := 0
	err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		visited++
		if visited > 4*maxFiles {
			return ErrInvalid
		}
		if reason := CheckpointExclusion(name); reason != "" || name == "lost+found" {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !validPath(name) {
			return ErrInvalid
		}
		if entry.IsDir() || !included(name) {
			return nil
		}
		if len(files) >= maxFiles || !entry.Type().IsRegular() && entry.Type()&fs.ModeSymlink == 0 {
			return ErrInvalid
		}
		info, err := entry.Info()
		if err == nil {
			files[name] = info
		}
		return err
	})
	return files, err
}
