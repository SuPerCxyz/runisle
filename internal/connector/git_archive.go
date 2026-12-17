package connector

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"runisle/internal/platform"
)

const lfsPointerPrefix = "version https://git-lfs.github.com/spec/v1"
const maxPackBytes = 512 << 20
const maxPackedObjects = 200000
const maxReconstructedBytes = 1 << 30

type gitArchive struct {
	ObjectFormat string          `json:"object_format"`
	HeadOID      string          `json:"head_oid,omitempty"`
	BranchRef    string          `json:"branch_ref,omitempty"`
	Index        []GitIndexEntry `json:"index"`
	Files        []platform.File `json:"files"`
	PackDigest   string          `json:"pack_sha256"`
	PackSize     int64           `json:"pack_size"`
}

// ArchiveGit records a self-contained offline checkpoint of an explicitly authorized repository.
func ArchiveGit(ctx context.Context, source, destination string, policy Policy) error {
	if destination == "" {
		return errors.New("an explicit new destination directory is required")
	}
	root, err := openDirectory(source)
	if err != nil {
		return err
	}
	defer root.Close()
	git, err := inspectGit(ctx, root, policy)
	if err != nil {
		return err
	}
	if git == nil {
		return errors.New("a local Git repository is required")
	}
	snapshot, err := scan(ctx, root, policy, git)
	if err != nil {
		return err
	}
	for _, marker := range []string{".git/shallow", ".git/info/sparse-checkout"} {
		if _, err := root.Lstat(marker); err == nil {
			return errors.New("offline archiving requires complete non-sparse repository history and worktree")
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	metadata := gitArchive{ObjectFormat: snapshot.Git.ObjectFormat, HeadOID: snapshot.Git.HeadOID,
		BranchRef: snapshot.Git.BranchRef, Index: snapshot.Git.Index, Files: snapshot.Files}
	if err := metadata.validate(policy); err != nil {
		return err
	}
	objects, err := gitArchiveObjects(ctx, git.run, metadata, policy)
	if err != nil {
		return err
	}
	if err := verifyGitObjectTypes(ctx, git.run, objects, metadata.Index); err != nil {
		return err
	}
	dest, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dest))
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(root.Name(), filepath.Join(parent, filepath.Base(dest)))
	if err != nil {
		return err
	}
	if relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
		return errors.New("archive destination must be outside the authorized source")
	}
	return preparePrivateDirectory(dest, func(dir *os.Root) error {
		pack, err := dir.OpenFile("objects.pack", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		digest := sha256.New()
		written := &boundedWriter{sink: io.MultiWriter(pack, digest), ceiling: maxPackBytes}
		err = writeGitArchivePack(ctx, git.run, objects, written)
		if closeErr := pack.Close(); err != nil || closeErr != nil {
			return errors.Join(err, closeErr)
		}
		metadata.PackDigest, metadata.PackSize = hex.EncodeToString(digest.Sum(nil)), written.size
		if err := dir.Mkdir("content", 0700); err != nil {
			return err
		}
		smallFiles := make(map[string]bool)
		for _, file := range metadata.Files {
			if file.LinkTarget == "" && file.Size <= 1024 {
				smallFiles[file.SHA256] = true
			}
		}
		for digest, loc := range snapshot.chunks {
			if err := ctx.Err(); err != nil {
				return err
			}
			reader, err := chunkReader(root, loc)
			if err != nil {
				return err
			}
			raw, err := io.ReadAll(reader)
			if err != nil {
				return err
			}
			if smallFiles[digest] && isLFSPointer(raw) {
				return errors.New("Git LFS requires an explicit content import")
			}
			if err := dir.WriteFile("content/"+digest, raw, 0600); err != nil {
				return err
			}
		}
		again, err := inspectGit(ctx, root, policy)
		if err != nil {
			return err
		}
		after, err := scan(ctx, root, policy, again)
		if err != nil {
			return err
		}
		if !sameSnapshot(snapshot, after) || after.Git == nil ||
			after.Git.BranchRef != metadata.BranchRef || after.Git.HeadOID != metadata.HeadOID ||
			!slices.Equal(after.Git.Index, metadata.Index) {
			return errLocalChanged
		}
		manifest, err := json.Marshal(metadata)
		if err != nil {
			return err
		}
		if len(manifest) > maxGitOutput {
			return errors.New("Git archive manifest exceeds its size limit")
		}
		return dir.WriteFile("manifest.json", manifest, 0600)
	})
}

func writeGitArchivePack(ctx context.Context, run gitReader, objects []string, output io.Writer) error {
	return run.command(ctx, strings.NewReader(strings.Join(objects, "\n")), output, "pack-objects", "--stdout",
		"--no-reuse-object", "--window=0", "--compression=0", "--threads=1", "--no-progress")
}

// RestoreGit validates the fixed object IDs, index and worktree before publishing a private new directory.
func RestoreGit(ctx context.Context, archive, destination string, policy Policy) error {
	source, err := openDirectory(archive)
	if err != nil {
		return err
	}
	defer source.Close()
	info, err := source.Lstat("manifest.json")
	if err != nil || info.Size() > maxGitOutput || info.Size() < 0 {
		return errors.New("Git archive manifest is missing or too large")
	}
	manifest, err := openRegular(source, "manifest.json", info)
	if err != nil {
		return err
	}
	defer manifest.Close()
	var meta gitArchive
	decoder := json.NewDecoder(io.LimitReader(manifest, maxGitOutput+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&meta); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after the Git archive manifest")
	}
	if err := meta.validate(policy); err != nil {
		return err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return errors.New("Git is required to restore the offline archive")
	}
	return preparePrivateDirectory(destination, func(dir *os.Root) error {
		run := gitReader{binary: git, dir: dir.Name()}
		if _, err := run.read(ctx, nil, "init", "--quiet", "--template=", "--object-format="+meta.ObjectFormat); err != nil {
			return err
		}
		if err := installPack(ctx, source, run, meta); err != nil {
			return err
		}
		oids, err := gitArchiveObjects(ctx, run, meta, policy)
		if err != nil {
			return err
		}
		if err := verifyReceivedObjects(ctx, run, oids, meta.Index); err != nil {
			return err
		}
		if meta.BranchRef != "" {
			if _, err := run.read(ctx, nil, "check-ref-format", meta.BranchRef); err != nil {
				return err
			}
			if _, err := run.read(ctx, nil, "symbolic-ref", "HEAD", meta.BranchRef); err != nil {
				return err
			}
			if meta.HeadOID != "" {
				if _, err := run.read(ctx, nil, "update-ref", meta.BranchRef, meta.HeadOID); err != nil {
					return err
				}
			}
		} else if _, err := run.read(ctx, nil, "update-ref", "--no-deref", "HEAD", meta.HeadOID); err != nil {
			return err
		}
		var index strings.Builder
		for _, entry := range meta.Index {
			fmt.Fprintf(&index, "%s %s %d\t%s\x00", entry.Mode, entry.OID, entry.Stage, entry.Path)
		}
		if _, err := run.read(ctx, strings.NewReader(index.String()), "update-index", "-z", "--index-info"); err != nil {
			return err
		}
		restored, err := run.read(ctx, nil, "ls-files", "--stage", "-z")
		if err != nil || !bytes.Equal(restored, []byte(index.String())) {
			return errors.New("restored Git index does not match the archive")
		}
		branch, head, err := run.head(ctx)
		if err != nil || branch != meta.BranchRef || head != meta.HeadOID {
			return errors.New("restored Git HEAD does not match the archive")
		}
		return restoreGitWorktree(ctx, source, dir, meta.Files)
	})
}

func (a gitArchive) validate(policy Policy) error {
	if (a.ObjectFormat != "sha1" && a.ObjectFormat != "sha256") ||
		(a.HeadOID == "" && a.BranchRef == "") || (a.HeadOID != "" && !validOID(a.HeadOID, a.ObjectFormat)) ||
		(a.BranchRef != "" && (!strings.HasPrefix(a.BranchRef, "refs/heads/") || strings.IndexFunc(a.BranchRef, unicode.IsControl) >= 0)) ||
		len(a.Index) > 3*maxFiles {
		return errors.New("invalid Git archive metadata")
	}
	lastPath, lastStage := "", -1
	for _, entry := range a.Index {
		if !validPath(entry.Path) || policy.ignored(entry.Path) != "" || path.Base(entry.Path) == ".gitmodules" || !validOID(entry.OID, a.ObjectFormat) ||
			entry.Stage < 0 || entry.Stage > 3 || entry.Path < lastPath ||
			(entry.Path == lastPath && (lastStage == 0 || entry.Stage <= lastStage)) {
			return errors.New("invalid, disallowed, or unordered Git index entry")
		}
		switch entry.Mode {
		case "100644", "100755", "120000":
		default:
			return errors.New("Git archive requires ordinary files or symlinks")
		}
		lastPath, lastStage = entry.Path, entry.Stage
	}
	var size int64
	for _, file := range a.Files {
		if policy.ignored(file.Path) != "" || path.Base(file.Path) == ".gitmodules" {
			return errors.New("worktree manifest contains a disallowed path")
		}
		if file.Size < 0 || file.Size > maxReconstructedBytes-size {
			return errors.New("worktree archive exceeds the reconstruction size limit")
		}
		size += file.Size
	}
	return platform.ValidateSourceManifest(a.Files)
}

func gitArchiveObjects(ctx context.Context, run gitReader, meta gitArchive, policy Policy) ([]string, error) {
	objects := map[string]bool{}
	if meta.HeadOID != "" {
		commits, err := run.read(ctx, nil, "rev-list", "--max-count=10001", meta.HeadOID)
		if err != nil {
			return nil, err
		}
		rows := strings.Split(gitLine(commits), "\n")
		if len(rows) > 10000 {
			return nil, errors.New("Git history exceeds the offline archive commit limit")
		}
		for _, commit := range rows {
			if !validOID(commit, meta.ObjectFormat) {
				return nil, errors.New("malformed revision traversal")
			}
			tree, err := run.read(ctx, nil, "ls-tree", "-r", "-z", commit)
			if err != nil {
				return nil, err
			}
			for _, row := range nulFields(tree) {
				id, name, _ := bytes.Cut(row, []byte{'\t'})
				if !validPath(string(name)) || policy.ignored(string(name)) != "" || path.Base(string(name)) == ".gitmodules" ||
					bytes.HasPrefix(id, []byte("160000 commit ")) {
					return nil, errors.New("Git history contains excluded paths or submodule references")
				}
			}
		}
		raw, err := run.read(ctx, nil, "rev-list", "--objects", "--no-object-names", meta.HeadOID)
		if err != nil {
			return nil, err
		}
		for oid := range strings.SplitSeq(gitLine(raw), "\n") {
			if !validOID(oid, meta.ObjectFormat) {
				return nil, errors.New("malformed Git object ID")
			}
			objects[oid] = true
		}
	}
	for _, entry := range meta.Index {
		objects[entry.OID] = true
	}
	if len(objects) > maxPackedObjects {
		return nil, errors.New("Git object count exceeds the archive limit")
	}
	ids := make([]string, 0, len(objects))
	for oid := range objects {
		ids = append(ids, oid)
	}
	slices.Sort(ids)
	return ids, nil
}

func installPack(ctx context.Context, source *os.Root, run gitReader, meta gitArchive) error {
	if !validOID(meta.PackDigest, "sha256") || meta.PackSize < 12 || meta.PackSize > maxPackBytes {
		return errors.New("invalid Git pack metadata")
	}
	info, err := source.Lstat("objects.pack")
	if err != nil || info.Size() != meta.PackSize {
		return errors.New("Git pack size does not match the archive manifest")
	}
	file, err := openRegular(source, "objects.pack", info)
	if err != nil {
		return err
	}
	defer file.Close()
	var header [12]byte
	if _, err := io.ReadFull(file, header[:]); err != nil || string(header[:4]) != "PACK" ||
		binary.BigEndian.Uint32(header[8:12]) > maxPackedObjects {
		return errors.New("invalid or oversized Git pack")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	digest := sha256.New()
	reader := io.TeeReader(io.LimitReader(file, meta.PackSize), digest)
	if _, err := run.read(ctx, reader, "index-pack", "--stdin", "--strict", "--threads=1",
		"--max-input-size="+strconv.Itoa(maxPackBytes)); err != nil {
		return err
	}
	if meta.PackDigest != hex.EncodeToString(digest.Sum(nil)) {
		return errors.New("Git pack digest does not match the archive manifest")
	}
	return nil
}

func verifyReceivedObjects(ctx context.Context, run gitReader, expected []string, index []GitIndexEntry) error {
	raw, err := run.read(ctx, nil, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)")
	if err != nil {
		return err
	}
	var current []string
	if len(raw) != 0 {
		current = strings.Split(gitLine(raw), "\n")
	}
	slices.Sort(current)
	if !slices.Equal(current, expected) {
		return errors.New("Git pack contains unexpected or missing objects")
	}
	return verifyGitObjectTypes(ctx, run, expected, index)
}

func verifyGitObjectTypes(ctx context.Context, run gitReader, objects []string, index []GitIndexEntry) error {
	raw, err := run.read(ctx, strings.NewReader(strings.Join(objects, "\n")), "cat-file",
		"--batch-check=%(objectname) %(objecttype) %(objectsize)")
	if err != nil {
		return err
	}
	types := make(map[string]string, len(objects))
	smallBlobs := []string{}
	var totalSize int64
	if len(raw) != 0 {
		for row := range strings.SplitSeq(gitLine(raw), "\n") {
			fields := strings.Fields(row)
			if len(fields) != 3 {
				return errors.New("Git object is missing or cannot be described")
			}
			objectSize, err := strconv.ParseInt(fields[2], 10, 64)
			if err != nil || objectSize < 0 || objectSize > maxReconstructedBytes-totalSize {
				return errors.New("Git objects exceed the reconstruction size limit")
			}
			totalSize += objectSize
			types[fields[0]] = fields[1]
			if fields[1] == "blob" && objectSize >= int64(len(lfsPointerPrefix)) && objectSize <= 1024 {
				smallBlobs = append(smallBlobs, fields[0])
			}
		}
	}
	if len(types) != len(objects) {
		return errors.New("Git object metadata is incomplete")
	}
	for _, file := range index {
		if types[file.OID] != "blob" {
			return errors.New("Git index entries must reference blobs")
		}
	}
	for batch := range slices.Chunk(smallBlobs, 4096) {
		blobs, err := run.read(ctx, strings.NewReader(strings.Join(batch, "\n")), "cat-file", "--batch")
		if err != nil {
			return err
		}
		for _, oid := range batch {
			header, body, found := bytes.Cut(blobs, []byte{'\n'})
			fields := bytes.Fields(header)
			if !found || len(fields) != 3 || string(fields[0]) != oid || string(fields[1]) != "blob" {
				return errors.New("invalid Git blob metadata")
			}
			size, err := strconv.Atoi(string(fields[2]))
			if err != nil || size < 0 || size >= len(body) || body[size] != '\n' {
				return errors.New("incomplete Git blob content")
			}
			if isLFSPointer(body[:size]) {
				return errors.New("Git LFS requires an explicit content import")
			}
			blobs = body[size+1:]
		}
	}
	return nil
}

func isLFSPointer(data []byte) bool {
	return len(data) <= 1024 && bytes.HasPrefix(data, []byte(lfsPointerPrefix))
}

func restoreGitWorktree(ctx context.Context, source, destination *os.Root, files []platform.File) error {
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := destination.MkdirAll(path.Dir(file.Path), 0700); err != nil {
			return err
		}
		if file.LinkTarget != "" {
			if err := destination.Symlink(file.LinkTarget, file.Path); err != nil {
				return err
			}
			continue
		}
		output, err := destination.OpenFile(file.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		err = restoreGitFile(source, output, file)
		if err == nil {
			err = output.Chmod(fs.FileMode(file.Mode))
		}
		if closeErr := output.Close(); err != nil || closeErr != nil {
			return fmt.Errorf("restore %q: %w", file.Path, errors.Join(err, closeErr))
		}
	}
	return nil
}

func restoreGitFile(source *os.Root, target io.Writer, file platform.File) error {
	refs := file.Chunks
	if len(refs) == 0 {
		refs = []platform.ObjectRef{{SHA256: file.SHA256, Size: file.Size}}
	}
	full := sha256.New()
	for _, ref := range refs {
		name := "content/" + ref.SHA256
		info, err := source.Lstat(name)
		if err != nil || info.Size() != ref.Size {
			return errors.New("archive content is missing or has the wrong size")
		}
		part, err := openRegular(source, name, info)
		if err != nil {
			return err
		}
		var reader io.Reader = part
		if len(refs) == 1 && ref.Size <= 1024 {
			data, err := io.ReadAll(io.LimitReader(part, ref.Size+1))
			if err != nil || isLFSPointer(data) {
				part.Close()
				return errors.New("unreadable content or unresolved Git LFS pointer")
			}
			reader = bytes.NewReader(data)
		}
		digest := sha256.New()
		n, err := io.Copy(io.MultiWriter(target, digest, full), io.LimitReader(reader, ref.Size+1))
		if closeErr := part.Close(); err != nil || closeErr != nil {
			return errors.Join(err, closeErr)
		}
		if n != ref.Size || hex.EncodeToString(digest.Sum(nil)) != ref.SHA256 {
			return errors.New("archive content does not match its digest")
		}
	}
	if hex.EncodeToString(full.Sum(nil)) != file.SHA256 {
		return errors.New("reconstructed Git worktree file does not match its digest")
	}
	return nil
}

type boundedWriter struct {
	sink    io.Writer
	size    int64
	ceiling int64
}

func (w *boundedWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.ceiling-w.size {
		return 0, errors.New("Git pack exceeds the offline archive size limit")
	}
	n, err := w.sink.Write(data)
	w.size += int64(n)
	return n, err
}

func preparePrivateDirectory(destination string, build func(*os.Root) error) error {
	if destination == "" {
		return errors.New("an explicit new destination directory is required")
	}
	parent, err := os.OpenRoot(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer parent.Close()
	name := filepath.Base(destination)
	if _, err := parent.Lstat(name); err == nil {
		return fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	staged := ".runisle-git-" + strings.ToLower(rand.Text())
	if err := parent.Mkdir(staged, 0700); err != nil {
		return err
	}
	return buildAndPublishGitDirectory(parent, staged, name, build)
}

func buildAndPublishGitDirectory(parent *os.Root, staged, name string, build func(*os.Root) error) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, parent.RemoveAll(staged))
		}
	}()
	dir, err := parent.OpenRoot(staged)
	if err != nil {
		return err
	}
	if err := errors.Join(build(dir), dir.Close()); err != nil {
		return err
	}
	return publishGitDirectory(parent, staged, name)
}
