package nativeguest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"strings"

	"runisle/internal/guestarchive"
)

func (a *agent) collectCheckpointGit(ctx context.Context, mounts []string) ([]guestarchive.GitCapture, error) {
	if len(mounts) == 0 {
		return nil, nil
	}
	if len(mounts) > 64 || !a.workspaceBinding.GitMetadata {
		return nil, guestarchive.ErrInvalid
	}
	for i, mount := range mounts {
		if !guestarchive.ValidGitMount(mount) {
			return nil, guestarchive.ErrInvalid
		}
		for _, earlier := range mounts[:i] {
			if earlier == mount || earlier == "." || mount == "." ||
				strings.HasPrefix(earlier, mount+"/") || strings.HasPrefix(mount, earlier+"/") {
				return nil, guestarchive.ErrInvalid
			}
		}
		for dir := guestarchive.GitCheckpointPath(mount, ""); dir != "."; dir = path.Dir(dir) {
			info, err := a.root.Lstat(dir)
			if err != nil || !info.IsDir() {
				return nil, guestarchive.ErrInvalid
			}
		}
	}
	captures := make([]guestarchive.GitCapture, 0, len(mounts))
	for _, mount := range mounts {
		capture, err := a.collectGitMount(ctx, mount)
		if err != nil {
			closeGitCaptures(captures)
			return nil, err
		}
		captures = append(captures, capture)
	}
	return captures, nil
}

func closeGitCaptures(captures []guestarchive.GitCapture) {
	for _, capture := range captures {
		capture.Pack.Close()
	}
}

func (a *agent) collectGitMount(ctx context.Context, mount string) (capture guestarchive.GitCapture, err error) {
	name := ".runisle-import-git-" + rand.Text()
	pack, err := a.root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return capture, err
	}
	defer func() {
		if err != nil {
			pack.Close()
		}
	}()
	if err := a.root.Remove(name); err != nil {
		return capture, err
	}
	if err := os.Mkdir(groupPath, 0700); err != nil {
		a.poisoned = true
		return capture, err
	}
	defer func() {
		if cleanupErr := cleanupGroup(); cleanupErr != nil {
			a.poisoned = true
			err = errors.Join(err, cleanupErr)
		}
	}()
	group, err := configureJobGroup()
	if err != nil {
		return capture, err
	}
	defer group.Close()
	command := &Command{Executable: "/proc/self/exe", Args: []string{"checkpoint-git"}, Directory: path.Join(Workspace, mount)}
	cmd, cwd, err := restrictedCommand(ctx, command, group)
	if err != nil {
		return capture, err
	}
	defer cwd.Close()
	cmd.ExtraFiles = []*os.File{pack}
	var output gitProjectionBuffer
	cmd.Stdout, cmd.Stderr = &output, io.Discard
	if err := cmd.Run(); err != nil {
		return capture, err
	}
	if err := json.Unmarshal(output.Bytes(), &capture.GitProjection); err != nil {
		return capture, err
	}
	capture.Pack, capture.Mount = pack, mount
	return capture, nil
}

type gitProjectionBuffer struct {
	bytes.Buffer
}

func (b *gitProjectionBuffer) Write(data []byte) (int, error) {
	if len(data) > guestarchive.MaxGitCheckpointMeta-b.Len() {
		return 0, guestarchive.ErrInvalid
	}
	return b.Buffer.Write(data)
}
