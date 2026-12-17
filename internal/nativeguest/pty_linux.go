package nativeguest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"runisle/internal/guestpty"
)

const (
	ptyDirectory   = "/dev/pts"
	maxPTYReceipts = 256
	ptyInputWait   = 500 * time.Millisecond
)

type guestTerminal struct {
	id        string
	openHash  [32]byte
	master    *os.File
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	mu        sync.Mutex
	state     string
	rows      int
	cols      int
	buffer    []byte
	discarded int64
	inputMu   sync.Mutex
	next      int64
	inputHash [32]byte
	inputDone int
	resizedAt int64
}

func probePTY() bool {
	if err := os.MkdirAll(ptyDirectory, 0755); err != nil {
		return false
	}
	if err := unix.Mount("devpts", ptyDirectory, "devpts", unix.MS_NOSUID|unix.MS_NOEXEC,
		"newinstance,ptmxmode=0600,mode=0600,max=16"); err != nil {
		return false
	}
	master, slave, err := openPTY(1, 1)
	if err != nil {
		return false
	}
	master.Close()
	slave.Close()
	return true
}

func openPTY(rows, cols int) (*os.File, *os.File, error) {
	fd, err := unix.Open(ptyDirectory+"/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	master := os.NewFile(uintptr(fd), "guest-pty-master")
	fail := func(err error) (*os.File, *os.File, error) {
		master.Close()
		return nil, nil, err
	}
	if err := master.SetWriteDeadline(time.Time{}); err != nil {
		return fail(err)
	}
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		return fail(err)
	}
	number, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		return fail(err)
	}
	if err := unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, terminalSize(rows, cols)); err != nil {
		return fail(err)
	}
	slaveFD, err := unix.Open(fmt.Sprintf("%s/%d", ptyDirectory, number), unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return fail(err)
	}
	slave := os.NewFile(uintptr(slaveFD), "guest-pty-slave")
	if err := slave.Chown(credential, credential); err != nil {
		slave.Close()
		return fail(err)
	}
	return master, slave, nil
}

func terminalSize(rows, cols int) *unix.Winsize {
	return &unix.Winsize{Row: uint16(rows), Col: uint16(cols)}
}

func (a *agent) terminal(req *guestpty.Request) Response {
	if req == nil || !tokenPattern.MatchString(req.ID) || req.Cursor < 0 {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	if !a.ready.PTYSupported {
		return Response{Error: "UNSUPPORTED_CAPABILITY"}
	}
	if req.Action == guestpty.Open {
		return a.openTerminal(req)
	}
	a.mu.Lock()
	if req.Incarnation != a.ready.Incarnation {
		a.mu.Unlock()
		return Response{Error: "INVALID_ARGUMENT"}
	}
	terminal := a.terminals[req.ID]
	if terminal == nil && req.Action == guestpty.Close && guestpty.ValidSize(req.Rows, req.Cols) && len(a.terminals) < maxPTYReceipts {
		// Fence an open whose original Host connection was lost before receipt.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		terminal = &guestTerminal{id: req.ID, ctx: ctx, cancel: cancel, rows: req.Rows, cols: req.Cols,
			state: guestpty.Closed, done: make(chan struct{})}
		close(terminal.done)
		a.terminals[req.ID] = terminal
	}
	a.mu.Unlock()
	if terminal == nil {
		return Response{Error: "PTY_SESSION_MISSING"}
	}
	switch req.Action {
	case guestpty.Write:
		if failure := terminal.write(req); failure != "" {
			return Response{Error: failure}
		}
	case guestpty.Resize:
		if failure := terminal.resize(req); failure != "" {
			return Response{Error: failure}
		}
	case guestpty.Close:
		terminal.cancel()
		select {
		case <-terminal.done:
		case <-time.After(3 * time.Second):
			return Response{Error: "PTY_CLOSE_PENDING"}
		}
	case guestpty.Read:
	default:
		return Response{Error: "INVALID_ARGUMENT"}
	}
	return terminal.status(req.Cursor)
}

func (a *agent) openTerminal(req *guestpty.Request) Response {
	command := &Command{Executable: req.Executable, Args: req.Args, Directory: req.Directory, Env: req.Env,
		Timeout: min(time.Until(req.Deadline), 24*time.Hour)}
	if !guestpty.ValidSize(req.Rows, req.Cols) || !validCommand(command) {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	digest := sha256.Sum256(encoded)
	a.mu.Lock()
	defer a.mu.Unlock()
	if req.Incarnation != a.ready.Incarnation {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	if existing := a.terminals[req.ID]; existing != nil {
		if existing.openHash == ([32]byte{}) {
			return Response{Error: "PTY_CLOSED"}
		}
		if existing.openHash != digest {
			return Response{Error: "IDEMPOTENCY_CONFLICT"}
		}
		return existing.status(req.Cursor)
	}
	if a.running || a.poisoned || a.snapshotToken != "" || a.shuttingDown {
		return Response{Error: "GUEST_BUSY"}
	}
	if len(a.terminals) >= maxPTYReceipts {
		return Response{Error: "PTY_SESSION_LIMIT"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), command.Timeout)
	terminal := &guestTerminal{id: req.ID, openHash: digest, rows: req.Rows, cols: req.Cols, ctx: ctx,
		cancel: cancel, done: make(chan struct{}), state: guestpty.Running}
	cmd, failure := terminal.start(command)
	if failure != "" {
		cancel()
		a.poisoned = failure == "GUEST_CLEANUP_UNVERIFIED"
		return Response{Error: failure}
	}
	if a.lastTerminal != nil {
		old := a.lastTerminal
		old.mu.Lock()
		old.discarded += int64(len(old.buffer))
		old.buffer = nil
		old.mu.Unlock()
	}
	a.terminals[req.ID], a.lastTerminal = terminal, terminal
	a.running, a.workspaceUsed = true, true
	go a.waitTerminal(terminal, cmd)
	return terminal.status(0)
}

func (p *guestTerminal) start(command *Command) (cmd *exec.Cmd, failure string) {
	if err := os.Mkdir(groupPath, 0700); err != nil {
		return nil, "GUEST_CLEANUP_UNVERIFIED"
	}
	defer func() {
		if failure != "" && cleanupGroup() != nil {
			failure = "GUEST_CLEANUP_UNVERIFIED"
		}
	}()
	group, err := configureExecutionGroup()
	if err != nil {
		return nil, "GUEST_LIMIT_UNAVAILABLE"
	}
	defer group.Close()
	cmd, cwd, err := restrictedCommand(p.ctx, command, group)
	if err != nil {
		return nil, "INVALID_ARGUMENT"
	}
	defer cwd.Close()
	master, slave, err := openPTY(p.rows, p.cols)
	if err != nil {
		return nil, "GUEST_PTY_UNAVAILABLE"
	}
	defer slave.Close()
	if _, ok := command.Env["TERM"]; !ok {
		cmd.Env = append(cmd.Env, "TERM=xterm-256color")
	}
	cmd.SysProcAttr.Setsid = true
	cmd.SysProcAttr.Setctty = true
	cmd.SysProcAttr.Ctty = 0
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	if err := cmd.Start(); err != nil {
		master.Close()
		return nil, "GUEST_EXEC_START_FAILED"
	}
	p.master = master
	return cmd, ""
}

func (a *agent) waitTerminal(p *guestTerminal, cmd *exec.Cmd) {
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		p.drain()
	}()
	_ = cmd.Wait()
	state := guestpty.Exited
	switch p.ctx.Err() {
	case context.Canceled:
		state = guestpty.Closed
	case context.DeadlineExceeded:
		state = guestpty.Expired
	}
	cleanupErr := cleanupGroup()
	if cleanupErr != nil {
		state = guestpty.Lost
	}
	_ = p.master.SetReadDeadline(time.Now().Add(ptyInputWait))
	<-readerDone
	p.master.Close()
	p.cancel()
	p.mu.Lock()
	p.state = state
	p.mu.Unlock()
	a.mu.Lock()
	a.running, a.poisoned = false, cleanupErr != nil
	close(p.done)
	a.mu.Unlock()
}

func (p *guestTerminal) drain() {
	chunk := make([]byte, 8192)
	for {
		n, err := p.master.Read(chunk)
		if n > 0 {
			p.mu.Lock()
			if excess := len(p.buffer) + n - guestpty.MaxOutput; excess > 0 {
				copy(p.buffer, p.buffer[excess:])
				p.buffer = p.buffer[:len(p.buffer)-excess]
				p.discarded += int64(excess)
			}
			p.buffer = append(p.buffer, chunk[:n]...)
			p.mu.Unlock()
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, unix.EIO) {
				p.cancel()
			}
			return
		}
	}
}

func (p *guestTerminal) status(cursor int64) Response {
	p.inputMu.Lock()
	defer p.inputMu.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	end := p.discarded + int64(len(p.buffer))
	if cursor > end {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	output := bytes.Clone(p.buffer[max(p.discarded, cursor)-p.discarded:])
	return Response{PTY: &guestpty.State{ID: p.id, State: p.state, Rows: p.rows, Cols: p.cols, Output: output,
		Cursor: end, Truncated: cursor < p.discarded, NextInputSequence: p.next, EOF: p.state != guestpty.Running}}
}

func (p *guestTerminal) write(req *guestpty.Request) string {
	if req.Sequence < 0 || req.Sequence >= guestpty.MaxSequence || len(req.Input) > guestpty.MaxInput ||
		!tokenPattern.MatchString(req.Nonce) {
		return "INVALID_ARGUMENT"
	}
	digest := sha256.Sum256(append([]byte(req.Nonce), req.Input...))
	p.inputMu.Lock()
	defer p.inputMu.Unlock()
	// 上一个已确认的序号可在控制面失去回执后安全重放。
	if req.Sequence == p.next-1 && p.inputHash == digest {
		return ""
	}
	if req.Sequence != p.next || (p.inputDone != 0 && p.inputHash != digest) {
		return "PTY_INPUT_SEQUENCE"
	}
	if p.ctx.Err() != nil {
		return "PTY_CLOSED"
	}
	p.inputHash = digest
	deadline, _ := p.ctx.Deadline()
	_ = p.master.SetWriteDeadline(minTime(time.Now().Add(ptyInputWait), deadline))
	n, err := p.master.Write(req.Input[p.inputDone:])
	p.inputDone += n
	if err != nil {
		return "PTY_INPUT_PENDING"
	}
	p.next++
	p.inputDone = 0
	return ""
}

func (p *guestTerminal) resize(req *guestpty.Request) string {
	if !guestpty.ValidSize(req.Rows, req.Cols) || req.Sequence <= 0 {
		return "INVALID_ARGUMENT"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if req.Sequence <= p.resizedAt {
		return ""
	}
	if p.state != guestpty.Running || p.ctx.Err() != nil {
		return "PTY_CLOSED"
	}
	conn, err := p.master.SyscallConn()
	if err != nil {
		return "PTY_CLOSED"
	}
	var ioctlErr error
	if err := conn.Control(func(fd uintptr) {
		ioctlErr = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, terminalSize(req.Rows, req.Cols))
	}); err != nil || ioctlErr != nil {
		return "PTY_RESIZE_FAILED"
	}
	p.rows, p.cols, p.resizedAt = req.Rows, req.Cols, req.Sequence
	return ""
}

func minTime(first, second time.Time) time.Time {
	if first.Before(second) {
		return first
	}
	return second
}
