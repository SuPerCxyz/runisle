package guestdebug

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAdapterLaunchBreakpointsAndVariables(t *testing.T) {
	for _, adapter := range []string{Delve, Debugpy} {
		t.Run(adapter, func(t *testing.T) {
			executable := os.Getenv("RUNISLE_DEBUG_TEST_PYTHON")
			if adapter == Delve {
				executable = os.Getenv("RUNISLE_DEBUG_TEST_DELVE")
			}
			if executable == "" {
				t.Skip("opt-in test with pinned adapter fixture")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			t.Cleanup(cancel)
			dir := t.TempDir()
			spec := Start{Adapter: adapter, WorkingDir: "."}
			var stdin io.Writer
			var stdout io.Reader
			var closer func()
			var cmd *exec.Cmd
			if adapter == Delve {
				source := "package main\n\nfunc main() {\n\tanswer := 27\n\tprintln(answer)\n\tprintln(answer+1)\n}\n"
				if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0600); err != nil {
					t.Fatal(err)
				}
				build := exec.CommandContext(ctx, "go", "build", "-gcflags=all=-N -l", "-o", filepath.Join(dir, "test-bin"), filepath.Join(dir, "main.go"))
				if out, err := build.CombinedOutput(); err != nil {
					t.Fatalf("build fixture: %v %s", err, out)
				}
				name := filepath.Join(dir, "dap.sock")
				listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = listener.Close() })
				deadline, _ := ctx.Deadline()
				_ = listener.SetDeadline(deadline)
				cmd = exec.CommandContext(ctx, executable, "dap", "--client-addr=unix:"+name)
				cmd.Dir = dir
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				connection, err := listener.AcceptUnix()
				if err != nil {
					t.Fatal(err)
				}
				_ = connection.SetDeadline(deadline)
				stdin, stdout, closer = connection, connection, func() { _ = connection.Close() }
				spec.Program, spec.Breakpoints = "test-bin", []Breakpoint{{Path: "main.go", Line: 5}}
			} else {
				source := "def main():\n    answer = 27\n    print(answer)\n    print(answer + 1)\n\nmain()\n"
				if err := os.WriteFile(filepath.Join(dir, "program.py"), []byte(source), 0600); err != nil {
					t.Fatal(err)
				}
				cmd = exec.CommandContext(ctx, executable, "-m", "debugpy.adapter")
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "PYTHONPATH="+os.Getenv("RUNISLE_DEBUG_TEST_PYTHONPATH"))
				write, err := cmd.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				read, err := cmd.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				stdin, stdout, closer = write, read, func() { _ = write.Close(); _ = read.Close() }
				spec.Program, spec.Breakpoints = "program.py", []Breakpoint{{Path: "program.py", Line: 3}}
			}
			t.Cleanup(func() { closer(); cancel(); _ = cmd.Wait() })
			c := NewClient(ctx, stdout, stdin)
			if err := c.Launch(ctx, spec, dir, executable); err != nil {
				t.Fatal(err)
			}
			wait := func(reason string) View {
				t.Helper()
				for c.View().State != "paused" || reason != "" && c.View().Event != reason {
					if err := c.receive(ctx); err != nil {
						t.Fatalf("wait for %s from %v: %v", reason, c.View(), err)
					}
				}
				return c.View()
			}
			first := wait("")
			if first.Event != "breakpoint" {
				if err := c.Advance(ctx, "continue"); err != nil {
					t.Fatal(err)
				}
				wait("breakpoint")
			}
			view, err := c.Inspect(ctx, dir, nil, false)
			if err != nil || len(view.Frames) == 0 || view.Frames[0].Line != spec.Breakpoints[0].Line {
				t.Fatalf("inspect: %+v %v", view, err)
			}
			frame := view.Frames[0].ID
			view, err = c.Inspect(ctx, dir, &frame, true)
			if err != nil || len(view.Frames) == 0 || view.Frames[0].ID != frame {
				t.Fatalf("inspect selected frame: %+v %v", view, err)
			}
			found := false
			for _, variable := range view.Variables {
				if variable.Name == "answer" && strings.Contains(variable.Value, "27") {
					found = true
				}
			}
			if !found {
				t.Fatalf("local variable missing: %+v", view.Variables)
			}
			if err := c.Advance(ctx, "evaluate"); !errors.Is(err, ErrRejected) {
				t.Fatal("arbitrary evaluate passed the adapter gate")
			}
			if err := c.Advance(ctx, "next"); err != nil {
				t.Fatal(err)
			}
			wait("step")
			next, err := c.Inspect(ctx, dir, nil, false)
			if err != nil || len(next.Frames) == 0 || next.Frames[0].Line == view.Frames[0].Line {
				t.Fatalf("next: %+v %v", next, err)
			}
			if _, err = c.Inspect(ctx, dir, &frame, true); !errors.Is(err, ErrRejected) {
				t.Fatalf("stale frame was accepted after resuming: %v", err)
			}
		})
	}
}
