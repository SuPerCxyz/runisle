package nativeguest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"runisle/internal/guestdebug"
)

const (
	delver         = "/opt/runisle/bin/dlv"
	debugPython    = "/opt/runisle/bin/python3"
	delveVersion   = "1.26.3"
	debugpyVersion = "1.8.22"
)

type debugSession struct {
	mu          sync.Mutex
	id          string
	startDigest [32]byte
	ctx         context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	client      *guestdebug.Client
	limitWrite  func(time.Time) error
	newErr      string
	reaped      bool
	receipts    map[string]debugReceipt
}

type debugReceipt struct {
	digest [32]byte
	reply  Response
}

func debugAdapters() []string {
	var out []string
	if probeDebugAdapter(delver, "Version: ", delveVersion, "version") {
		out = append(out, guestdebug.Delve)
	}
	if probeDebugAdapter(debugPython, "debugpy ", debugpyVersion, "-I", "-c", `import debugpy, debugpy.adapter; print("debugpy", debugpy.__version__)`) &&
		enableDebugLoopback() == nil {
		out = append(out, guestdebug.Debugpy)
	}
	return out
}

func probeDebugAdapter(executable, versionPrefix, expected string, args ...string) bool {
	info, err := os.Stat(executable)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return false
	}
	dir, err := debugDirectory()
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, executable, args...)
	probe.Dir = "/"
	probe.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "XDG_CONFIG_HOME=" + dir}
	probe.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: credential, Gid: credential}}
	probe.WaitDelay = 200 * time.Millisecond
	var output boundedOutput
	probe.Stdout = &output
	if err := probe.Run(); err != nil || output.truncated {
		return false
	}
	return matchesAdapterVersion(string(output.bytes), versionPrefix, expected)
}

func matchesAdapterVersion(output, prefix, expected string) bool {
	for line := range strings.SplitSeq(output, "\n") {
		if version, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(version) == expected
		}
	}
	return false
}

func debugDirectory() (string, error) {
	dir, err := os.MkdirTemp("/tmp", "runisle-debug-")
	if err != nil {
		return "", err
	}
	if err := os.Chown(dir, credential, credential); err != nil {
		return "", errors.Join(err, os.Remove(dir))
	}
	return dir, nil
}

func (a *agent) debugRequest(req *guestdebug.Request) Response {
	if req == nil || !tokenPattern.MatchString(req.ID) {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	a.mu.Lock()
	validIncarnation := req.Incarnation == a.ready.Incarnation
	a.mu.Unlock()
	if !validIncarnation {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	if req.Action == "start" {
		return a.startDebug(req)
	}
	a.mu.Lock()
	active := a.debug
	a.mu.Unlock()
	if active == nil || active.id != req.ID {
		return Response{Error: "DEBUG_SESSION_MISSING"}
	}
	if req.Action == "stop" {
		active.cancel()
		select {
		case <-active.done:
			if active.reaped {
				return debugResponse(guestdebug.View{State: "stopped", Event: "released"})
			}
			return Response{Error: "GUEST_CLEANUP_UNVERIFIED"}
		case <-time.After(3 * time.Second):
			return Response{Error: "DEBUG_STOP_PENDING"}
		}
	}
	return a.inspectOrChangeDebug(active, req)
}

func debugResponse(view guestdebug.View) Response { return Response{Debug: &view} }

func (a *agent) debugPath(name string, dir, executable bool) bool {
	if !guestdebug.ValidPath(name) {
		return false
	}
	var current string
	for _, segment := range strings.Split(name, "/") {
		current = path.Join(current, segment)
		info, err := a.root.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if current == name {
			if dir {
				return info.IsDir()
			}
			return info.Mode().IsRegular() && (!executable || info.Mode().Perm()&0111 != 0)
		}
	}
	return false
}

func (a *agent) debugBreakpoints(points []guestdebug.Breakpoint) bool {
	return guestdebug.ValidBreakpoints(points) && !slices.ContainsFunc(points, func(point guestdebug.Breakpoint) bool {
		return !a.debugPath(point.Path, false, false)
	})
}

func (a *agent) startDebug(req *guestdebug.Request) Response {
	if req.Start == nil || !req.Start.Valid() || req.CPUMillis < 10 || req.CPUMillis > 1000 ||
		time.Until(req.Deadline) <= 0 || time.Until(req.Deadline) > guestdebug.MaxSession {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	if !slices.Contains(a.ready.DebugAdapters, req.Start.Adapter) {
		return Response{Error: "UNSUPPORTED_CAPABILITY"}
	}
	data, err := json.Marshal(req)
	if err != nil {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	digest := sha256.Sum256(data)
	a.mu.Lock()
	if a.debug != nil && a.debug.id == req.ID {
		active := a.debug
		a.mu.Unlock()
		if active.startDigest != digest {
			return Response{Error: "IDEMPOTENCY_CONFLICT"}
		}
		active.mu.Lock()
		defer active.mu.Unlock()
		return currentDebug(active)
	}
	if a.running || a.poisoned || a.snapshotToken != "" || a.shuttingDown {
		a.mu.Unlock()
		return Response{Error: "GUEST_BUSY"}
	}
	if !a.debugPath(req.Start.Program, false, req.Start.Adapter == guestdebug.Delve) || !a.debugPath(req.Start.WorkingDir, true, false) ||
		!a.debugBreakpoints(req.Start.Breakpoints) {
		a.mu.Unlock()
		return Response{Error: "INVALID_DEBUG_PATH"}
	}
	ctx, cancel := context.WithDeadline(context.Background(), req.Deadline)
	session := &debugSession{id: req.ID, startDigest: digest, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		receipts: map[string]debugReceipt{}}
	session.mu.Lock()
	a.debug, a.running, a.workspaceUsed = session, true, true
	a.mu.Unlock()
	defer session.mu.Unlock()
	return a.launchDebug(session, *req.Start, req.CPUMillis)
}

func currentDebug(session *debugSession) Response {
	if session.newErr != "" {
		return Response{Error: session.newErr}
	}
	select {
	case <-session.done:
		if session.reaped {
			return debugResponse(guestdebug.View{State: "stopped", Event: "released"})
		}
		return Response{Error: "GUEST_CLEANUP_UNVERIFIED"}
	default:
	}
	if session.client == nil {
		return debugResponse(guestdebug.View{State: "starting", Event: "starting"})
	}
	if session.client.Drain() != nil {
		session.cancel()
		return Response{Error: "DEBUG_SESSION_UNVERIFIED"}
	}
	return debugResponse(session.client.View())
}

func (a *agent) launchDebug(session *debugSession, start guestdebug.Start, cpu int) Response {
	failure := func(code string) Response {
		session.newErr = code
		session.cancel()
		return Response{Error: code}
	}
	if err := os.WriteFile("/sys/fs/cgroup/cgroup.subtree_control", []byte("+cpu"), 0); err != nil {
		a.endDebug(session, nil, nil, false)
		return failure("GUEST_LIMIT_UNAVAILABLE")
	}
	if err := os.Mkdir(groupPath, 0700); err != nil {
		a.endDebug(session, nil, nil, true)
		return failure("GUEST_CLEANUP_UNVERIFIED")
	}
	group, err := configureJobGroup()
	if err != nil {
		a.endDebug(session, nil, nil, true)
		return failure("GUEST_LIMIT_UNAVAILABLE")
	}
	defer group.Close()
	if err := os.WriteFile(groupPath+"/cpu.max", []byte(fmt.Sprintf("%d 100000", cpu*100)), 0); err != nil {
		a.endDebug(session, nil, nil, true)
		return failure("GUEST_LIMIT_UNAVAILABLE")
	}
	program := Command{Executable: debugPython, Args: []string{"-I", "-m", "debugpy.adapter"},
		Directory: path.Join(Workspace, start.WorkingDir), Timeout: time.Until(session.ctxDeadline())}
	var listener *net.UnixListener
	if start.Adapter == guestdebug.Delve {
		program.Executable = delver
		dir, err := debugDirectory()
		if err != nil {
			a.endDebug(session, nil, nil, true)
			return failure("DEBUG_START_FAILED")
		}
		defer os.RemoveAll(dir)
		listener, err = debugSocket(dir)
		if err != nil {
			a.endDebug(session, nil, nil, true)
			return failure("DEBUG_START_FAILED")
		}
		defer listener.Close()
		program.Args = []string{"dap", "--client-addr=unix:" + path.Join(dir, "adapter.sock")}
		program.Env = map[string]string{"XDG_CONFIG_HOME": dir}
	}
	command, cwd, err := restrictedCommand(session.ctx, &program, group)
	if err != nil {
		a.endDebug(session, nil, nil, true)
		return failure("DEBUG_START_FAILED")
	}
	defer cwd.Close()
	var streams adapterTransport
	if listener == nil {
		if err = streams.pipes(command.StdinPipe, command.StdoutPipe); err != nil {
			a.endDebug(session, nil, nil, true)
			return failure("DEBUG_START_FAILED")
		}
	}
	if err := command.Start(); err != nil {
		a.endDebug(session, nil, streams.close, true)
		return failure("DEBUG_START_FAILED")
	}
	exited := make(chan struct{})
	go func() { _ = command.Wait(); close(exited) }()
	started, cancel := context.WithTimeout(session.ctx, 18*time.Second)
	defer cancel()
	if listener != nil {
		until, _ := started.Deadline()
		if err := listener.SetDeadline(until); err != nil {
			go a.endDebug(session, exited, nil, true)
			return failure("DEBUG_START_FAILED")
		}
		stop := context.AfterFunc(started, func() { _ = listener.Close() })
		connection, err := acceptOwnedDebugger(listener, command.Process.Pid)
		stop()
		if err != nil {
			go a.endDebug(session, exited, nil, true)
			return failure("DEBUG_START_FAILED")
		}
		streams = adapterTransport{read: connection, write: connection, deadline: connection.SetWriteDeadline, close: func() { _ = connection.Close() }}
	}
	go a.endDebug(session, exited, streams.close, true)
	session.client = guestdebug.NewClient(session.ctx, streams.read, streams.write)
	session.limitWrite = streams.deadline
	if err := setDebugWriteDeadline(started, session); err != nil {
		return failure("DEBUG_START_FAILED")
	}
	if err := session.client.Launch(started, start, Workspace, debugPython); err != nil {
		if errors.Is(err, guestdebug.ErrBreakpoint) {
			return failure("DEBUG_BREAKPOINT_UNVERIFIED")
		}
		return failure("DEBUG_START_FAILED")
	}
	return debugResponse(session.client.View())
}

func acceptOwnedDebugger(listener *net.UnixListener, pid int) (*net.UnixConn, error) {
	connection, err := listener.AcceptUnix()
	if err != nil {
		return nil, err
	}
	raw, err := connection.SyscallConn()
	if err != nil {
		_ = connection.Close()
		return nil, err
	}
	var owner *unix.Ucred
	var readErr error
	err = raw.Control(func(fd uintptr) { owner, readErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) })
	if err != nil || readErr != nil || owner == nil || int(owner.Pid) != pid || owner.Uid != credential {
		_ = connection.Close()
		return nil, errors.New("debug adapter peer is outside the launched Guest process")
	}
	return connection, nil
}

func (s *debugSession) ctxDeadline() time.Time {
	deadline, _ := s.ctx.Deadline()
	return deadline
}

func debugSocket(dir string) (*net.UnixListener, error) {
	name := path.Join(dir, "adapter.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	if err == nil && (os.Chown(name, credential, credential) != nil || os.Chmod(name, 0600) != nil) {
		_ = listener.Close()
		return nil, errors.New("debug socket permissions could not be applied")
	}
	return listener, err
}

type adapterTransport struct {
	read     io.Reader
	write    io.Writer
	close    func()
	deadline func(time.Time) error
}

func (ioPair *adapterTransport) pipes(stdin func() (io.WriteCloser, error), stdout func() (io.ReadCloser, error)) error {
	writer, err := stdin()
	if err != nil {
		return err
	}
	reader, err := stdout()
	if err != nil {
		_ = writer.Close()
		return err
	}
	file, ok := writer.(*os.File)
	if !ok {
		_ = writer.Close()
		_ = reader.Close()
		return errors.New("debug adapter does not have bounded pipe writes")
	}
	*ioPair = adapterTransport{read: reader, write: writer, deadline: file.SetWriteDeadline, close: func() { _ = writer.Close(); _ = reader.Close() }}
	return nil
}

func (a *agent) endDebug(session *debugSession, exited <-chan struct{}, closeTransport func(), group bool) {
	if exited != nil {
		select {
		case <-exited:
		case <-session.ctx.Done():
			<-exited
		}
	}
	session.cancel()
	if closeTransport != nil {
		closeTransport()
	}
	reaped := true
	if group {
		reaped = cleanupGroup() == nil
	}
	a.mu.Lock()
	session.reaped = reaped
	if a.debug == session {
		a.running, a.poisoned = false, !reaped
	}
	close(session.done)
	a.mu.Unlock()
}

func (a *agent) inspectOrChangeDebug(session *debugSession, req *guestdebug.Request) Response {
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.ctx.Err() != nil || session.client == nil {
		return currentDebug(session)
	}
	ctx, cancel := context.WithTimeout(session.ctx, 5*time.Second)
	defer cancel()
	if setDebugWriteDeadline(ctx, session) != nil || session.client.Drain() != nil {
		session.cancel()
		return Response{Error: "DEBUG_SESSION_UNVERIFIED"}
	}
	if req.Action == "get" {
		if req.FrameID != nil && (*req.FrameID < 0 || *req.FrameID > 2147483647) {
			return Response{Error: "INVALID_ARGUMENT"}
		}
		view, err := session.client.Inspect(ctx, Workspace, req.FrameID, req.IncludeVars)
		return debugResult(session, view, err)
	}
	if !tokenPattern.MatchString(req.Nonce) || !guestdebug.ValidAction(req.Action, req.Breakpoints) {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	data, err := json.Marshal(req)
	if err != nil {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	digest := sha256.Sum256(data)
	if prior, ok := session.receipts[req.Nonce]; ok {
		if digest != prior.digest {
			return Response{Error: "IDEMPOTENCY_CONFLICT"}
		}
		return prior.reply
	}
	if len(session.receipts) >= 256 {
		return Response{Error: "DEBUG_ACTION_LIMIT"}
	}
	if req.Action == "set_breakpoints" {
		if !a.debugBreakpoints(req.Breakpoints) {
			return Response{Error: "INVALID_DEBUG_PATH"}
		}
		err = session.client.SetBreakpoints(ctx, Workspace, req.Breakpoints)
	} else {
		err = session.client.Advance(ctx, req.Action)
	}
	reply := debugResult(session, session.client.View(), err)
	session.receipts[req.Nonce] = debugReceipt{digest: digest, reply: reply}
	return reply
}

func setDebugWriteDeadline(ctx context.Context, session *debugSession) error {
	deadline, _ := ctx.Deadline()
	return session.limitWrite(deadline)
}

func debugResult(session *debugSession, view guestdebug.View, err error) Response {
	if errors.Is(err, guestdebug.ErrBreakpoint) {
		return Response{Error: "DEBUG_BREAKPOINT_UNVERIFIED"}
	}
	if errors.Is(err, guestdebug.ErrRejected) {
		return Response{Error: "INVALID_DEBUG_STATE"}
	}
	if err != nil {
		session.cancel()
		return Response{Error: "DEBUG_SESSION_UNVERIFIED"}
	}
	if view.State == "stopped" {
		session.cancel()
		select {
		case <-session.done:
			if !session.reaped {
				return Response{Error: "GUEST_CLEANUP_UNVERIFIED"}
			}
			view.Event = "released"
		case <-time.After(3 * time.Second):
			return Response{Error: "DEBUG_STOP_PENDING"}
		}
	}
	return debugResponse(view)
}
