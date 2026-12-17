package repobroker

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const socketEnv = "RUNISLE_REPOSITORY_BROKER_SOCKET"

type request struct {
	Fetch  *FetchRequest
	Method string
	ID     Identity
	Input  []byte
}
type reply struct {
	Code   string
	Result []byte
}

func peer(c *net.UnixConn, uid uint32) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	ok := false
	err = raw.Control(func(fd uintptr) {
		cred, e := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		ok = e == nil && cred.Uid == uid
	})
	return err == nil && ok
}
func safeDir(dir string, mode os.FileMode) (*syscall.Stat_t, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, ErrUnavailable
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real != dir {
		return nil, ErrUnavailable
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != mode {
		return nil, ErrUnavailable
	}
	return info.Sys().(*syscall.Stat_t), nil
}
func rpc(ctx context.Context, q request) ([]byte, error) {
	path := os.Getenv(socketEnv)
	owner, e := safeDir(filepath.Dir(path), 0750)
	if e != nil {
		return nil, e
	}
	info, e := os.Lstat(path)
	if e != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0660 || info.Sys().(*syscall.Stat_t).Uid != owner.Uid {
		return nil, ErrUnavailable
	}
	limit := int64(65536)
	timeout := 5 * time.Second
	if q.Method == "fetch" {
		limit = 12 << 20
		timeout = 20 * time.Second
	}
	ctx, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	d := net.Dialer{}
	c, e := d.DialContext(ctx, "unix", path)
	if e != nil {
		return nil, ErrUnavailable
	}
	defer c.Close()
	stopIO := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stopIO()
	if !peer(c.(*net.UnixConn), owner.Uid) {
		return nil, ErrUnavailable
	}
	until, _ := ctx.Deadline()
	var p reply
	if c.SetDeadline(until) != nil || json.NewEncoder(c).Encode(q) != nil || json.NewDecoder(io.LimitReader(c, limit)).Decode(&p) != nil {
		return nil, ErrUnavailable
	}
	switch p.Code {
	case "ok":
		return p.Result, nil
	case "access":
		return nil, ErrDenied
	case "host":
		return nil, ErrHost
	case "fetch":
		return nil, ErrFetch
	case "limit":
		return nil, ErrLimit
	case "invalid":
		return nil, ErrInput
	default:
		return nil, ErrUnavailable
	}
}
func Available(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_, err := rpc(ctx, request{Method: "ping"})
	return err == nil
}
func Proof(ctx context.Context, scope string, value []byte) ([]byte, error) {
	return rpc(ctx, request{Method: "proof", ID: Identity{Access: scope}, Input: value})
}
func Seal(ctx context.Context, id Identity, value []byte) ([]byte, error) {
	return rpc(ctx, request{Method: "seal", ID: id, Input: value})
}
func (v *vault) respond(ctx context.Context, q request) reply {
	defer clear(q.Input)
	switch q.Method {
	case "fetch":
		if q.Fetch == nil {
			return reply{Code: "invalid"}
		}
		ctx, stop := context.WithTimeout(ctx, 18*time.Second)
		defer stop()
		b, e := v.fetch(ctx, *q.Fetch)
		switch e {
		case nil:
			return reply{"ok", append([]byte(b.Commit), b.Data...)}
		case errDenied:
			return reply{Code: "access"}
		case errUntrusted:
			return reply{Code: "host"}
		case errLimit:
			return reply{Code: "limit"}
		case errFetch:
			return reply{Code: "fetch"}
		}
	case "ping":
		return reply{Code: "ok"}
	case "proof":
		mac := hmac.New(sha256.New, v.proof)
		mac.Write([]byte(q.ID.Access))
		mac.Write([]byte{0})
		mac.Write(q.Input)
		return reply{"ok", mac.Sum(nil)}
	case "seal":
		blob, e := v.protect(ctx, q.ID, q.Input)
		if e == nil {
			return reply{"ok", blob}
		}
		if e == ErrInput {
			return reply{Code: "invalid"}
		}
	}
	return reply{Code: "unavailable"}
}

func Serve(ctx context.Context) error {
	uid, e := strconv.ParseUint(os.Getenv("RUNISLE_REPOSITORY_CLIENT_UID"), 10, 32)
	if e != nil || uid == 0 || uid == uint64(os.Geteuid()) {
		return ErrUnavailable
	}
	for _, path := range []string{gitBin + "/git", "/usr/bin/ssh", "/usr/bin/ssh-keyscan", "/usr/bin/ssh-keygen", "/usr/local/bin/runisle"} {
		if unix.Access(path, unix.X_OK) != nil {
			return ErrUnavailable
		}
	}
	v, e := openVault(os.Getenv("RUNISLE_REPOSITORY_MASTER_KEY_FILE"))
	if e != nil {
		return e
	}
	path := os.Getenv(socketEnv)
	owner, e := safeDir(filepath.Dir(path), 0750)
	if e != nil || int(owner.Uid) != os.Geteuid() {
		return ErrUnavailable
	}
	tmp, e := safeDir(os.TempDir(), 0700)
	var fs unix.Statfs_t
	if e != nil || int(tmp.Uid) != os.Geteuid() || unix.Statfs(os.TempDir(), &fs) != nil || fs.Type != unix.TMPFS_MAGIC {
		return ErrUnavailable
	}
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSocket == 0 || int(st.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
			return ErrUnavailable
		}
		c, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			c.Close()
			return ErrUnavailable
		}
		if !errors.Is(err, syscall.ECONNREFUSED) || os.Remove(path) != nil {
			return ErrUnavailable
		}
	}
	l, e := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if e != nil {
		return ErrUnavailable
	}
	defer l.Close()
	if os.Chown(path, -1, int(owner.Gid)) != nil || os.Chmod(path, 0660) != nil {
		return ErrUnavailable
	}
	end := context.AfterFunc(ctx, func() { l.Close() })
	defer end()
	permits := make(chan struct{}, 8)
	for {
		conn, e := l.AcceptUnix()
		if e != nil {
			if ctx.Err() != nil {
				return nil
			}
			return ErrUnavailable
		}
		if !peer(conn, uint32(uid)) {
			conn.Close()
			continue
		}
		select {
		case permits <- struct{}{}:
		default:
			conn.Close()
			continue
		}
		go func() {
			defer func() { conn.Close(); <-permits }()
			if conn.SetDeadline(time.Now().Add(5*time.Second)) != nil {
				return
			}
			var q request
			dec := json.NewDecoder(io.LimitReader(conn, 65536))
			dec.DisallowUnknownFields()
			if dec.Decode(&q) != nil {
				return
			}
			call, cancel := context.WithCancel(ctx)
			defer cancel()
			if q.Method == "fetch" {
				_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
				// The client holds the connection open while its grant is valid.
				// A disconnect revokes this read, including any Git/SSH child.
				go func() {
					_, _ = io.Copy(io.Discard, io.LimitReader(conn, 2))
					cancel()
				}()
			}
			_ = json.NewEncoder(conn).Encode(v.respond(call, q))
		}()
	}
}
