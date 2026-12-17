package runtime

import (
	"bufio"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"time"

	"runisle/internal/nativeguest"
)

func (n *Native) AllowsGracefulStop() bool { return n.cfg.GracefulStop }

func (n *Native) GracefulStop(ctx context.Context, ref Ref) error {
	if !n.AllowsGracefulStop() {
		return nativeProblem("UNSUPPORTED_CAPABILITY", "Graceful stop has not been enabled on this Native Host.", 422)
	}
	n.snapshotMu.Lock()
	defer n.snapshotMu.Unlock()
	vm, err := n.lookup(ref)
	if err != nil {
		return err
	}
	vm.mu.Lock()
	cleaned, stopped := vm.cleaned, vm.instance.GracefulShutdown
	vm.mu.Unlock()
	if stopped {
		if cleaned {
			return nil
		}
		vm.mu.Lock()
		defer vm.mu.Unlock()
		return n.stopAndPreserveLocked(ctx, vm, true)
	}
	if cleaned {
		return nativeProblem("NATIVE_SHUTDOWN_UNVERIFIED", "The Guest has no verified graceful stop receipt.", 503)
	}

	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	reply, err := n.guest(check, ref, nativeguest.Request{Action: "ready", Tag: nativeguest.ShutdownV1})
	if err != nil {
		return err
	}
	if reply.Ready == nil || reply.Ready.Version != nativeguest.Version || reply.Ready.Incarnation != ref.ID ||
		reply.Ready.MarkerSHA256 != vm.image.marker {
		return nativeProblem("UNSUPPORTED_CAPABILITY", "The pinned Native Guest has not reported graceful shutdown support.", 422)
	}
	protocol := reply.Ready.ShutdownProtocol
	if protocol != "" && protocol != nativeguest.ShutdownV1 {
		return nativeProblem("UNSUPPORTED_CAPABILITY", "The Guest reports an unsupported shutdown protocol.", 422)
	}
	conn, reader, err := n.dialGuest(check, ref)
	if err != nil {
		return err
	}
	defer conn.Close()
	// Capture the exit and persist its receipt under one lock. A concurrent Get
	// observing vm.done must not publish a generic stopped claim first.
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if vm.cleaned || vm.instance.ID != ref.ID || !time.Now().Before(vm.instance.EndAt) || check.Err() != nil {
		return nativeUnknown()
	}
	if err := requestShutdown(conn, reader, ref.ID, protocol); err != nil {
		return err
	}
	cleanup, stop := context.WithDeadline(context.WithoutCancel(ctx), shutdownDeadline(vm.instance.EndAt))
	defer stop()
	select {
	case <-vm.done:
	case <-cleanup.Done():
		return nativeUnknown()
	}
	if vm.cleaned || vm.command == nil || vm.command.ProcessState == nil || !vm.command.ProcessState.Success() {
		return nativeProblem("NATIVE_SHUTDOWN_UNVERIFIED", "The VMM has no verified graceful exit.", 503)
	}
	vm.instance.GracefulShutdown = true
	return n.stopAndPreserveLocked(cleanup, vm, true)
}

func shutdownDeadline(end time.Time) time.Time {
	now := time.Now().Add(8 * time.Second)
	if end.Before(now) {
		return end
	}
	return now
}

func requestShutdown(out io.Writer, in *bufio.Reader, id, protocol string) error {
	encoder := json.NewEncoder(out)
	if encoder.Encode(nativeguest.Request{Action: "shutdown", Incarnation: id, Tag: protocol}) != nil {
		return nativeUnknown()
	}
	// Both protocol versions serialize an explicit Error string and empty
	// response fields. A null, empty or unrelated frame proves nothing.
	var reply struct {
		Error             *string
		Exit, Ready, File *json.RawMessage
		ShutdownChallenge string
	}
	if nativeguest.ReadFrame(in, &reply, 4096) != nil || reply.Error == nil ||
		reply.Exit != nil || reply.Ready != nil || reply.File != nil {
		return nativeUnknown()
	}
	switch *reply.Error {
	case "":
	case "INVALID_ARGUMENT", "GUEST_SHUTDOWN_SYNC_FAILED", "GUEST_CLEANUP_UNVERIFIED":
		return nativeProblem(*reply.Error, "The Native Guest could not confirm workspace sync and shutdown.", 422)
	default:
		return nativeUnknown()
	}
	if protocol == "" && reply.ShutdownChallenge == "" {
		return nil
	}
	if protocol != nativeguest.ShutdownV1 || len(reply.ShutdownChallenge) != 32 {
		return nativeUnknown()
	}
	if _, err := hex.DecodeString(reply.ShutdownChallenge); err != nil {
		return nativeUnknown()
	}
	if encoder.Encode(nativeguest.Request{Action: "shutdown_ack", Incarnation: id, Tag: reply.ShutdownChallenge}) != nil {
		return nativeUnknown()
	}
	return nil
}
