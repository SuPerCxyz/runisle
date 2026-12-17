package guestarchive

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	MaxSize     = int64(32 << 30)
	maxFiles    = 10000
	stagePrefix = ".runisle-import-"
)

var (
	ErrInvalid = errors.New("invalid workspace archive")
	ErrBusy    = errors.New("workspace is already populated")
	token      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	digest     = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

type Binding struct {
	WorkspaceID   string `json:"workspace_id"`
	IncarnationID string `json:"incarnation_id"`
	Generation    int64  `json:"generation"`
	LeaseEpoch    int64  `json:"lease_epoch"`
}

func (b Binding) Valid() bool {
	return token.MatchString(b.WorkspaceID) && token.MatchString(b.IncarnationID) && b.Generation >= 0 && b.LeaseEpoch > 0
}

func (b Binding) Matches(next Binding) bool {
	return b.WorkspaceID == next.WorkspaceID && b.IncarnationID == next.IncarnationID &&
		b.LeaseEpoch == next.LeaseEpoch && b.Generation <= next.Generation
}

type Receipt struct {
	Binding
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	GitMetadata bool   `json:"git_metadata,omitempty"`
}

func (r Receipt) Valid() bool {
	return r.Binding.Valid() && r.Size >= 1024 && r.Size <= MaxSize && r.Size%512 == 0 && digest.MatchString(r.SHA256)
}

func validPath(name string) bool {
	if name == "." || len(name) > 4096 || !fs.ValidPath(name) || strings.ContainsAny(name, "\x00\\") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if strings.EqualFold(part, ".git") || strings.HasPrefix(part, stagePrefix) {
			return false
		}
	}
	return name != "lost+found" && !strings.HasPrefix(name, "lost+found/")
}

func validLinks(entries map[string]string) bool {
	for name, target := range entries {
		if target == "" {
			continue
		}
		if len(target) > 4096 || !utf8.ValidString(target) || path.IsAbs(target) || strings.ContainsAny(target, "\x00\\") {
			return false
		}
		var parts []string
		if dir := path.Dir(name); dir != "." {
			parts = strings.Split(dir, "/")
		}
		pending := strings.Split(target, "/")
		expansions := 0
		for components := 0; len(pending) > 0; components++ {
			if components >= 4096 {
				return false
			}
			part := pending[0]
			pending = pending[1:]
			switch part {
			case "", ".":
				continue
			case "..":
				if len(parts) == 0 {
					return false
				}
				parts = parts[:len(parts)-1]
				continue
			}
			parts = append(parts, part)
			next := strings.Join(parts, "/")
			if !validPath(next) {
				return false
			}
			link, found := entries[next]
			if !found {
				continue
			}
			if link == "" {
				if len(pending) != 0 {
					return false
				}
				break
			}
			expansions++
			if expansions > 40 || path.IsAbs(link) {
				return false
			}
			parts = parts[:len(parts)-1]
			pending = append(strings.Split(link, "/"), pending...)
		}
	}
	return true
}

type transferReader struct {
	context.Context
	io.Reader
}

func (r transferReader) Read(p []byte) (int, error) {
	if err := r.Context.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func Verify(ctx context.Context, receipt Receipt, source io.Reader) error {
	if !receipt.Valid() {
		return ErrInvalid
	}
	sum := sha256.New()
	if _, err := io.CopyN(sum, transferReader{ctx, source}, receipt.Size); err != nil {
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != receipt.SHA256 {
		return ErrInvalid
	}
	return nil
}

// Import consumes a checkpoint into a fresh guest filesystem. Callers must exclude concurrent writes.
func Import(ctx context.Context, root *os.Root, receipt Receipt, source io.Reader, uid, gid int) (returnErr error) {
	if !receipt.Valid() {
		return ErrInvalid
	}
	rootDir, err := root.Open(".")
	if err != nil {
		return err
	}
	names, err := rootDir.Readdirnames(2)
	if err := errors.Join(errIfNotEOF(err), rootDir.Close()); err != nil {
		return err
	}
	for _, name := range names {
		if name != "lost+found" {
			return ErrBusy
		}
	}
	stage := stagePrefix + rand.Text()
	if err := root.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, root.RemoveAll(stage)) }()
	contents, err := root.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer contents.Close()
	if err := unpack(ctx, contents, receipt, source, uid, gid); err != nil {
		return err
	}
	stageDir, err := contents.Open(".")
	if err != nil {
		return err
	}
	names, err = stageDir.Readdirnames(-1)
	if err := errors.Join(err, stageDir.Close()); err != nil {
		return err
	}
	for i, name := range names {
		if err := root.Rename(path.Join(stage, name), name); err != nil {
			for _, published := range names[:i] {
				err = errors.Join(err, root.Rename(published, path.Join(stage, published)))
			}
			return err
		}
	}
	return nil
}

func errIfNotEOF(err error) error {
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func unpack(ctx context.Context, root *os.Root, receipt Receipt, source io.Reader, uid, gid int) error {
	limit := &io.LimitedReader{R: transferReader{ctx, source}, N: receipt.Size}
	hash := sha256.New()
	input := io.TeeReader(limit, hash)
	archive := tar.NewReader(input)
	entries := make(map[string]string)
	dirs := make(map[string]struct{})
	var git workspaceGitLayout
	fileCount := 0
	var padding int64
	for {
		before := limit.N
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			if before-limit.N != padding+1024 {
				return ErrInvalid
			}
			break
		}
		if err != nil {
			return err
		}
		name := header.Name
		if _, exists := entries[name]; exists || header.Mode < 0 || header.Mode > 0777 || header.Size < 0 || header.Size > limit.N {
			return ErrInvalid
		}
		if validPath(name) {
			fileCount++
			if fileCount > maxFiles {
				return ErrInvalid
			}
		} else if !receipt.GitMetadata || !git.add(header) {
			return ErrInvalid
		}
		for key := range header.PAXRecords {
			switch key {
			case "path", "linkpath", "size":
			default:
				return ErrInvalid
			}
		}
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if _, exists := entries[parent]; exists {
				return ErrInvalid
			}
			dirs[parent] = struct{}{}
			if len(dirs) > maxFiles+git.count {
				return ErrInvalid
			}
		}
		if _, exists := dirs[name]; exists {
			return ErrInvalid
		}
		if err := root.MkdirAll(path.Dir(name), 0755); err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeReg:
			out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0600)
			if err != nil {
				return err
			}
			_, err = io.CopyN(out, archive, header.Size)
			if err == nil && uid >= 0 {
				err = out.Chown(uid, gid)
			}
			if err == nil {
				err = out.Chmod(fs.FileMode(header.Mode))
			}
			if err := errors.Join(err, out.Close()); err != nil {
				return err
			}
			entries[name] = ""
		case tar.TypeSymlink:
			if header.Size != 0 || header.Linkname == "" {
				return ErrInvalid
			}
			entries[name] = header.Linkname
		default:
			return ErrInvalid
		}
		padding = (512 - header.Size%512) % 512
	}
	// This is the exact tar produced by the control plane. Reject any trailing bytes.
	if limit.N != 0 || hex.EncodeToString(hash.Sum(nil)) != receipt.SHA256 || !validLinks(entries) {
		return ErrInvalid
	}
	if receipt.GitMetadata && (git.count == 0 || git.finalize(root, uid, gid) != nil) {
		return ErrInvalid
	}
	for name, target := range entries {
		if target == "" {
			continue
		}
		if err := root.Symlink(target, name); err != nil {
			return err
		}
		if uid >= 0 {
			if err := root.Lchown(name, uid, gid); err != nil {
				return err
			}
		}
	}
	if uid >= 0 {
		for name := range dirs {
			if err := root.Chown(name, uid, gid); err != nil {
				return err
			}
		}
	}
	return nil
}

type archiveWriter struct {
	io.Writer
	remaining int64
}

func (w *archiveWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, ErrInvalid
	}
	n, err := w.Writer.Write(p)
	w.remaining -= int64(n)
	return n, err
}

// Export only includes paths selected by the caller's workspace collection policy.
// The caller must hold quiescence for the entire operation and only commit a verified receipt.
func Export(ctx context.Context, root *os.Root, binding Binding, names []string, output io.Writer) (Receipt, error) {
	return exportFiles(ctx, root, binding, names, nil, output)
}

func exportFiles(ctx context.Context, root *os.Root, binding Binding, names []string, git []GitCapture, output io.Writer) (Receipt, error) {
	if !binding.Valid() || len(names) > maxFiles {
		return Receipt{}, ErrInvalid
	}
	entries := make(map[string]string, len(names))
	files := make(map[string]fs.FileInfo, len(names))
	for _, name := range names {
		if !validPath(name) {
			return Receipt{}, ErrInvalid
		}
		if _, exists := files[name]; exists {
			return Receipt{}, ErrInvalid
		}
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			info, err := root.Lstat(dir)
			if err != nil || !info.IsDir() {
				return Receipt{}, ErrInvalid
			}
		}
		info, err := root.Lstat(name)
		if err != nil {
			return Receipt{}, err
		}
		files[name] = info
		switch {
		case info.Mode().IsRegular():
			if info.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
				return Receipt{}, ErrInvalid
			}
			entries[name] = ""
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := root.Readlink(name)
			if err != nil {
				return Receipt{}, err
			}
			entries[name] = target
		default:
			return Receipt{}, ErrInvalid
		}
	}
	if !validLinks(entries) {
		return Receipt{}, ErrInvalid
	}
	hash := sha256.New()
	count := &archiveWriter{Writer: io.MultiWriter(output, hash), remaining: MaxSize}
	archive := tar.NewWriter(count)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return Receipt{}, err
		}
		info := files[name]
		header := tar.Header{Name: name, Mode: int64(info.Mode().Perm()), Size: info.Size(), Typeflag: tar.TypeReg}
		if target := entries[name]; target != "" {
			header.Linkname, header.Size, header.Typeflag = target, 0, tar.TypeSymlink
		}
		if err := archive.WriteHeader(&header); err != nil {
			return Receipt{}, err
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		input, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if err != nil {
			return Receipt{}, err
		}
		current, err := input.Stat()
		if err != nil || !os.SameFile(current, info) || current.Size() != info.Size() {
			input.Close()
			return Receipt{}, ErrInvalid
		}
		_, err = io.CopyN(archive, transferReader{ctx, input}, info.Size())
		if err := errors.Join(err, input.Close()); err != nil {
			return Receipt{}, err
		}
	}
	if err := writeCheckpointGit(ctx, archive, git); err != nil {
		return Receipt{}, err
	}
	if err := archive.Close(); err != nil {
		return Receipt{}, err
	}
	return Receipt{Binding: binding, Size: MaxSize - count.remaining, SHA256: hex.EncodeToString(hash.Sum(nil)), GitMetadata: len(git) > 0}, nil
}
