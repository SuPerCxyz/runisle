package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"runisle/internal/guestpty"
)

func TestSupervisorProcess(t *testing.T) {
	if len(os.Args) < 3 || os.Args[1] != "-test.run=^TestSupervisorProcess$" || os.Args[2] != "--" {
		return
	}
	os.Exit(supervise(os.Args[3:]))
}

func TestSupervisorCancelExitRace(t *testing.T) {
	success := exec.Command("/bin/sh", "-c", "exit 17")
	_ = success.Run()
	if success.ProcessState == nil || interventionReceipt(guestpty.Cancelled, true, success.ProcessState) != 0 {
		t.Fatal("a completed user exit was masked by a late cancel")
	}
	terminated := exec.Command("/bin/sh", "-c", "kill -TERM $$")
	_ = terminated.Run()
	if terminated.ProcessState == nil || interventionReceipt(guestpty.Cancelled, true, terminated.ProcessState) != guestpty.Unverified {
		t.Fatal("a signal was attributed to the cancel command")
	}
}

func TestSupervisorExec(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged Guest semantics")
	}
	for _, item := range []struct {
		name, code string
		stop       bool
		want       int
	}{
		{"normal", "exit 9", false, 9},
		{"reserved", "exit 221", false, guestpty.EscapedExit},
		{"timeout", "sleep 8", false, guestpty.TimedOut},
		{"cancel", "! read line && test ! -r /proc/$PPID/fd/0 || exit 15; echo $$ > ready; sleep 8", true, guestpty.Cancelled},
		{"hup", "kill -HUP $PPID; sleep 8", false, guestpty.Unverified},
		{"term", "kill -TERM $PPID; sleep 8", false, guestpty.Unverified},
	} {
		t.Run(item.name, func(t *testing.T) {
			parent, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			child := exec.CommandContext(parent, os.Args[0], "-test.run=^TestSupervisorProcess$", "--", "exec", "1s", "/bin/sh", "-c", item.code)
			child.Dir = t.TempDir()
			w, err := child.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			if item.stop {
				deadline := time.Now().Add(800 * time.Millisecond)
				for time.Now().Before(deadline) {
					if _, err := os.Stat(filepath.Join(child.Dir, "ready")); err == nil {
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				if _, err := w.Write([]byte{guestpty.CancelInput}); err != nil {
					t.Error(err)
				}
			}
			err = child.Wait()
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != item.want {
				t.Fatalf("unexpected receipt %v, expected %d", err, item.want)
			}
			if err := unix.Kill(child.Process.Pid, 0); !errors.Is(err, unix.ESRCH) {
				t.Fatal("supervisor still observable")
			}
		})
	}
}
