package repobroker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"runisle/internal/guestarchive"
	"runisle/internal/runtime"
)

const gitBin = "/usr/local/libexec/runisle/git/bin"
const maxBundle = guestarchive.MaxArtifactFileBytes

var digestRE = regexp.MustCompile("^[0-9a-f]{40}$")
var safeTemporary = regexp.MustCompile("^/[A-Za-z0-9_./-]+$")
var errUntrusted = errors.New("untrusted remote")
var errDenied = errors.New("access denied")
var errFetch = errors.New("repository unavailable")
var errLimit = errors.New("repository too large")

func ValidRef(ref string) bool {
	if ref == "HEAD" {
		return true
	}
	if len(ref) > 180 || (!strings.HasPrefix(ref, "refs/heads/") && !strings.HasPrefix(ref, "refs/tags/")) || strings.Contains(ref, "..") || strings.HasSuffix(ref, ".") {
		return false
	}
	for _, p := range strings.Split(ref, "/") {
		if !component.MatchString(p) || strings.HasPrefix(p, ".") || strings.HasSuffix(p, ".lock") {
			return false
		}
	}
	return true
}

type FetchRequest struct {
	Identity   Identity
	Ref        string
	Ciphertext []byte
	Network    runtime.GuestConfig
}
type Bundle struct {
	Commit string
	Data   []byte
}

func gitEnv(dir string) []string {
	return []string{"PATH=" + gitBin + ":/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + filepath.Dir(dir), "LC_ALL=C", "GIT_EXEC_PATH=" + gitBin, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ALLOW_PROTOCOL=ssh", "GIT_NO_REPLACE_OBJECTS=1", "GIT_SSH_VARIANT=ssh"}
}

// Bound process output and terminate the whole child group on a timeout.
type capture struct{ Buffer bytes.Buffer }

func (b *capture) Write(p []byte) (int, error) {
	if b.Buffer.Len()+len(p) > 32768 {
		return 0, errLimit
	}
	return b.Buffer.Write(p)
}
func execute(ctx context.Context, dir string, env []string, exe string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	output := new(capture)
	cmd.Stdout = output
	if cmd.Run() != nil {
		return nil, errFetch
	}
	return output.Buffer.Bytes(), nil
}

// Accept only a public key that exactly matches the user-confirmed fingerprint.
// The subsequent authenticated connection independently checks that same key.
func pinnedHost(ctx context.Context, d string, t Target, ip string) error {
	out, e := execute(ctx, d, gitEnv(d), "/usr/bin/ssh-keyscan", "-4", "-T", "4", "-p", strconv.Itoa(t.Port), "-t", "ed25519,ecdsa,rsa", ip)
	if e != nil {
		return errFetch
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || !strings.HasPrefix(f[1], "ssh-") && !strings.HasPrefix(f[1], "ecdsa-") {
			continue
		}
		raw, e := base64.StdEncoding.Strict().DecodeString(f[2])
		if e != nil {
			continue
		}
		hash := sha256.Sum256(raw)
		if "SHA256:"+base64.RawStdEncoding.EncodeToString(hash[:]) != t.Fingerprint {
			continue
		}
		// HostKeyAlias deliberately excludes the presentation hostname and port.
		return os.WriteFile(filepath.Join(d, "known_hosts"), []byte("verified-repository "+f[1]+" "+f[2]+"\n"), 0600)
	}
	return errUntrusted
}
func configureSSH(d string, t Target, ip string, kind string, raw []byte) ([]string, error) {
	if !safeTemporary.MatchString(d) {
		return nil, ErrUnavailable
	}
	policy := []string{
		"Host repository", "HostName " + ip, "Port " + strconv.Itoa(t.Port), "User " + t.Username,
		"HostKeyAlias verified-repository", "StrictHostKeyChecking yes", "CheckHostIP no",
		"UserKnownHostsFile " + d + "/known_hosts", "GlobalKnownHostsFile /dev/null", "UpdateHostKeys no",
		"IdentityAgent none", "IdentitiesOnly yes", "KbdInteractiveAuthentication no", "ClearAllForwardings yes",
		"ForwardAgent no", "ForwardX11 no", "PermitLocalCommand no", "RequestTTY no", "NumberOfPasswordPrompts 1", "ConnectTimeout 5",
	}
	env := append(gitEnv(d), "GIT_SSH_COMMAND=/usr/bin/ssh -F "+d+"/ssh_config")
	if kind == "ssh_password" {
		policy = append(policy, "PreferredAuthentications password", "PubkeyAuthentication no", "IdentityFile none")
		env = append(env, "SSH_ASKPASS_REQUIRE=force", "SSH_ASKPASS=/usr/local/bin/runisle", "RUNISLE_REPO_PROMPT="+d+"/prompt", "DISPLAY=:0")
	} else {
		policy = append(policy, "BatchMode yes", "PreferredAuthentications publickey", "PasswordAuthentication no", "IdentityFile "+d+"/identity")
		if e := os.WriteFile(filepath.Join(d, "identity"), raw, 0600); e != nil {
			return nil, ErrUnavailable
		}
	}
	if e := os.WriteFile(filepath.Join(d, "ssh_config"), []byte(strings.Join(policy, "\n")+"\n"), 0600); e != nil {
		return nil, ErrUnavailable
	}
	return env, nil
}

// OpenSSH asks a single time. The authenticated local pipe exists only for
// this fetch. Neither the command line nor the environment holds a password.
func servePrompt(d string, secret []byte) (func(), error) {
	path := filepath.Join(d, "prompt")
	l, e := net.ListenUnix("unix", &net.UnixAddr{Net: "unix", Name: path})
	if e != nil {
		return nil, e
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, e := l.AcceptUnix()
		if e != nil {
			return
		}
		defer c.Close()
		if peer(c, uint32(os.Geteuid())) {
			_ = c.SetWriteDeadline(time.Now().Add(time.Second))
			_, _ = c.Write(secret)
		}
	}()
	return func() { l.Close(); <-done }, nil
}

func Prompt() error {
	path := os.Getenv("RUNISLE_REPO_PROMPT")
	if !safeTemporary.MatchString(path) || filepath.Base(path) != "prompt" || os.Geteuid() == 0 || !strings.HasPrefix(path, os.TempDir()+"/import-") {
		return ErrUnavailable
	}
	c, e := net.DialTimeout("unix", path, time.Second)
	if e != nil {
		return ErrUnavailable
	}
	defer c.Close()
	if !peer(c.(*net.UnixConn), uint32(os.Geteuid())) {
		return ErrUnavailable
	}
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	_, e = io.Copy(os.Stdout, io.LimitReader(c, 1024))
	return e
}

func (v *vault) fetch(ctx context.Context, q FetchRequest) (Bundle, error) {
	var b Bundle
	id := q.Identity
	if !validIdentity(id) || !ValidRef(q.Ref) || q.Network.ProjectID != id.Project || q.Network.TenantID != id.Tenant || q.Network.SandboxID == "" || len(q.Network.HomeFiles) != 0 {
		return b, ErrInput
	}
	ctx, stop := context.WithDeadline(ctx, q.Network.LeaseUntil)
	defer stop()
	addr, e := runtime.RepositoryEndpoint(ctx, q.Network, id.Target.Host, id.Target.Port)
	if e != nil {
		return b, errDenied
	}
	d, e := os.MkdirTemp("", "import-")
	if e != nil {
		return b, ErrUnavailable
	}
	defer os.RemoveAll(d)
	if e = pinnedHost(ctx, d, id.Target, addr.String()); e != nil {
		return b, e
	}
	clean := gitEnv(d)
	const git = gitBin + "/git"
	_, e = execute(ctx, d, clean, git, "init", "--template=", "--bare", "--object-format=sha1", "repo")
	if e != nil {
		return b, ErrUnavailable
	}
	if e = v.pull(ctx, d, q, addr.String()); e != nil {
		return b, e
	}
	repo := filepath.Join(d, "repo")
	out, e := execute(ctx, repo, clean, git, "rev-parse", "--verify", "refs/runisle/input^{commit}")
	if e != nil {
		return b, errFetch
	}
	b.Commit = strings.TrimSpace(string(out))
	if !digestRE.MatchString(b.Commit) {
		return b, errFetch
	}
	if _, e = execute(ctx, repo, clean, git, "update-ref", "refs/heads/imported", b.Commit); e != nil {
		return b, errFetch
	}
	if _, e = execute(ctx, repo, clean, git, "fsck", "--no-reflogs", "--strict", "--no-progress"); e != nil {
		return b, errFetch
	}
	path := filepath.Join(d, "transfer.bundle")
	if _, e = execute(ctx, repo, clean, git, "bundle", "create", path, "refs/heads/imported"); e != nil {
		return b, errFetch
	}
	f, e := os.Open(path)
	if e != nil {
		return b, errFetch
	}
	defer f.Close()
	b.Data, e = io.ReadAll(io.LimitReader(f, maxBundle+1))
	if e != nil || len(b.Data) == 0 {
		return Bundle{}, errFetch
	}
	if len(b.Data) > maxBundle {
		return Bundle{}, errLimit
	}
	return b, nil
}
func (v *vault) pull(ctx context.Context, dir string, q FetchRequest, addr string) error {
	raw, e := v.reveal(q.Identity, q.Ciphertext)
	if e != nil {
		return e
	}
	defer clear(raw)
	env, e := configureSSH(dir, q.Identity.Target, addr, q.Identity.Kind, raw)
	if e != nil {
		return e
	}
	if q.Identity.Kind == "ssh_password" {
		closePrompt, e := servePrompt(dir, raw)
		if e != nil {
			return ErrUnavailable
		}
		defer closePrompt()
	} else {
		defer os.Remove(filepath.Join(dir, "identity"))
	}
	// Only this fixed server-side read command is used. No submodule or tag
	// traversal, helpers, remote config, hooks or arbitrary URLs are accepted.
	_, e = execute(ctx, filepath.Join(dir, "repo"), env, gitBin+"/git", "-c", "core.hooksPath=/dev/null", "-c", "fetch.fsckObjects=true", "-c", "protocol.version=2", "fetch", "--no-tags", "--no-recurse-submodules", "--no-auto-maintenance", "--no-write-fetch-head", "--", "repository:"+q.Identity.Target.Path, q.Ref+":refs/runisle/input")
	return e
}

var ErrDenied = errDenied
var ErrHost = errUntrusted
var ErrLimit = errLimit
var ErrFetch = errFetch

func Fetch(ctx context.Context, q FetchRequest) (Bundle, error) {
	var result Bundle
	reply, e := rpc(ctx, request{Method: "fetch", Fetch: &q})
	if e != nil {
		return result, e
	}
	if len(reply) <= 40 || len(reply) > maxBundle+40 || !digestRE.Match(reply[:40]) {
		return result, ErrUnavailable
	}
	result.Commit = string(reply[:40])
	result.Data = reply[40:]
	return result, nil
}
