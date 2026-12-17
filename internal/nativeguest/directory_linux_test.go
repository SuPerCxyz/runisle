package nativeguest

import (
	"errors"
	"os"
	"strings"
	"testing"

	"runisle/internal/guestarchive"
)

func TestDirectoryNativeFences(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	a := agent{root: root, ready: Ready{Incarnation: "first"}}
	invoke := func(q guestarchive.DirectoryRequest, want string) *guestarchive.DirectoryResult {
		t.Helper()
		reply := a.dispatch(Request{Action: "directory", Incarnation: "first", Directory: &q})
		if reply.Error != want || (want == "") != (reply.Directory != nil) {
			t.Fatalf("unexpected directory result %q, wanted %q", reply.Error, want)
		}
		return reply.Directory
	}
	q := guestarchive.DirectoryRequest{Action: "delete", Path: "target", Tag: digest([]byte("receipt")), Scope: digest([]byte("scope"))}
	if err := root.WriteFile(q.Path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	wrong := strings.Repeat("0", 64)
	q.Expected = &wrong
	invoke(q, "SYNC_CONFLICT")
	right := digest([]byte("old"))
	q.Expected = &right
	a.running = true
	invoke(q, "GUEST_BUSY")
	a.running = false
	a.snapshotToken = "pre"
	invoke(q, "GUEST_BUSY")
	a.snapshotToken = ""
	if got := a.dispatch(Request{Action: "directory", Directory: &q, Incarnation: "second"}); got.Error != "SYNC_CONFLICT" {
		t.Fatal(got.Error)
	}
	invoke(q, "")
	if _, err := root.Lstat(q.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("confirmed deletion did not remove target")
	}
	if err := root.WriteFile(q.Path, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(q, "")
	if raw, err := root.ReadFile(q.Path); err != nil || string(raw) != "new" {
		t.Fatal("replay removed a replacement file")
	}
	q.Expected = nil
	invoke(q, "IDEMPOTENCY_CONFLICT")
	q.Path = "root"
	q.Tag = digest([]byte("root"))
	if err := root.Mkdir(q.Path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("root/ordinary", []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(q, "SYNC_CONFLICT")
	q.Recursive = true
	if err := root.Symlink("../target", "root/link"); err != nil {
		t.Fatal(err)
	}
	invoke(q, "INVALID_ARGUMENT")
	if err := root.Remove("root/link"); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir("root/.git", 0700); err != nil {
		t.Fatal(err)
	}
	invoke(q, "INVALID_ARGUMENT")
	if _, err := root.Lstat("root/ordinary"); err != nil {
		t.Fatal("a protected subtree caused partial deletion")
	}
	if err := root.Remove("root/.git"); err != nil {
		t.Fatal(err)
	}
	invoke(q, "")
	if _, err := root.Lstat(q.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recursive deletion did not remove root")
	}
}

func TestInspectGuestBoundaries(t *testing.T) {
	if processState("12 (secret ) process) S 1 2 3") != "sleeping" || processState("bad-data") != "" {
		t.Fatal("untrusted process state parsing")
	}
	if total, idle, ok := cpuTicks("cpu 10 2 3 30 4 2 1 1 8 2\ncpu0 0"); !ok || total != 53 || idle != 34 {
		t.Fatal("invalid CPU counters", total, idle)
	}
	a := agent{ready: Ready{Incarnation: "mine"}}
	if r := a.dispatch(Request{Action: "processes", Incarnation: "other"}); r.Error != "SYNC_CONFLICT" {
		t.Fatal("stale incarnation")
	}
	if r := a.dispatch(Request{Action: "processes", Incarnation: "mine"}); r.Inspection == nil || r.Inspection.Processes == nil || len(r.Inspection.Processes) != 0 {
		t.Fatal("idle guest must not expose system processes")
	}
	a.poisoned = true
	if r := a.dispatch(Request{Action: "metrics", Incarnation: "mine"}); r.Error != "GUEST_BUSY" {
		t.Fatal("unverified guest")
	}
}
