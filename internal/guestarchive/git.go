package guestarchive

import (
	"archive/tar"
	"encoding/hex"
	"os"
	"path"
	"strings"
	"unicode"
)

const gitCoreConfig = "[core]\n\tfilemode = true\n\tbare = false\n\trepositoryformatversion = "
const gitSHA1Config = gitCoreConfig + "0\n"
const gitSHA256Config = gitCoreConfig + "1\n[extensions]\n\tobjectformat = sha256\n"
const PackedRefsHeader = "# pack-refs with: sorted\n"

func GitConfig(format string) string {
	if format == "sha256" {
		return gitSHA256Config
	}
	return gitSHA1Config
}

type workspaceGitLayout struct {
	count int
	repos map[string]map[string]bool
}

func (w *workspaceGitLayout) add(header *tar.Header) bool {
	if len(header.Name) > 4096 || header.Typeflag != tar.TypeReg || header.Mode != 0600 || w.count >= 64*6 {
		return false
	}
	base, name, exists := gitPathParts(header.Name)
	if !exists {
		return false
	}
	var maxSize int64
	switch name {
	case "HEAD", "config", "packed-refs":
		maxSize = 2048
	case "index":
		maxSize = 8 << 20
	default:
		if _, isPack := splitGitPackPath(name); !isPack {
			return false
		}
		maxSize = 8 << 20
		if path.Ext(name) == ".pack" {
			maxSize = 512 << 20
		}
	}
	if header.Size <= 0 || header.Size > maxSize {
		return false
	}
	if w.repos == nil {
		w.repos = make(map[string]map[string]bool)
	}
	files := w.repos[base]
	if files == nil {
		if len(w.repos) >= 64 {
			return false
		}
		files = make(map[string]bool)
		w.repos[base] = files
	}
	if len(files) == 6 {
		return false
	}
	files[name] = true
	w.count++
	return true
}

func gitPathParts(name string) (string, string, bool) {
	if tail, found := strings.CutPrefix(name, ".git/"); found {
		return ".git", tail, true
	}
	prefix, tail, found := strings.Cut(name, "/.git/")
	return prefix + "/.git", tail, found && validPath(prefix)
}

func splitGitPackPath(name string) (string, bool) {
	base, found := strings.CutPrefix(name, "objects/pack/pack-")
	extension := path.Ext(base)
	if !found || (extension != ".idx" && extension != ".pack") {
		return "", false
	}
	oid := strings.TrimSuffix(base, extension)
	return oid, validGitHex(oid, 40) || validGitHex(oid, 64)
}

func validGitHex(oid string, width int) bool {
	if len(oid) != width || strings.ToLower(oid) != oid {
		return false
	}
	_, err := hex.DecodeString(oid)
	return err == nil
}

func (w workspaceGitLayout) finalize(root *os.Root, uid, gid int) error {
	for gitDir, files := range w.repos {
		if len(files) != 6 || !files["HEAD"] || !files["config"] || !files["index"] || !files["packed-refs"] {
			return ErrInvalid
		}
		config, err := root.ReadFile(path.Join(gitDir, "config"))
		if err != nil {
			return err
		}
		var width int
		switch string(config) {
		case gitSHA1Config:
			width = 40
		case gitSHA256Config:
			width = 64
		default:
			return ErrInvalid
		}
		var pack string
		for name := range files {
			if oid, ok := splitGitPackPath(name); ok {
				if !validGitHex(oid, width) || (pack != "" && oid != pack) {
					return ErrInvalid
				}
				pack = oid
			}
		}
		if err := verifyGitRefs(root, gitDir, width); err != nil {
			return err
		}
		refs := path.Join(gitDir, "refs")
		if err := root.Mkdir(refs, 0700); err != nil {
			return err
		}
		if uid >= 0 {
			if err := root.Chown(refs, uid, gid); err != nil {
				return err
			}
		}
		if err := root.Chmod(gitDir, 0700); err != nil {
			return err
		}
	}
	return nil
}

func verifyGitRefs(root *os.Root, gitDir string, width int) error {
	head, err := root.ReadFile(path.Join(gitDir, "HEAD"))
	if err != nil {
		return err
	}
	refs, err := root.ReadFile(path.Join(gitDir, "packed-refs"))
	if err != nil {
		return err
	}
	value, ended := strings.CutSuffix(string(head), "\n")
	packed, expected := strings.CutPrefix(string(refs), PackedRefsHeader)
	if !ended || !expected {
		return ErrInvalid
	}
	ref, attached := strings.CutPrefix(value, "ref: ")
	if !attached {
		if packed == "" && validGitHex(value, width) {
			return nil
		}
		return ErrInvalid
	}
	if branch, found := strings.CutPrefix(ref, "refs/heads/"); !found || branch == "" || strings.Contains(ref, "..") ||
		strings.ContainsAny(ref, "~^:?*[\\") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, ".") ||
		strings.IndexFunc(ref, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return ErrInvalid
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return ErrInvalid
		}
	}
	if packed != "" {
		oid, name, cut := strings.Cut(packed, " ")
		if !cut || name != ref+"\n" || !validGitHex(oid, width) {
			return ErrInvalid
		}
	}
	return nil
}
