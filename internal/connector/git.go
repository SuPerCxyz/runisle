package connector

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type GitRemote struct {
	Name             string   `json:"name"`
	FetchURLs        []string `json:"fetch_urls"`
	PushURLs         []string `json:"push_urls"`
	OmittedEndpoints int      `json:"omitted_endpoints"`
}

type GitIndexEntry struct {
	Path  string `json:"path"`
	Mode  string `json:"mode"`
	OID   string `json:"oid"`
	Stage int    `json:"stage"`
}

type GitSnapshot struct {
	ObjectFormat   string          `json:"object_format"`
	HeadOID        string          `json:"head_oid,omitempty"`
	BranchRef      string          `json:"branch_ref,omitempty"`
	HeadState      string          `json:"head_state"`
	TrackingRemote string          `json:"tracking_remote,omitempty"`
	Remotes        []GitRemote     `json:"remotes"`
	Index          []GitIndexEntry `json:"index"`
	Staged         []string        `json:"staged_paths"`
	Unstaged       []string        `json:"unstaged_paths"`
	Untracked      []string        `json:"untracked_paths"`
	Unmerged       []string        `json:"unmerged_paths"`
}

type gitTreeEntry struct{ mode, oid string }

type gitInspection struct {
	snapshot   GitSnapshot
	visible    map[string]bool
	submodules map[string]bool
	head       map[string]gitTreeEntry
	worktree   map[string]gitTreeEntry
	indexRaw   []byte
	run        gitReader
}

type gitReader struct {
	binary string
	dir    string
}

var remoteName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]{0,127}$`)
var scpURL = regexp.MustCompile(`^(?:[A-Za-z0-9._-]{1,64}@)?(?:[A-Za-z0-9._-]+|\[[A-Fa-f0-9:]+\]):[^:][^\x00]*$`)

const maxGitOutput = 16 << 20

type gitOutput struct{ data bytes.Buffer }

func (b *gitOutput) Write(p []byte) (int, error) {
	if len(p) > maxGitOutput-b.data.Len() {
		return 0, errors.New("Git metadata exceeds the Connector output limit")
	}
	return b.data.Write(p)
}

func (g gitReader) read(ctx context.Context, input io.Reader, args ...string) ([]byte, error) {
	var output gitOutput
	if err := g.command(ctx, input, &output, args...); err != nil {
		return nil, err
	}
	return output.data.Bytes(), nil
}

func (g gitReader) command(ctx context.Context, input io.Reader, output io.Writer, args ...string) error {
	prefix := []string{"--no-optional-locks"}
	if g.dir != "" {
		if !strings.HasPrefix(g.dir, "/proc/self/fd/") {
			prefix = append(prefix, "-C", g.dir)
		}
		prefix = append(prefix, "--git-dir=.git", "--work-tree=.",
			"-c", "core.fsmonitor=false", "-c", "core.hooksPath="+os.DevNull,
			"-c", "core.excludesFile="+os.DevNull, "-c", "core.attributesFile="+os.DevNull)
	}
	command := exec.CommandContext(ctx, g.binary, append(prefix, args...)...)
	if strings.HasPrefix(g.dir, "/proc/self/fd/") {
		command.Dir = g.dir
	}
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=",
		"GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1"}
	if systemRoot := os.Getenv("SystemRoot"); systemRoot != "" {
		command.Env = append(command.Env, "SystemRoot="+systemRoot)
	}
	command.Stdin, command.Stdout = input, output
	command.WaitDelay = time.Second
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("Git %s failed: %w", args[0], err)
	}
	return nil
}

func gitExitOne(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}

func inspectGit(ctx context.Context, root *os.Root, policy Policy) (*gitInspection, error) {
	present, err := gitDirectory(root)
	if err != nil || !present {
		return nil, err
	}
	binary, err := exec.LookPath("git")
	if err != nil {
		return nil, errors.New("Git is required to inspect the authorized repository")
	}
	if err := validateGitMetadata(ctx, root, binary, policy.bound); err != nil {
		return nil, err
	}
	run := gitReader{binary: binary, dir: root.Name()}
	result := &gitInspection{
		snapshot: GitSnapshot{Remotes: []GitRemote{}, Index: []GitIndexEntry{},
			Staged: []string{}, Unstaged: []string{}, Untracked: []string{}, Unmerged: []string{}},
		visible: make(map[string]bool), submodules: make(map[string]bool),
		head: make(map[string]gitTreeEntry), worktree: make(map[string]gitTreeEntry), run: run,
	}
	format, err := run.read(ctx, nil, "rev-parse", "--show-object-format")
	if err != nil {
		return nil, err
	}
	result.snapshot.ObjectFormat = gitLine(format)
	if result.snapshot.ObjectFormat != "sha1" && result.snapshot.ObjectFormat != "sha256" {
		return nil, errors.New("unsupported Git object format")
	}
	result.snapshot.BranchRef, result.snapshot.HeadOID, err = run.head(ctx)
	if err != nil {
		return nil, err
	}
	result.snapshot.HeadState = "attached"
	switch {
	case result.snapshot.HeadOID == "":
		result.snapshot.HeadState = "unborn"
	case result.snapshot.BranchRef == "":
		result.snapshot.HeadState = "detached"
	default:
		name := strings.TrimPrefix(result.snapshot.BranchRef, "refs/heads/")
		tracking, err := run.read(ctx, nil, "config", "--get", "branch."+name+".remote")
		if err != nil && !gitExitOne(err) {
			return nil, err
		}
		if remoteName.MatchString(gitLine(tracking)) || gitLine(tracking) == "." {
			result.snapshot.TrackingRemote = gitLine(tracking)
		}
	}
	if result.snapshot.HeadOID != "" {
		if !validOID(result.snapshot.HeadOID, result.snapshot.ObjectFormat) {
			return nil, errors.New("invalid HEAD object ID")
		}
		raw, err := run.read(ctx, nil, "ls-tree", "-r", "-z", result.snapshot.HeadOID)
		if err != nil {
			return nil, err
		}
		if err := result.tree(raw, policy); err != nil {
			return nil, err
		}
	}
	result.indexRaw, err = run.read(ctx, nil, "ls-files", "--stage", "-z")
	if err != nil {
		return nil, err
	}
	if err := result.index(policy); err != nil {
		return nil, err
	}
	untracked, err := run.read(ctx, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	for _, name := range nulFields(untracked) {
		result.visible[string(name)] = true
	}
	result.snapshot.Remotes, err = run.remotes(ctx)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func gitDirectory(root *os.Root) (bool, error) {
	info, err := root.Lstat(".git")
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, errors.New("Git worktree metadata requires an authorized repository with a local .git directory")
	}
	return true, nil
}

func validateGitMetadata(ctx context.Context, root *os.Root, binary string, bound bool) error {
	entries := 0
	if err := fs.WalkDir(root.FS(), ".git", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if bound {
			if err := inspectBoundEntry(root, name, entry); err != nil {
				return err
			}
		}
		entries++
		if entries > 200000 {
			return errors.New("Git metadata exceeds the Connector entry limit")
		}
		switch name {
		case ".git/commondir", ".git/objects/info/alternates", ".git/objects/info/http-alternates", ".git/info/grafts":
			return errors.New("external Git metadata and object alternates require independent authorization")
		case ".git/hooks", ".git/logs", ".git/lfs", ".git/modules", ".git/worktrees":
			if entry.IsDir() {
				return fs.SkipDir
			}
		}
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return errors.New("Git metadata must use ordinary files inside the authorized root")
		}
		return nil
	}); err != nil {
		return err
	}

	info, err := root.Lstat(".git/config")
	if err != nil {
		return err
	}
	if info.Size() > 1<<20 {
		return errors.New("Git configuration exceeds the Connector size limit")
	}
	open := openRegular
	if bound {
		open = openBoundRegular
	}
	config, err := open(root, ".git/config", info)
	if err != nil {
		return err
	}
	defer config.Close()
	fields, err := (gitReader{binary: binary}).read(ctx, io.LimitReader(config, (1<<20)+1), "config", "--no-includes", "--file", "-", "--null", "--list")
	if err != nil {
		return err
	}
	for _, field := range nulFields(fields) {
		key, value, _ := strings.Cut(string(field), "\n")
		if strings.HasPrefix(key, "include.") || strings.HasPrefix(key, "includeif.") ||
			key == "extensions.worktreeconfig" || key == "core.splitindex" {
			return errors.New("external Git configuration includes or worktree configuration require independent authorization")
		}
		if strings.IndexFunc(key, unicode.IsControl) >= 0 ||
			((strings.HasPrefix(key, "remote.") || strings.HasPrefix(key, "url.")) && strings.IndexFunc(value, unicode.IsControl) >= 0) {
			return errors.New("Git remote configuration contains control characters")
		}
	}
	return nil
}

func (g gitReader) head(ctx context.Context) (branch, oid string, err error) {
	ref, err := g.read(ctx, nil, "symbolic-ref", "--quiet", "HEAD")
	if err != nil && !gitExitOne(err) {
		return "", "", err
	}
	branch = gitLine(ref)
	if branch != "" && (!strings.HasPrefix(branch, "refs/heads/") || !utf8.ValidString(branch) || strings.IndexFunc(branch, unicode.IsControl) >= 0) {
		return "", "", errors.New("unsupported Git HEAD reference")
	}
	value, err := g.read(ctx, nil, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil && !(gitExitOne(err) && branch != "") {
		return "", "", err
	}
	return branch, gitLine(value), nil
}

func gitLine(data []byte) string { return string(bytes.TrimSuffix(data, []byte("\n"))) }

func nulFields(raw []byte) [][]byte {
	if len(raw) == 0 {
		return nil
	}
	return bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0})
}

func validOID(oid, format string) bool {
	size := 40
	if format == "sha256" {
		size = 64
	}
	_, err := hex.DecodeString(oid)
	return len(oid) == size && err == nil && strings.ToLower(oid) == oid
}

func (g *gitInspection) tree(raw []byte, policy Policy) error {
	for _, row := range nulFields(raw) {
		meta, name, _ := strings.Cut(string(row), "\t")
		fields := strings.Fields(meta)
		if policy.ignored(name) != "" {
			continue
		}
		if len(fields) != 3 || !validPath(name) || !validOID(fields[2], g.snapshot.ObjectFormat) {
			return errors.New("unsupported Git tree entry")
		}
		mode := fields[0]
		g.head[name] = gitTreeEntry{mode: mode, oid: fields[2]}
		if mode == "160000" {
			g.submodules[name] = true
		}
	}
	return nil
}

func (g *gitInspection) index(policy Policy) error {
	for _, row := range nulFields(g.indexRaw) {
		meta, name, _ := strings.Cut(string(row), "\t")
		fields := strings.Fields(meta)
		if policy.ignored(name) != "" {
			continue
		}
		if len(fields) != 3 || !validPath(name) || !validOID(fields[1], g.snapshot.ObjectFormat) {
			return errors.New("unsupported Git index entry")
		}
		stage, err := strconv.Atoi(fields[2])
		if err != nil || stage < 0 || stage > 3 {
			return errors.New("unsupported Git index stage")
		}
		g.snapshot.Index = append(g.snapshot.Index, GitIndexEntry{Path: name, Mode: fields[0], OID: fields[1], Stage: stage})
		g.visible[name] = true
		if fields[0] == "160000" {
			g.submodules[name] = true
		}
	}
	return nil
}

func (g *gitInspection) verify(ctx context.Context) error {
	branch, head, err := g.run.head(ctx)
	if err != nil {
		return err
	}
	index, err := g.run.read(ctx, nil, "ls-files", "--stage", "-z")
	if err != nil {
		return err
	}
	if branch != g.snapshot.BranchRef || head != g.snapshot.HeadOID || !bytes.Equal(index, g.indexRaw) {
		return errLocalChanged
	}
	return nil
}

func (g *gitInspection) finish() {
	index := make(map[string]gitTreeEntry)
	unmerged := make(map[string]bool)
	for _, entry := range g.snapshot.Index {
		if entry.Stage != 0 {
			unmerged[entry.Path] = true
			continue
		}
		index[entry.Path] = gitTreeEntry{mode: entry.Mode, oid: entry.OID}
	}
	for name := range unmerged {
		g.snapshot.Unmerged = append(g.snapshot.Unmerged, name)
	}
	for name, value := range index {
		if g.head[name] != value {
			g.snapshot.Staged = append(g.snapshot.Staged, name)
		}
		if !g.submodules[name] && g.worktree[name] != value {
			g.snapshot.Unstaged = append(g.snapshot.Unstaged, name)
		}
	}
	for name := range g.head {
		if _, exists := index[name]; !exists && !unmerged[name] {
			g.snapshot.Staged = append(g.snapshot.Staged, name)
		}
	}
	for name := range g.worktree {
		if _, exists := index[name]; !exists && !unmerged[name] {
			g.snapshot.Untracked = append(g.snapshot.Untracked, name)
		}
	}
	slices.Sort(g.snapshot.Staged)
	slices.Sort(g.snapshot.Unstaged)
	slices.Sort(g.snapshot.Untracked)
	slices.Sort(g.snapshot.Unmerged)
}

func (g gitReader) remotes(ctx context.Context) ([]GitRemote, error) {
	raw, err := g.read(ctx, nil, "remote")
	if err != nil {
		return nil, err
	}
	remotes := []GitRemote{}
	for name := range strings.SplitSeq(gitLine(raw), "\n") {
		if !remoteName.MatchString(name) {
			continue
		}
		fetch, err := g.read(ctx, nil, "remote", "get-url", "--all", name)
		if err != nil {
			return nil, err
		}
		push, err := g.read(ctx, nil, "remote", "get-url", "--push", "--all", name)
		if err != nil {
			return nil, err
		}
		redactedFetch, omittedFetch := sanitizedURLs(fetch)
		redactedPush, omittedPush := sanitizedURLs(push)
		remotes = append(remotes, GitRemote{Name: name, FetchURLs: redactedFetch, PushURLs: redactedPush,
			OmittedEndpoints: omittedFetch + omittedPush})
	}
	return remotes, nil
}

func sanitizedURLs(raw []byte) ([]string, int) {
	urls, omitted := []string{}, 0
	for remote := range strings.SplitSeq(gitLine(raw), "\n") {
		clean, ok := sanitizedURL(remote)
		if !ok {
			omitted++
			continue
		}
		urls = append(urls, clean)
	}
	return urls, omitted
}

func sanitizedURL(raw string) (string, bool) {
	if len(raw) > 4096 || !utf8.ValidString(raw) || strings.IndexFunc(raw, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	}) >= 0 || strings.ContainsAny(raw, "\\") {
		return "", false
	}
	if !strings.Contains(raw, "://") {
		if scpURL.MatchString(raw) && !strings.ContainsAny(raw, "?#") {
			return raw, true
		}
		return "", false
	}
	remote, err := url.Parse(raw)
	if err != nil || remote.Hostname() == "" || remote.Opaque != "" || strings.IndexFunc(remote.Path, unicode.IsControl) >= 0 {
		return "", false
	}
	switch remote.Scheme {
	case "https", "http", "git":
		remote.User = nil
	case "ssh":
		if remote.User != nil {
			name := remote.User.Username()
			if len(name) > 64 || !remoteName.MatchString(name) {
				return "", false
			}
			remote.User = url.User(name)
		}
	default:
		return "", false
	}
	remote.RawQuery, remote.Fragment, remote.RawFragment, remote.ForceQuery = "", "", "", false
	return remote.String(), true
}
