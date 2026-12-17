package nativeguest

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func (a *agent) snapshot(req Request) Response {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !tokenPattern.MatchString(req.Tag) {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	if a.running || a.poisoned || a.workspaceBinding != nil || a.shuttingDown {
		return Response{Error: "GUEST_BUSY"}
	}
	if req.Action == "snapshot_prepare" {
		if a.snapshotToken != "" && a.snapshotToken != req.Tag {
			return Response{Error: "GUEST_BUSY"}
		}
		if _, err := os.Stat(groupPath); !errors.Is(err, os.ErrNotExist) {
			return Response{Error: "GUEST_CLEANUP_UNVERIFIED"}
		}
		dir, err := a.root.Open(".")
		if err != nil {
			return Response{Error: "GUEST_FLUSH_FAILED"}
		}
		if err := errors.Join(unix.Syncfs(int(dir.Fd())), dir.Close()); err != nil {
			return Response{Error: "GUEST_FLUSH_FAILED"}
		}
		a.snapshotToken = req.Tag
		return Response{}
	}
	if req.Action == "snapshot_release" && a.snapshotToken == "" {
		return Response{}
	}
	if a.snapshotToken != req.Tag {
		return Response{Error: "SYNC_CONFLICT"}
	}
	if req.Action == "snapshot_rebind" {
		if !tokenPattern.MatchString(req.Incarnation) || req.Incarnation == a.ready.Incarnation {
			return Response{Error: "INVALID_ARGUMENT"}
		}
		a.ready.Incarnation = req.Incarnation
		clear(a.executions)
		a.order = nil
		clear(a.receipts)
		clear(a.directories)
		clear(a.terminals)
		a.lastTerminal = nil
	}
	a.snapshotToken = ""
	return Response{}
}
