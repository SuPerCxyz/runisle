package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"path"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxManifestFiles = 10000
const maxFileSize = int64(MaxObjectSize) * maxUploadChunks

type File struct {
	Path       string      `json:"path"`
	SHA256     string      `json:"sha256,omitempty"`
	Size       int64       `json:"size"`
	Mode       uint32      `json:"mode"`
	Chunks     []ObjectRef `json:"chunks,omitempty"`
	LinkTarget string      `json:"link_target,omitempty"`
}

type FileChange struct {
	Path   string `json:"path"`
	File   *File  `json:"file,omitempty"`
	Delete bool   `json:"delete,omitempty"`
}

func WorkspacePathViolation() *Error {
	return &Error{Code: "WORKSPACE_PATH_VIOLATION", Status: 400, Message: "Use a relative path and links that stay inside the source or workspace."}
}

// Linux permits a colon in a local name. Reject drive-absolute syntax when
// accepting new paths or exporting archives, without rewriting old POSIX data.
func drivePath(value string) bool {
	return len(value) >= 3 && value[1:3] == ":/" && (value[0] >= 'a' && value[0] <= 'z' || value[0] >= 'A' && value[0] <= 'Z')
}

func unsafeLocation(value string) bool {
	return path.IsAbs(value) || len(value) > 4096 || !utf8.ValidString(value) || strings.ContainsAny(value, "\x00\\")
}

func validManifestPath(value string) bool {
	if unsafeLocation(value) || value == "" || value == "." || value == ".." ||
		strings.HasPrefix(value, "../") || path.Clean(value) != value {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

func (file File) valid() bool {
	if !validManifestPath(file.Path) || file.Mode > 0777 {
		return false
	}
	if file.LinkTarget != "" {
		return !unsafeLocation(file.LinkTarget) &&
			file.SHA256 == "" && file.Size == 0 && len(file.Chunks) == 0
	}
	if !digestPattern.MatchString(file.SHA256) || file.Size < 0 || file.Size > maxFileSize || len(file.Chunks) > maxUploadChunks {
		return false
	}
	if len(file.Chunks) == 0 {
		return file.Size <= MaxObjectSize
	}
	var size int64
	for _, chunk := range file.Chunks {
		if !chunk.valid() || chunk.Size == 0 {
			return false
		}
		size += chunk.Size
	}
	return size == file.Size
}

func (file File) objects() []ObjectRef {
	if file.LinkTarget != "" {
		return nil
	}
	if len(file.Chunks) == 0 {
		return []ObjectRef{{SHA256: file.SHA256, Size: file.Size}}
	}
	return file.Chunks
}

func fileIndex(files []File) map[string]File {
	index := make(map[string]File, len(files))
	for _, file := range files {
		index[file.Path] = file
	}
	return index
}

func applyChanges(base []File, changes []FileChange) ([]File, []string, error) {
	if len(changes) > maxManifestFiles {
		return nil, nil, Invalid("Too many file changes.")
	}
	files := fileIndex(base)
	seen := make(map[string]bool, len(changes))
	deleted := make([]string, 0)
	for _, change := range changes {
		// A prior POSIX entry may use a drive-like name. Only allow deleting
		// that exact existing entry, never creating or replacing one.
		_, existing := files[change.Path]
		if !validManifestPath(change.Path) || drivePath(change.Path) && !(change.Delete && existing) {
			return nil, nil, WorkspacePathViolation()
		}
		if seen[change.Path] || (change.Delete == (change.File != nil)) {
			return nil, nil, Invalid("Each path must appear once with either a file or an explicit deletion.")
		}
		seen[change.Path] = true
		if change.Delete {
			if !existing {
				return nil, nil, conflicts("SYNC_CONFLICT", "A deletion does not match the base manifest.")
			}
			delete(files, change.Path)
			deleted = append(deleted, change.Path)
			continue
		}
		file := *change.File
		if file.Path != "" && (!validManifestPath(file.Path) || drivePath(file.Path)) || unsafeLocation(file.LinkTarget) || drivePath(file.LinkTarget) {
			return nil, nil, WorkspacePathViolation()
		}
		if file.Path != "" && file.Path != change.Path {
			return nil, nil, Invalid("The file path must match the change path.")
		}
		file.Path = change.Path
		if !file.valid() {
			return nil, nil, Invalid("Manifest contains an invalid file, link, size or mode.")
		}
		if len(file.Chunks) == 1 && file.Chunks[0].SHA256 == file.SHA256 && file.Chunks[0].Size == file.Size {
			file.Chunks = nil
		}
		files[file.Path] = file
	}
	sort.Strings(deleted)
	result, err := sortedManifest(files)
	return result, deleted, err
}

func sortedManifest(index map[string]File) ([]File, error) {
	if err := validateManifestTree(index); err != nil {
		return nil, err
	}
	files := make([]File, 0, len(index))
	for _, file := range index {
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

// ValidateSourceManifest checks file metadata and link targets inside one source mount.
func ValidateSourceManifest(files []File) error {
	for _, file := range files {
		if drivePath(file.Path) || drivePath(file.LinkTarget) {
			return WorkspacePathViolation()
		}
	}
	index := fileIndex(files)
	if len(index) != len(files) {
		return Invalid("A source manifest cannot contain duplicate paths.")
	}
	return validateManifestTree(index)
}

func validateManifestTree(index map[string]File) error {
	if len(index) > maxManifestFiles {
		return Invalid("The manifest exceeds the file limit.")
	}
	for name, file := range index {
		if !validManifestPath(file.Path) || unsafeLocation(file.LinkTarget) {
			return WorkspacePathViolation()
		}
		if !file.valid() {
			return Invalid("Manifest contains an invalid file, link, size or mode.")
		}
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if _, exists := index[parent]; exists {
				return conflicts("SYNC_CONFLICT", "An entry is nested under a file or link.")
			}
		}
		if file.LinkTarget != "" && !validLinkResolution(index, file) {
			return WorkspacePathViolation()
		}
	}
	return nil
}

func validLinkResolution(index map[string]File, link File) bool {
	var parents []string
	if dir := path.Dir(link.Path); dir != "." {
		parents = strings.Split(dir, "/")
	}
	remaining := strings.Split(link.LinkTarget, "/")
	expansions := 1
	for components := 0; len(remaining) != 0; components++ {
		if components >= 4096 {
			return false
		}
		part := remaining[0]
		remaining = remaining[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if len(parents) == 0 {
				return false
			}
			parents = parents[:len(parents)-1]
			continue
		}
		if strings.EqualFold(part, ".git") {
			return false
		}
		parents = append(parents, part)
		entry, exists := index[strings.Join(parents, "/")]
		if !exists {
			continue
		}
		if entry.LinkTarget == "" {
			return len(remaining) == 0
		}
		expansions++
		if expansions > 40 || !entry.valid() {
			return false
		}
		parents = parents[:len(parents)-1]
		remaining = append(strings.Split(entry.LinkTarget, "/"), remaining...)
	}
	return true
}

func contentDigest(input any) (string, error) {
	encoded, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func (s *Service) verifyManifest(ctx context.Context, query queryRows, tenant, project string, files []File) error {
	store, err := s.objectStore()
	if err != nil {
		return err
	}
	if err := verifyManifestReferences(ctx, query, tenant, project, files); err != nil {
		return err
	}
	verified := make(map[string]bool)
	for _, file := range files {
		if file.LinkTarget != "" || (len(file.Chunks) == 0 && verified[file.SHA256]) {
			continue
		}
		if err := store.readFile(ctx, tenant, file, io.Discard); err != nil {
			return err
		}
		if len(file.Chunks) == 0 {
			verified[file.SHA256] = true
		}
	}
	return nil
}

func verifyManifestReferences(ctx context.Context, query queryRows, tenant, project string, files []File) error {
	index := fileIndex(files)
	if len(index) != len(files) {
		return Invalid("Manifest paths must be unique.")
	}
	if err := validateManifestTree(index); err != nil {
		return err
	}
	refs := make(map[string]int64)
	for _, file := range files {
		for _, ref := range file.objects() {
			if size, exists := refs[ref.SHA256]; exists && size != ref.Size {
				return conflicts("CONTENT_CONFLICT", "Object sizes disagree within the manifest.")
			}
			refs[ref.SHA256] = ref.Size
		}
	}
	return checkObjectOwnership(ctx, query, tenant, project, refs)
}

func checkObjectOwnership(ctx context.Context, query queryRows, tenant, project string, refs map[string]int64) error {
	if len(refs) == 0 {
		return nil
	}
	digests := make([]string, 0, len(refs))
	for hash := range refs {
		digests = append(digests, hash)
	}
	rows, err := query.Query(ctx, `SELECT digest,size_bytes FROM project_objects WHERE tenant_id=$1 AND project_id=$2 AND digest=ANY($3)`,
		tenant, project, digests)
	if err != nil {
		return err
	}
	defer rows.Close()
	verified := 0
	for rows.Next() {
		var ref ObjectRef
		if err := rows.Scan(&ref.SHA256, &ref.Size); err != nil {
			return err
		}
		if refs[ref.SHA256] != ref.Size {
			return conflicts("CONTENT_CONFLICT", "A referenced chunk size does not match the manifest.")
		}
		verified++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if verified != len(refs) {
		return conflicts("NEEDS_SYNC", "Upload all missing project content before publishing this manifest.")
	}
	return nil
}

func (s *objectAccess) readFile(ctx context.Context, tenant string, file File, destination io.Writer) error {
	if file.Size < 0 || file.Size > maxFileSize || len(file.Chunks) > maxUploadChunks {
		return errObjectUnavailable
	}
	fileHash := sha256.New()
	var total int64
	for _, ref := range file.objects() {
		if ref.Size > file.Size-total {
			return errObjectUnavailable
		}
		if err := s.read(ctx, objectKey{tenant, ref.SHA256}, ref, io.MultiWriter(destination, fileHash)); err != nil {
			return err
		}
		total += ref.Size
	}
	if total != file.Size || hex.EncodeToString(fileHash.Sum(nil)) != file.SHA256 {
		return conflicts("CONTENT_CONFLICT", "File SHA-256 does not match the ordered chunks.")
	}
	return ctx.Err()
}
