package platform

import (
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

func (s *Service) prepareGitExport(ctx context.Context, actor Actor, w workspaceRecord, input WorkspaceExportRequest, store *objectAccess) (*PreparedWorkspaceArchive, error) {
	project := w.ProjectID
	var captured *workspaceGitState
	if input.Format == "git_bundle" && input.Checkpoint != "" {
		checkpoint, err := readCheckpoint(ctx, s.pool, actor, w, input.Checkpoint)
		if err != nil {
			return nil, err
		}
		for i := range checkpoint.Git {
			if checkpoint.Git[i].RepositoryID == input.Repository {
				captured = &checkpoint.Git[i]
				break
			}
		}
		if captured == nil {
			return nil, errSnapshotDigest
		}
		input.Revision = checkpoint.BaseRevisionID
	}
	base, err := s.GetGitRepositoryRevision(ctx, actor, project, input.Revision, input.Repository)
	if err != nil {
		return nil, err
	}
	if captured != nil {
		base, err = captured.revision(base.RevisionItem)
		if err != nil {
			return nil, err
		}
	}
	digest, err := contentDigest(base.Archive)
	if err != nil || digest != base.Digest || base.Archive.validate() != nil {
		return nil, errSnapshotDigest
	}
	read := func(file File, output io.Writer) error { return store.readFile(ctx, actor.TenantID, file, output) }
	if input.Format == "git_bundle" {
		return s.prepareGitBundle(ctx, actor, project, base, read)
	}
	before, err := loadRevisionItemFiles(ctx, s.pool, actor.TenantID, project, base.RevisionItem)
	if err != nil {
		return nil, err
	}
	after := before
	if input.Checkpoint != "" {
		c, err := readCheckpoint(ctx, s.pool, actor, w, input.Checkpoint)
		if err != nil {
			return nil, err
		}
		target, err := s.GetGitRepositoryRevision(ctx, actor, project, c.BaseRevisionID, input.Repository)
		if err != nil {
			return nil, err
		}
		if target.Archive.ObjectFormat != base.Archive.ObjectFormat {
			return nil, conflicts("GIT_OBJECT_FORMAT_MISMATCH", "Both Git patch inputs must use the same Git object format.")
		}
		files, err := s.workspaceExportFiles(ctx, actor, w, input.Checkpoint, "")
		if err != nil {
			return nil, err
		}
		after = scopedGitExportFiles(files, target.MountPath)
	}
	if err := ValidateSourceManifest(before); err != nil {
		return nil, err
	}
	if err := ValidateSourceManifest(after); err != nil {
		return nil, err
	}
	if err := verifyManifestReferences(ctx, s.pool, actor.TenantID, project, before); err != nil {
		return nil, err
	}
	changes, size := gitPatchChanges(before, after)
	if size > maxFileSize {
		return nil, workspaceExportSizeError()
	}
	reservation, err := s.reserveArchiveTransfer(ctx, actor, size)
	if err != nil {
		return nil, err
	}
	idLen := gitObjectLength(base.Archive.ObjectFormat)
	return stageWorkspaceOutput(ctx, reservation, digest, func(out io.Writer) error {
		for _, change := range changes {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := writeGitFilePatch(out, change, idLen, read); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) prepareGitBundle(ctx context.Context, actor Actor, project string, base GitRepositoryRevision,
	read func(File, io.Writer) error) (*PreparedWorkspaceArchive, error) {
	meta := base.Archive
	if meta.HeadOID == "" {
		return nil, conflicts("GIT_UNBORN", "The source has no commit to reference in a Git bundle.")
	}
	if base.pack.Path != "objects.pack" || base.pack.Size != meta.PackSize || base.pack.SHA256 != meta.PackDigest {
		return nil, errSnapshotDigest
	}
	if err := verifyManifestReferences(ctx, s.pool, actor.TenantID, project, []File{base.pack}); err != nil {
		return nil, err
	}
	ref := meta.BranchRef
	if ref == "" {
		ref = "HEAD"
	}
	header := "# v2 git bundle\n"
	if meta.ObjectFormat == "sha256" {
		header = "# v3 git bundle\n@object-format=sha256\n"
	}
	header += meta.HeadOID + " " + ref + "\n\n"
	reservation, err := s.reserveArchiveTransfer(ctx, actor, int64(len(header))+base.pack.Size)
	if err != nil {
		return nil, err
	}
	return stageWorkspaceOutput(ctx, reservation, base.Digest, func(out io.Writer) error {
		if _, err := io.WriteString(out, header); err != nil {
			return err
		}
		return read(base.pack, out)
	})
}

func scopedGitExportFiles(files []File, mount string) []File {
	if mount == "." {
		return files
	}
	result := make([]File, 0)
	for _, file := range files {
		if name, found := strings.CutPrefix(file.Path, mount+"/"); found {
			file.Path = name
			result = append(result, file)
		}
	}
	return result
}

type gitFilePatch struct {
	name string
	old  File
	next File
}

func gitPatchChanges(before, after []File) ([]gitFilePatch, int64) {
	old, next := fileIndex(before), fileIndex(after)
	paths := make(map[string]struct{}, len(old)+len(next))
	for name := range maps.Keys(old) {
		paths[name] = struct{}{}
	}
	for name := range maps.Keys(next) {
		paths[name] = struct{}{}
	}
	changes := make([]gitFilePatch, 0)
	size := int64(1024)
	for _, name := range slices.Sorted(maps.Keys(paths)) {
		a, b := old[name], next[name]
		if sameGitContents(a, b) && gitFileMode(a) == gitFileMode(b) {
			continue
		}
		size += 2*(gitFileSize(a)+gitFileSize(b)) + int64(16*len(name)+4096)
		if size > maxFileSize {
			return nil, size
		}
		if a.Path != "" && b.Path != "" && (a.LinkTarget == "") != (b.LinkTarget == "") {
			changes = append(changes, gitFilePatch{name: name, old: a}, gitFilePatch{name: name, next: b})
			continue
		}
		changes = append(changes, gitFilePatch{name: name, old: a, next: b})
	}
	return changes, size
}

func gitFileMode(file File) string {
	switch {
	case file.Path == "":
		return ""
	case file.LinkTarget != "":
		return "120000"
	case file.Mode&0100 != 0:
		return "100755"
	default:
		return "100644"
	}
}

func gitFileSize(file File) int64 {
	if file.LinkTarget != "" {
		return int64(len(file.LinkTarget))
	}
	return file.Size
}

func sameGitContents(a, b File) bool {
	return (a.Path == "") == (b.Path == "") && a.SHA256 == b.SHA256 && a.LinkTarget == b.LinkTarget
}

func writeGitFilePatch(out io.Writer, change gitFilePatch, idLen int, read func(File, io.Writer) error) error {
	old, next := change.old, change.next
	oldMode, nextMode := gitFileMode(old), gitFileMode(next)
	header := "diff --git " + quoteGitPatchPath("a/"+change.name) + " " + quoteGitPatchPath("b/"+change.name) + "\n"
	switch {
	case oldMode == "":
		header += "new file mode " + nextMode + "\n"
	case nextMode == "":
		header += "deleted file mode " + oldMode + "\n"
	case oldMode != nextMode:
		header += "old mode " + oldMode + "\nnew mode " + nextMode + "\n"
	}
	if sameGitContents(old, next) {
		_, err := io.WriteString(out, header)
		return err
	}
	oldID, err := gitPatchBlobID(old, idLen, read)
	if err != nil {
		return err
	}
	nextID, err := gitPatchBlobID(next, idLen, read)
	if err != nil {
		return err
	}
	header += "index " + oldID + ".." + nextID
	if oldMode == nextMode {
		header += " " + oldMode
	}
	if _, err := io.WriteString(out, header+"\nGIT binary patch\n"); err != nil {
		return err
	}
	if err := writeGitLiteral(out, next, read); err != nil {
		return err
	}
	return writeGitLiteral(out, old, read)
}

func quoteGitPatchPath(name string) string {
	var result strings.Builder
	result.WriteByte('"')
	for i := 0; i < len(name); i++ {
		b := name[i]
		switch {
		case b == '"' || b == '\\':
			result.WriteByte('\\')
			result.WriteByte(b)
		case b < 32 || b > 126:
			result.WriteString(fmt.Sprintf("\\%03o", b))
		default:
			result.WriteByte(b)
		}
	}
	result.WriteByte('"')
	return result.String()
}

func gitPatchBlobID(file File, idLen int, read func(File, io.Writer) error) (string, error) {
	if file.Path == "" {
		return strings.Repeat("0", idLen*2), nil
	}
	sum := newGitHash(idLen)
	if _, err := fmt.Fprintf(sum, "blob %d\x00", gitFileSize(file)); err != nil {
		return "", err
	}
	if err := writeGitPatchContents(file, sum, read); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func writeGitPatchContents(file File, out io.Writer, read func(File, io.Writer) error) error {
	if file.Path == "" {
		return nil
	}
	if file.LinkTarget != "" {
		_, err := io.WriteString(out, file.LinkTarget)
		return err
	}
	return read(file, out)
}

func writeGitLiteral(out io.Writer, file File, read func(File, io.Writer) error) error {
	if _, err := fmt.Fprintf(out, "literal %d\n", gitFileSize(file)); err != nil {
		return err
	}
	encoded := &gitPatchBase85{out: out}
	stream := zlib.NewWriter(encoded)
	if err := writeGitPatchContents(file, stream, read); err != nil {
		return err
	}
	if err := stream.Close(); err != nil {
		return err
	}
	if err := encoded.flush(); err != nil {
		return err
	}
	_, err := io.WriteString(out, "\n")
	return err
}

const gitPatchAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz!#$%&()*+-;<=>?@^_`{|}~"

type gitPatchBase85 struct {
	out   io.Writer
	buf   [52]byte
	count int
}

func (writer *gitPatchBase85) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		copied := copy(writer.buf[writer.count:], p)
		writer.count += copied
		total += copied
		p = p[copied:]
		if writer.count == len(writer.buf) {
			if err := writer.flush(); err != nil {
				return total, err
			}
		}
	}
	return total, nil
}

func (writer *gitPatchBase85) flush() error {
	n := writer.count
	if n == 0 {
		return nil
	}
	clear(writer.buf[n:])
	var encoded [67]byte
	encoded[0] = " ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"[n]
	i := 1
	for offset := 0; offset < n; offset += 4 {
		word := binary.BigEndian.Uint32(writer.buf[offset : offset+4])
		for digit := 4; digit >= 0; digit-- {
			encoded[i+digit] = gitPatchAlphabet[word%85]
			word /= 85
		}
		i += 5
	}
	encoded[i] = '\n'
	writer.count = 0
	_, err := writer.out.Write(encoded[:i+1])
	return err
}
