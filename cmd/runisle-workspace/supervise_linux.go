package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"runisle/internal/guestpty"
)

// envd owns the PTY and process. As its single, unprivileged direct child,
// adopt descendants, including detached children, before running user argv.
// A successful supervisor receipt requires wait4 to confirm ECHILD.
func supervise(args []string) int {
	if os.Geteuid() == 0 || len(args) < 1 || unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) != nil ||
		unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) != nil || unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != nil {
		return guestpty.Unverified
	}
	terminal := args[0] == "pty" || args[0] == "probe"
	if terminal {
		if _, err := unix.IoctlGetWinsize(0, unix.TIOCGWINSZ); err != nil {
			return guestpty.Unverified
		}
	}
	if args[0] == "probe" && len(args) == 1 && reapDescendants() {
		fmt.Println(guestpty.SupervisorVersion)
		return 0
	}
	if len(args) < 3 || args[0] != "pty" && args[0] != "exec" || !strings.HasPrefix(args[2], "/") {
		return guestpty.Unverified
	}
	timeout, err := time.ParseDuration(args[1])
	if err != nil || timeout <= 0 || timeout > 24*time.Hour {
		return guestpty.Unverified
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(stop)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	cmd := exec.Command(args[2], args[3:]...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if terminal {
		cmd.Stdin = os.Stdin
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Foreground: terminal, Ctty: 0, Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return guestpty.Unverified
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	// Only the supervisor can consume this private pipe. Non-interactive
	// commands inherit /dev/null. Signals are not evidence of API cancellation.
	request := make(chan int, 1)
	if !terminal {
		go func() {
			var b [1]byte
			if n, err := os.Stdin.Read(b[:]); err == nil && n == 1 && b[0] == guestpty.CancelInput {
				request <- guestpty.Cancelled
			} else {
				request <- guestpty.Unverified
			}
		}()
	}
	status := 0
	select {
	case signal := <-stop:
		status = guestpty.Unverified
		if terminal && signal == syscall.SIGTERM {
			status = guestpty.Cancelled
		}
	case status = <-request:
	case <-timer.C:
		status = guestpty.TimedOut
	case <-done:
	}
	if status != 0 {
		// A waitable exit can race cancellation. Only claim cancellation
		// after observing a live, stopped direct child and our kill receipt.
		stopped := terminal || stopLiveChild(cmd.Process)
		killed := cmd.Process.Kill() == nil
		<-done
		if !terminal && status != guestpty.Unverified {
			status = interventionReceipt(status, stopped && killed, cmd.ProcessState)
		}
	}
	if !reapDescendants() || cmd.ProcessState == nil {
		return guestpty.Unverified
	}
	if status != 0 || terminal {
		return status
	}
	code := cmd.ProcessState.ExitCode()
	if code == -1 {
		if info, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && info.Signaled() {
			code = 128 + int(info.Signal())
		} else {
			return guestpty.Unverified
		}
	}
	if code >= guestpty.Cancelled && code <= guestpty.EscapedExit {
		// Distinguish user exit codes from supervisor receipts. A reconnect
		// after output loss cannot invent a code from the escaped marker.
		if _, err := fmt.Fprintf(os.Stderr, "%03d", code); err != nil {
			return guestpty.Unverified
		}
		return guestpty.EscapedExit
	}
	return code
}

func stopLiveChild(p *os.Process) bool {
	if err := p.Signal(syscall.SIGSTOP); err != nil {
		return false
	}
	until := time.Now().Add(150 * time.Millisecond)
	for time.Now().Before(until) {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, p.Pid, &info, unix.WSTOPPED|unix.WEXITED|unix.WNOWAIT|unix.WNOHANG, nil)
		if err == nil && info.Signo == int32(unix.SIGCHLD) {
			const childStopped = 5 // CLD_STOPPED from linux/siginfo.h
			return info.Code == childStopped
		}
		if err != nil && !errors.Is(err, unix.EINTR) {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	return false
}

func interventionReceipt(status int, killed bool, state *os.ProcessState) int {
	if state != nil {
		if state.Exited() {
			return 0 // A normal exit raced and won. Preserve the user's exit code.
		}
		if info, ok := state.Sys().(syscall.WaitStatus); killed && ok && info.Signaled() && info.Signal() == syscall.SIGKILL {
			return status
		}
	}
	return guestpty.Unverified
}

func reapDescendants() bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pid, err := unix.Wait4(-1, nil, unix.WNOHANG, nil)
		if errors.Is(err, unix.ECHILD) {
			return true
		}
		if errors.Is(err, unix.EINTR) || pid > 0 {
			continue
		}
		if err != nil {
			return false
		}
		tasks, err := os.ReadDir("/proc/self/task")
		if err != nil {
			return false
		}
		for _, task := range tasks {
			data, err := os.ReadFile("/proc/self/task/" + task.Name() + "/children")
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return false
			}
			for _, text := range strings.Fields(string(data)) {
				child, err := strconv.Atoi(text)
				if err != nil || child <= 1 || child == os.Getpid() {
					return false
				}
				// No concurrent Wait after cmd.Wait. An exited child stays
				// a zombie until the next wait4 and its PID cannot be reused.
				if err := unix.Kill(child, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					return false
				}
			}
		}
		time.Sleep(8 * time.Millisecond)
	}
	return false
}
