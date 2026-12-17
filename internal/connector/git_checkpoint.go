package connector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"slices"

	"runisle/internal/guestarchive"
	"runisle/internal/platform"
)

// CollectGitCheckpoint packages the current checkout and index without reading
// the remote, copying repository configuration or including other refs.
func CollectGitCheckpoint(ctx context.Context, source string, pack io.Writer) (guestarchive.GitProjection, error) {
	var projection guestarchive.GitProjection
	root, err := openDirectory(source)
	if err != nil {
		return projection, err
	}
	defer root.Close()
	for _, marker := range []string{".git/shallow", ".git/info/sparse-checkout"} {
		if _, err := root.Lstat(marker); !errors.Is(err, fs.ErrNotExist) {
			return projection, errors.New("an offline Git checkpoint requires a complete checkout")
		}
	}
	policy := Policy{}
	git, err := inspectGit(ctx, root, policy)
	if err != nil || git == nil {
		return projection, errors.Join(errors.New("the fixed mount has no supported Git repository"), err)
	}
	meta := gitArchive{ObjectFormat: git.snapshot.ObjectFormat, HeadOID: git.snapshot.HeadOID,
		BranchRef: git.snapshot.BranchRef, Index: git.snapshot.Index, Files: []platform.File{}}
	if err := meta.validate(policy); err != nil {
		return projection, err
	}
	objects, err := gitArchiveObjects(ctx, git.run, meta, policy)
	if err != nil {
		return projection, err
	}
	if err := verifyGitObjectTypes(ctx, git.run, objects, meta.Index); err != nil {
		return projection, err
	}
	digest := sha256.New()
	written := &boundedWriter{sink: io.MultiWriter(pack, digest), ceiling: maxPackBytes}
	if err := writeGitArchivePack(ctx, git.run, objects, written); err != nil {
		return projection, err
	}
	if err := git.verify(ctx); err != nil {
		return projection, err
	}
	meta.PackDigest, meta.PackSize = hex.EncodeToString(digest.Sum(nil)), written.size
	projection.Manifest, err = json.Marshal(meta)
	projection.Visible = slices.Sorted(maps.Keys(git.visible))
	for _, entry := range meta.Index {
		projection.Tracked = append(projection.Tracked, entry.Path)
	}
	return projection, err
}

