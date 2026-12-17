//go:build linux && !runisle_browser_fixture

package nativeguest

import (
	"strconv"
	"testing"
	"time"

	"runisle/internal/guestpty"
)

func TestExecutionBudget(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		total, expected uint64
		unit            uint32
	}{
		{0, 128, 1}, {1024 * mib, 128, 0}, {^uint64(0), 128, 4096},
		{112 * mib, 128, 1}, {192, 128, mib}, {224, 128, mib},
		{225, 129, mib}, {256 << 10, 160, 1024},
		{480 * mib, 360, 1}, {512, 384, mib}, {640, 480, mib},
		{1024, 768, mib}, {4 << 30, 768, 1},
	} {
		if got := executionMemoryLimit(tc.total, tc.unit); got != tc.expected*mib {
			t.Fatalf("total=%d unit=%d: %d, want %d", tc.total, tc.unit, got, tc.expected*mib)
		}
	}
	if fixtureMemoryLimit != strconv.Itoa(128*mib) || fixturePIDLimit != "64" {
		t.Fatal("internal operation or PID limits changed")
	}
	for total := uint64(225 * mib); total < 2<<30; total += 1_584_007 {
		budget := executionMemoryLimit(total, 1)
		if budget > 768*mib || budget < 128*mib || budget%4096 != 0 || total-budget < 96*mib || total-budget < total/4 {
			t.Fatalf("unsafe command allowance %d / %d", budget, total)
		}
	}
}

// Neither a live command nor a retained PTY permits a second cgroup.
// Exercise both public dispatch paths; no test starts any real process.
func TestExecutionBudgetExcludesConcurrentJobs(t *testing.T) {
	for _, state := range []string{"running", "poisoned", "snapshot", "shutdown"} {
		t.Run(state, func(t *testing.T) {
			a := &agent{ready: Ready{Incarnation: "guest"}, running: state == "running", poisoned: state == "poisoned", shuttingDown: state == "shutdown"}
			if state == "snapshot" {
				a.snapshotToken = "checkpoint"
			}
			cmd := &Command{Executable: "/bin/sh", Directory: Workspace, Timeout: time.Minute}
			if result := a.start(Request{Action: "exec", Tag: "fresh", Command: cmd}); result.Error != "GUEST_BUSY" {
				t.Fatalf("exec ignored exclusivity: %s", result.Error)
			}
			tty := &guestpty.Request{ID: "terminal", Incarnation: "guest", Executable: cmd.Executable, Directory: Workspace, Deadline: time.Now().Add(time.Minute), Rows: 24, Cols: 80}
			if result := a.openTerminal(tty); result.Error != "GUEST_BUSY" {
				t.Fatalf("PTY ignored exclusivity: %s", result.Error)
			}
		})
	}
}
