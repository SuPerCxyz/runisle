package nativeguest

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"time"

	"golang.org/x/sys/unix"
)

// Only the Host CID can request poweroff. The bound incarnation prevents a
// stale Host RPC from stopping a different Guest at a reused socket path.
func (a *agent) prepareShutdown(incarnation string) (result Response) {
	a.mu.Lock()
	if incarnation != a.ready.Incarnation || a.snapshotToken != "" || a.shuttingDown {
		a.mu.Unlock()
		return Response{Error: "INVALID_ARGUMENT"}
	}
	a.shuttingDown = true
	defer func() {
		if result.Error != "" {
			a.abortShutdown()
		}
	}()
	var waiting []<-chan struct{}
	for _, work := range a.executions {
		work.cancel()
		waiting = append(waiting, work.done)
	}
	if session := a.debug; session != nil {
		session.cancel()
		waiting = append(waiting, session.done)
	}
	if terminal := a.lastTerminal; terminal != nil {
		terminal.cancel()
		waiting = append(waiting, terminal.done)
	}
	a.mu.Unlock()

	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for _, done := range waiting {
		select {
		case <-done:
		case <-timer.C:
			return Response{Error: "GUEST_CLEANUP_UNVERIFIED"}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running || a.poisoned {
		return Response{Error: "GUEST_CLEANUP_UNVERIFIED"}
	}
	workspace, err := a.root.Open(".")
	if err != nil {
		return Response{Error: "GUEST_SHUTDOWN_SYNC_FAILED"}
	}
	defer workspace.Close()
	if err := unix.Syncfs(int(workspace.Fd())); err != nil {
		return Response{Error: "GUEST_SHUTDOWN_SYNC_FAILED"}
	}
	return Response{}
}

func (a *agent) abortShutdown() {
	a.mu.Lock()
	a.shuttingDown = false
	a.mu.Unlock()
}

// Do not reset the VMM while the Host is still waiting for the sync receipt.
// The caller sets a finite deadline on the accepted, Host-only vsock stream.
func (a *agent) confirmShutdown(out io.Writer, in *bufio.Reader, req Request) bool {
	encoder := json.NewEncoder(out)
	if req.Tag != "" && req.Tag != ShutdownV1 {
		_ = encoder.Encode(Response{Error: "INVALID_ARGUMENT"})
		return false
	}
	reply := a.prepareShutdown(req.Incarnation)
	if reply.Error != "" {
		_ = encoder.Encode(reply)
		return false
	}
	if req.Tag == ShutdownV1 {
		var nonce [16]byte
		rand.Read(nonce[:])
		reply.ShutdownChallenge = hex.EncodeToString(nonce[:])
	}
	if encoder.Encode(reply) != nil {
		a.abortShutdown()
		return false
	}
	if req.Tag == "" {
		return true
	}
	var ack Request
	if ReadFrame(in, &ack, 1024) != nil || ack.Action != "shutdown_ack" ||
		ack.Incarnation != req.Incarnation || ack.Tag != reply.ShutdownChallenge {
		a.abortShutdown()
		return false
	}
	return true
}
