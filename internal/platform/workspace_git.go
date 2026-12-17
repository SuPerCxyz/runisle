package platform

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestarchive"
)

type workspaceGitState struct {
	RepositoryID   string             `json:"repository_id"`
	SourceRevision string             `json:"source_revision_id"`
	Mount          string             `json:"mount_path"`
	Archive        GitArchiveManifest `json:"archive"`
	Pack           File               `json:"pack"`
	Digest         string             `json:"archive_digest"`
}

func (state workspaceGitState) matches(item RevisionItem) bool {
	return item.SourceType == "git" && state.Mount == item.MountPath &&
		state.RepositoryID == item.RepositoryID && state.SourceRevision == item.RevisionID
}

func (state workspaceGitState) revision(item RevisionItem) (GitRepositoryRevision, error) {
	if !state.matches(item) {
		return GitRepositoryRevision{}, errSnapshotDigest
	}
	return GitRepositoryRevision{RevisionItem: item, Archive: state.Archive, Digest: state.Digest, pack: state.Pack}, nil
}

func sameWorkspaceGit(a, b []workspaceGitState) bool {
	return slices.EqualFunc(a, b, func(a, b workspaceGitState) bool {
		return a.RepositoryID == b.RepositoryID && a.SourceRevision == b.SourceRevision &&
			a.Mount == b.Mount && a.Digest == b.Digest
	})
}

func assignRestoredGit(ctx context.Context, tx pgx.Tx, actor Actor, w *workspaceRecord, git []workspaceGitState) error {
	if len(w.Git) == 0 && len(git) == 0 {
		return nil
	}
	for _, state := range git {
		if err := verifyManifestReferences(ctx, tx, actor.TenantID, w.ProjectID, []File{state.Pack}); err != nil {
			return gitArchiveError(err)
		}
	}
	_, err := tx.Exec(ctx, `UPDATE workspaces SET git_state=COALESCE($3::jsonb,'[]') WHERE tenant_id=$1 AND id=$2`, actor.TenantID, w.ID, git)
	if err == nil {
		w.Git = git
	}
	return err
}

type workspaceGitFiles struct {
	files     []File
	generated map[string][]byte
}

func (s *Service) prepareWorkspaceGit(ctx context.Context, actor Actor, checkpoint Checkpoint, store *objectAccess) (workspaceGitFiles, error) {
	return inspectWorkspaceGit(ctx, s.pool, actor, checkpoint, store, nil)
}

// 仅做恢复性校验时应用传输预算，复用真实导入路径验证 Git 图和对象。
func inspectWorkspaceGit(ctx context.Context, source inventorySource, actor Actor, checkpoint Checkpoint, store *objectAccess, account func(File) error) (workspaceGitFiles, error) {
	var metadata workspaceGitFiles
	remaining := int64(maxRecoveryCheckBytes)
	base, err := readRevision(ctx, source, actor.TenantID, checkpoint.ProjectID, checkpoint.BaseRevisionID)
	if err != nil {
		return metadata, err
	}
	used := make(map[string]bool)
	for _, item := range base.Items {
		if item.SourceType != "git" {
			continue
		}
		if item.MountPath != "." && !allowedGitPath(item.MountPath) {
			return metadata, errSnapshotDigest
		}
		var revision GitRepositoryRevision
		if i := slices.IndexFunc(checkpoint.Git, func(state workspaceGitState) bool { return state.matches(item) }); i >= 0 {
			revision, err = checkpoint.Git[i].revision(item)
			used[item.RepositoryID] = true
		} else {
			revision, err = readGitRepositoryRevision(ctx, source, actor.TenantID, checkpoint.ProjectID, item)
		}
		if err != nil {
			return metadata, err
		}
		digest, err := contentDigest(revision.Archive)
		if err != nil {
			return metadata, err
		}
		if digest != revision.Digest || revision.Archive.validate() != nil || revision.pack.SHA256 != revision.Archive.PackDigest ||
			revision.pack.Path != "objects.pack" || revision.pack.Size != revision.Archive.PackSize || revision.pack.LinkTarget != "" {
			return metadata, errSnapshotDigest
		}
		if account != nil {
			if err := account(revision.pack); err != nil {
				return metadata, err
			}
		}
		if err := verifyManifestReferences(ctx, source, actor.TenantID, checkpoint.ProjectID, []File{revision.pack}); err != nil {
			return metadata, err
		}
		var index []byte
		var packID string
		if err := readStoredGitPack(ctx, store, actor.TenantID, revision.pack, func(pack io.Reader) error {
			if account != nil {
				_, err := inspectGitObjectsBounded(ctx, pack, revision.Archive, nil, &remaining)
				return err
			}
			var err error
			index, packID, err = workspacePackIndex(ctx, pack, revision.Archive)
			return err
		}); err != nil {
			return metadata, gitArchiveError(err)
		}
		if account == nil {
			metadata.add(revision, index, packID)
		}
	}
	if len(used) != len(checkpoint.Git) {
		return workspaceGitFiles{}, errSnapshotDigest
	}
	return metadata, nil
}

func (m *workspaceGitFiles) add(revision GitRepositoryRevision, packIndex []byte, packID string) {
	base := path.Join(revision.MountPath, ".git")
	stem := path.Join("objects", "pack", "pack-"+packID)
	pack := revision.pack
	pack.Path, pack.Mode = path.Join(base, stem+".pack"), 0600
	m.files = append(m.files, pack)
	meta := revision.Archive
	head, refs := meta.HeadOID, guestarchive.PackedRefsHeader
	if meta.BranchRef != "" {
		head = "ref: " + meta.BranchRef
		if meta.HeadOID != "" {
			refs += meta.HeadOID + " " + meta.BranchRef + "\n"
		}
	}
	if m.generated == nil {
		m.generated = make(map[string][]byte)
	}
	for name, data := range map[string][]byte{
		"HEAD":        []byte(head + "\n"),
		"config":      []byte(guestarchive.GitConfig(meta.ObjectFormat)),
		"index":       workspaceGitIndex(meta),
		"packed-refs": []byte(refs),
		stem + ".idx": packIndex,
	} {
		file := File{Path: path.Join(base, name), Size: int64(len(data)), Mode: 0600}
		m.files = append(m.files, file)
		m.generated[file.Path] = data
	}
}

func workspaceGitIndex(meta GitArchiveManifest) []byte {
	hashBytes := gitObjectLength(meta.ObjectFormat)
	index := append([]byte("DIRC"), 0, 0, 0, 2)
	index = binary.BigEndian.AppendUint32(index, uint32(len(meta.Index)))
	for _, entry := range meta.Index {
		start := len(index)
		// A synthetic stat cache requires Git to compare the real worktree after the first restore.
		index = append(index, make([]byte, 24)...)
		mode, _ := strconv.ParseUint(entry.Mode, 8, 32)
		index = binary.BigEndian.AppendUint32(index, uint32(mode))
		index = append(index, make([]byte, 12)...)
		index, _ = hex.AppendDecode(index, []byte(entry.OID))
		flags := uint16(min(4095, len(entry.Path))) | uint16(entry.Stage)<<12
		index = binary.BigEndian.AppendUint16(index, flags)
		index = append(append(index, entry.Path...), 0)
		if remainder := (len(index) - start) % 8; remainder != 0 {
			index = append(index, make([]byte, 8-remainder)...)
		}
	}
	digest := newGitHash(hashBytes)
	_, _ = digest.Write(index)
	return digest.Sum(index)
}

func workspacePackIndex(ctx context.Context, pack io.Reader, meta GitArchiveManifest) ([]byte, string, error) {
	entries := make([]gitPackEntry, 0)
	checksum, err := inspectGitPack(ctx, pack, meta, func(entry gitPackEntry) {
		entries = append(entries, entry)
	})
	if err != nil {
		return nil, "", err
	}
	slices.SortFunc(entries, func(a, b gitPackEntry) int { return strings.Compare(a.OID, b.OID) })
	index := []byte{0xff, 't', 'O', 'c', 0, 0, 0, 2}
	var fanout [256]uint32
	for _, entry := range entries {
		prefix, _ := strconv.ParseUint(entry.OID[:2], 16, 8)
		fanout[prefix]++
	}
	var count uint32
	for _, total := range fanout {
		count += total
		index = binary.BigEndian.AppendUint32(index, count)
	}
	for _, entry := range entries {
		index, _ = hex.AppendDecode(index, []byte(entry.OID))
	}
	for _, entry := range entries {
		index = binary.BigEndian.AppendUint32(index, entry.CRC32)
	}
	for _, entry := range entries {
		// Accepted workspace packs are bounded below the 2 GiB large-offset threshold.
		index = binary.BigEndian.AppendUint32(index, uint32(entry.Start))
	}
	index = append(index, checksum...)
	digest := newGitHash(len(checksum))
	_, _ = digest.Write(index)
	return digest.Sum(index), hex.EncodeToString(checksum), nil
}
