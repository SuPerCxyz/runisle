package platform

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"

	"runisle/internal/guestarchive"
	"runisle/internal/runtime"
)

type checkpointGitEntry struct {
	index int
	pack  bool
}

func (s *Service) checkpointGitSources(ctx context.Context, provider runtime.Provider, actor Actor, w workspaceRecord) ([]GitRepositoryRevision, error) {
	if provider.Kind() != runtime.NativeKind {
		if len(w.Git) != 0 {
			return nil, Unsupported("The owning runtime cannot capture this workspace's current Git checkout.")
		}
		return nil, nil
	}
	base, err := readRevision(ctx, s.pool, actor.TenantID, w.ProjectID, w.BaseRevisionID)
	if err != nil {
		return nil, err
	}
	var repositories []GitRepositoryRevision
	for _, item := range base.Items {
		if item.SourceType != "git" {
			continue
		}
		if !guestarchive.ValidGitMount(item.MountPath) {
			return nil, errSnapshotDigest
		}
		repo, err := readGitRepositoryRevision(ctx, s.pool, actor.TenantID, w.ProjectID, item)
		if err != nil {
			return nil, err
		}
		repositories = append(repositories, repo)
	}
	return repositories, nil
}

func gitCapturePaths(repositories []GitRepositoryRevision) map[string]checkpointGitEntry {
	paths := make(map[string]checkpointGitEntry, 2*len(repositories))
	for i, repo := range repositories {
		paths[guestarchive.GitCheckpointPath(repo.MountPath, guestarchive.GitCheckpointManifest)] = checkpointGitEntry{index: i}
		paths[guestarchive.GitCheckpointPath(repo.MountPath, guestarchive.GitCheckpointPack)] = checkpointGitEntry{index: i, pack: true}
	}
	return paths
}

func (entry checkpointGitEntry) read(ctx context.Context, stream io.Reader, header *tar.Header, offset int64, buffer []byte, result *checkpointCapture) error {
	if header.Typeflag != tar.TypeReg || header.Linkname != "" || header.Mode != 0600 || header.Size <= 0 {
		return guestarchive.ErrInvalid
	}
	state := &result.git[entry.index]
	if entry.pack {
		if header.Size > guestarchive.MaxGitCheckpointPack {
			return guestarchive.ErrInvalid
		}
		state.Pack = File{Path: guestarchive.GitCheckpointPack, Mode: 0600, Size: header.Size}
		if err := gatherCheckpointFile(ctx, stream, &state.Pack, offset, buffer, result.objects); err != nil {
			return err
		}
		result.packOffsets[entry.index] = offset
		return nil
	}
	if header.Size > guestarchive.MaxGitCheckpointMeta {
		return guestarchive.ErrInvalid
	}
	meta := make([]byte, header.Size)
	if _, err := io.ReadFull(stream, meta); err != nil {
		return guestarchive.ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(meta))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state.Archive); err != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) {
		return guestarchive.ErrInvalid
	}
	return nil
}

func (capture *checkpointCapture) verifyGit(ctx context.Context, input io.ReaderAt, repositories []GitRepositoryRevision) error {
	for i, base := range repositories {
		state := &capture.git[i]
		meta, pack := state.Archive, state.Pack
		if meta.ObjectFormat != base.Archive.ObjectFormat || meta.validate() != nil || len(meta.Files) != 0 ||
			pack.Size != meta.PackSize || pack.SHA256 != meta.PackDigest || !pack.valid() || capture.packOffsets[i] <= 0 {
			return guestarchive.ErrInvalid
		}
		var commits map[string]bool
		if base.Archive.HeadOID != "" {
			commits = make(map[string]bool)
		}
		_, err := inspectGitPack(ctx, io.NewSectionReader(input, capture.packOffsets[i], pack.Size), meta, func(entry gitPackEntry) {
			if commits != nil && entry.Kind == 1 {
				commits[entry.OID] = true
			}
		})
		if err != nil {
			return errors.Join(guestarchive.ErrInvalid, err)
		}
		capture.lineage[i] = commits
		state.RepositoryID, state.SourceRevision, state.Mount = base.RepositoryID, base.RevisionID, base.MountPath
		digest, err := contentDigest(meta)
		if err != nil {
			return err
		}
		state.Digest = digest
	}
	return nil
}

func (s *Service) verifyCapturedGitLineage(ctx context.Context, actor Actor, capture checkpointCapture, repositories []GitRepositoryRevision) error {
	for i, base := range repositories {
		if base.Archive.HeadOID == "" || capture.lineage[i][base.Archive.HeadOID] {
			continue
		}
		shared := false
		if len(capture.lineage[i]) != 0 {
			store, err := s.objectStore()
			if err != nil {
				return err
			}
			if err := readStoredGitPack(ctx, store, actor.TenantID, base.pack, func(reader io.Reader) error {
				_, err := inspectGitPack(ctx, reader, base.Archive, func(entry gitPackEntry) {
					shared = shared || entry.Kind == 1 && capture.lineage[i][entry.OID]
				})
				return err
			}); err != nil {
				return gitArchiveError(err)
			}
		}
		if !shared {
			return conflicts("GIT_SOURCE_MISMATCH", "The captured Git checkout has no commit in common with the pinned repository.")
		}
	}
	return nil
}

func (capture checkpointCapture) changedGit(repositories []GitRepositoryRevision) []workspaceGitState {
	changed := []workspaceGitState{}
	for i, git := range capture.git {
		base := repositories[i].Archive
		if git.Archive.HeadOID != base.HeadOID || git.Archive.BranchRef != base.BranchRef ||
			!slices.Equal(git.Archive.Index, base.Index) {
			changed = append(changed, git)
		}
	}
	return changed
}

func checkpointTrackedFiles(git []workspaceGitState) map[string]bool {
	tracked := make(map[string]bool)
	for _, state := range git {
		for _, entry := range state.Archive.Index {
			tracked[path.Join(state.Mount, entry.Path)] = true
		}
	}
	return tracked
}
