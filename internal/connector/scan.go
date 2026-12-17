package connector

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"runisle/internal/platform"
)

const maxFiles = 10000
const maxChunks = 4096

var errFileLimit = errors.New("a Connector manifest supports at most 10000 files")
var errFileSize = errors.New("a Connector file cannot exceed 32 GiB")
var errLocalChanged = errors.New("local files changed during collection; retry with a stable directory")

type Exclusion struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type Snapshot struct {
	Digest   string          `json:"manifest_sha256"`
	Files    []platform.File `json:"files"`
	Excluded []Exclusion     `json:"excluded"`
	Git      *GitSnapshot    `json:"git,omitempty"`
	chunks   map[string]chunkLocation
	entries  map[string]fs.FileInfo
}

type chunkLocation struct {
	bound bool
	grant *directoryGrant
	platform.ObjectRef
	path   string
	offset int64
	stat   fs.FileInfo
}

type Policy struct {
	bound   bool
	include []string
	exclude []string
}

func NewPolicy(include, exclude []string) (Policy, error) {
	for _, prefixes := range [][]string{include, exclude} {
		for _, name := range prefixes {
			if !validPath(name) {
				return Policy{}, fmt.Errorf("invalid relative path prefix %q", name)
			}
		}
	}
	return Policy{include: include, exclude: exclude}, nil
}

func matchesPrefix(name string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if name == prefix || strings.HasPrefix(name, prefix+"/") {
			return true
		}
	}
	return false
}

func (p Policy) ignored(name string) string {
	for _, item := range strings.Split(strings.ToLower(name), "/") {
		switch item {
		case ".git", ".hg", ".svn":
			return "repository_metadata"
		case grantFile, ".ssh", ".aws", ".gnupg", ".netrc", "_netrc", ".npmrc", ".pypirc",
			".git-credentials", "credentials.json", "secrets.json", "secrets.yaml", "secrets.yml",
			"id_rsa", "id_dsa", "id_ecdsa", "id_ed25519":
			return "potential_secret"
		}
		if item == ".env" || strings.HasPrefix(item, ".env.") || strings.HasSuffix(item, ".pem") ||
			strings.HasSuffix(item, ".key") || strings.HasSuffix(item, ".p12") || strings.HasSuffix(item, ".pfx") {
			return "potential_secret"
		}
	}
	if matchesPrefix(name, p.exclude) {
		return "explicit_exclusion"
	}
	if p.includes(name) {
		return ""
	}
	for _, item := range strings.Split(strings.ToLower(name), "/") {
		switch item {
		case "node_modules", "__pycache__", ".cache", ".pytest_cache", ".mypy_cache", ".tox", ".venv":
			return "generated_cache"
		}
	}
	return ""
}

func (p Policy) includes(name string) bool {
	return matchesPrefix(name, p.include)
}

func (p Policy) descendsInto(name string) bool {
	for _, prefix := range p.include {
		if strings.HasPrefix(prefix, name+"/") {
			return true
		}
	}
	return false
}

func validPath(name string) bool {
	return utf8.ValidString(name) && name != "" && name != "." && name != ".." &&
		len(name) <= 4096 && !path.IsAbs(name) && path.Clean(name) == name &&
		!strings.HasPrefix(name, "../") && !strings.ContainsAny(name, "\x00\\")
}

func openDirectory(name string) (*os.Root, error) {
	if name == "" {
		return nil, errors.New("--root must name an explicitly authorized directory")
	}
	absolute, err := filepath.Abs(name)
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, err
	}
	return os.OpenRoot(root)
}

func Inspect(ctx context.Context, name string, policy Policy) (Snapshot, error) {
	root, err := openDirectory(name)
	if err != nil {
		return Snapshot{}, err
	}
	defer root.Close()
	git, err := inspectGit(ctx, root, policy)
	if err != nil {
		return Snapshot{}, err
	}
	return scan(ctx, root, policy, git)
}

func scan(ctx context.Context, root *os.Root, policy Policy, git *gitInspection) (Snapshot, error) {
	result := Snapshot{Files: []platform.File{}, Excluded: []Exclusion{}, chunks: make(map[string]chunkLocation), entries: make(map[string]fs.FileInfo)}
	entries := 0
	buffer := make([]byte, platform.MaxObjectSize)
	err := fs.WalkDir(root.FS(), ".", func(name string, dir fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			info, err := dir.Info()
			result.entries[name] = info
			return err
		}
		entries++
		if entries > 200000 {
			return errors.New("directory exceeds the Connector scan limit")
		}
		reason := policy.ignored(name)
		if git != nil && git.submodules[name] {
			reason = "git_submodule"
		}
		// Explicitly included descendants of generated directories still need
		// every traversed ancestor checked against the registered root.
		if reason != "" && !(dir.IsDir() && reason == "generated_cache" && policy.descendsInto(name)) {
			result.Excluded = append(result.Excluded, Exclusion{Path: name, Reason: reason})
			if dir.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if policy.bound {
			if err := inspectBoundEntry(root, name, dir); err != nil {
				return err
			}
		}
		if dir.IsDir() {
			info, err := dir.Info()
			result.entries[name] = info
			return err
		}
		if git != nil && !git.visible[name] && !policy.includes(name) {
			result.Excluded = append(result.Excluded, Exclusion{Path: name, Reason: "git_ignored"})
			return nil
		}
		if !validPath(name) {
			return platform.WorkspacePathViolation()
		}
		if len(result.Files) >= maxFiles {
			return errFileLimit
		}
		info, err := dir.Info()
		if err != nil {
			return err
		}
		result.entries[name] = info
		entry := platform.File{Path: name, Mode: uint32(info.Mode().Perm())}
		var gitOID string
		switch {
		case info.Mode().IsRegular():
			gitOID, err = scanFile(ctx, root, info, &entry, result.chunks, buffer, git, nil, policy.bound)
		case info.Mode()&fs.ModeSymlink != 0:
			entry.LinkTarget, err = root.Readlink(name)
			if err == nil {
				err = validateLink(name, entry.LinkTarget)
			}
			if err == nil && git != nil {
				gitOID = gitBlobID(git.snapshot.ObjectFormat, []byte(entry.LinkTarget))
			}
		default:
			return fmt.Errorf("unsupported file type at %q", name)
		}
		if err != nil {
			return err
		}
		result.Files = append(result.Files, entry)
		if git != nil {
			git.worktree[name] = gitTreeEntry{mode: gitMode(entry), oid: gitOID}
		}
		return nil
	})
	if err != nil {
		return Snapshot{}, err
	}
	if err := platform.ValidateSourceManifest(result.Files); err != nil {
		return Snapshot{}, err
	}
	slices.SortFunc(result.Files, func(a, b platform.File) int { return strings.Compare(a.Path, b.Path) })
	if git != nil {
		if err := git.verify(ctx); err != nil {
			return Snapshot{}, err
		}
		git.finish()
		result.Git = &git.snapshot
	}
	encoded, err := json.Marshal(result.Files)
	if err != nil {
		return Snapshot{}, err
	}
	digest := sha256.Sum256(encoded)
	result.Digest = hex.EncodeToString(digest[:])
	return result, nil
}

func validateLink(name, target string) error {
	resolved := path.Clean(path.Join(path.Dir(name), target))
	if len(target) > 4096 || target == "" || path.IsAbs(target) || !utf8.ValidString(target) ||
		strings.ContainsAny(target, "\x00\\") || resolved == ".." || strings.HasPrefix(resolved, "../") {
		return platform.WorkspacePathViolation()
	}
	for item := range strings.SplitSeq(target, "/") {
		if strings.EqualFold(item, ".git") {
			return platform.WorkspacePathViolation()
		}
	}
	return nil
}

// Keep inode identity local. A replacement with the same bytes and mode
// must not pass the second scan in a single publication attempt.
func sameSnapshot(before, after Snapshot) bool {
	if before.Digest != after.Digest || len(before.entries) != len(after.entries) {
		return false
	}
	for path, a := range before.entries {
		b, ok := after.entries[path]
		if !ok || !os.SameFile(a, b) || a.Mode() != b.Mode() || (!a.IsDir() && !sameFile(a, b)) {
			return false
		}
	}
	return true
}

func sameFile(a, b fs.FileInfo) bool {
	return os.SameFile(a, b) && b.Mode() == a.Mode() && b.Size() == a.Size() && b.ModTime().Equal(a.ModTime())
}

func openRegular(root *os.Root, name string, expected fs.FileInfo) (*os.File, error) {
	current, err := root.Lstat(name)
	if err != nil || !current.Mode().IsRegular() || !sameFile(expected, current) {
		return nil, fmt.Errorf("%w at %q", errLocalChanged, name)
	}
	file, err := root.OpenFile(name, scanOpenFlags, 0)
	if err != nil {
		return nil, fmt.Errorf("open %q: %w", name, err)
	}
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !sameFile(expected, opened) {
		file.Close()
		return nil, fmt.Errorf("%w at %q", errLocalChanged, name)
	}
	return file, nil
}

func scanFile(ctx context.Context, root *os.Root, info fs.FileInfo, entry *platform.File, locations map[string]chunkLocation,
	buffer []byte, git *gitInspection, boundaries []int64, bound bool) (string, error) {
	if info.Size() < 0 || info.Size() > int64(maxChunks)*platform.MaxObjectSize {
		return "", errFileSize
	}
	open := openRegular
	if bound {
		open = openBoundRegular
	}
	file, err := open(root, entry.Path, info)
	if err != nil {
		return "", err
	}
	defer file.Close()
	checksum := sha256.New()
	var oid hash.Hash
	if git != nil {
		oid = gitBlobHasher(git.snapshot.ObjectFormat, info.Size())
	}
	for entry.Size < info.Size() {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		end := info.Size()
		if len(boundaries) > 0 {
			end = boundaries[0]
		}
		content := buffer[:min(int64(len(buffer)), end-entry.Size)]
		if _, err := io.ReadFull(file, content); err != nil {
			return "", fmt.Errorf("file %q changed or is unreadable: %w", entry.Path, err)
		}
		checksum.Write(content)
		if oid != nil {
			oid.Write(content)
		}
		digest := sha256.Sum256(content)
		ref := platform.ObjectRef{SHA256: hex.EncodeToString(digest[:]), Size: int64(len(content))}
		locations[ref.SHA256] = chunkLocation{bound: bound, ObjectRef: ref, path: entry.Path, offset: entry.Size, stat: info}
		entry.Chunks = append(entry.Chunks, ref)
		entry.Size += ref.Size
		if entry.Size == end && len(boundaries) > 0 {
			boundaries = boundaries[1:]
		}
	}
	after, err := root.Lstat(entry.Path)
	if err != nil || !sameFile(info, after) {
		return "", fmt.Errorf("%w at %q", errLocalChanged, entry.Path)
	}
	entry.SHA256 = hex.EncodeToString(checksum.Sum(nil))
	if len(entry.Chunks) <= 1 {
		entry.Chunks = nil
		if entry.Size == 0 {
			ref := platform.ObjectRef{SHA256: entry.SHA256, Size: 0}
			locations[ref.SHA256] = chunkLocation{bound: bound, ObjectRef: ref, path: entry.Path, stat: info}
		}
	}
	if oid != nil {
		return hex.EncodeToString(oid.Sum(nil)), nil
	}
	return "", nil
}

func chunkReader(root *os.Root, location chunkLocation) (io.Reader, error) {
	open := openRegular
	if location.bound {
		open = openBoundRegular
	}
	file, err := open(root, location.path, location.stat)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	content := make([]byte, location.Size)
	if _, err := file.ReadAt(content, location.offset); err != nil {
		return nil, fmt.Errorf("read %q: %w", location.path, err)
	}
	digest := sha256.Sum256(content)
	if hex.EncodeToString(digest[:]) != location.SHA256 {
		return nil, fmt.Errorf("%w at %q", errLocalChanged, location.path)
	}
	return bytes.NewReader(content), nil
}

func gitBlobHasher(format string, size int64) hash.Hash {
	var digest hash.Hash = sha1.New()
	if format == "sha256" {
		digest = sha256.New()
	}
	fmt.Fprintf(digest, "blob %d\x00", size)
	return digest
}

func gitBlobID(format string, data []byte) string {
	digest := gitBlobHasher(format, int64(len(data)))
	digest.Write(data)
	return hex.EncodeToString(digest.Sum(nil))
}

func gitMode(file platform.File) string {
	if file.LinkTarget != "" {
		return "120000"
	}
	if file.Mode&0100 != 0 {
		return "100755"
	}
	return "100644"
}
