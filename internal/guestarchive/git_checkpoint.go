package guestarchive

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"strings"
)

const (
	GitCheckpointManifest = "runisle-checkpoint.json"
	GitCheckpointPack     = "objects.pack"
	MaxGitCheckpointMeta  = 16 << 20
	MaxGitCheckpointPack  = 512 << 20
)

// GitProjection is returned by the unprivileged Git collector. The selected
// pack is streamed separately and never includes Git configuration or hooks.
type GitProjection struct {
	Manifest json.RawMessage `json:"manifest"`
	Visible  []string        `json:"visible"`
	Tracked  []string        `json:"tracked"`
}

type GitCapture struct {
	GitProjection
	Mount string
	Pack  *os.File
}

func ValidGitMount(mount string) bool {
	return mount == "." || CheckpointPath(mount)
}

func GitCheckpointPath(mount, name string) string {
	return path.Join(mount, ".git", name)
}

func gitCapturesFit(mounts []string, git []GitCapture) bool {
	if len(mounts) != len(git) || len(mounts) > 64 {
		return false
	}
	for i, mount := range mounts {
		if !ValidGitMount(mount) || git[i].Mount != mount || git[i].Pack == nil ||
			len(git[i].Manifest) == 0 || len(git[i].Manifest) > MaxGitCheckpointMeta {
			return false
		}
		for _, earlier := range mounts[:i] {
			if mount == earlier || mount == "." || earlier == "." ||
				strings.HasPrefix(mount, earlier+"/") || strings.HasPrefix(earlier, mount+"/") {
				return false
			}
		}
	}
	return true
}

func writeCheckpointGit(ctx context.Context, archive *tar.Writer, captures []GitCapture) error {
	for _, git := range captures {
		stat, err := git.Pack.Stat()
		if err != nil || !stat.Mode().IsRegular() || stat.Size() <= 0 || stat.Size() > MaxGitCheckpointPack {
			return errors.Join(ErrInvalid, err)
		}
		header := tar.Header{Name: GitCheckpointPath(git.Mount, GitCheckpointPack), Mode: 0600, Size: stat.Size(), Typeflag: tar.TypeReg}
		if err := archive.WriteHeader(&header); err != nil {
			return err
		}
		if _, err := io.CopyN(archive, transferReader{ctx, io.NewSectionReader(git.Pack, 0, stat.Size())}, stat.Size()); err != nil {
			return err
		}
		header.Name, header.Size = GitCheckpointPath(git.Mount, GitCheckpointManifest), int64(len(git.Manifest))
		if err := archive.WriteHeader(&header); err != nil {
			return err
		}
		if _, err := archive.Write(git.Manifest); err != nil {
			return err
		}
	}
	return nil
}
