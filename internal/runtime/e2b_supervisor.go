package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"runisle/internal/guestpty"
)

func (e *E2B) supportsSupervisor(d e2bInstance) bool {
	return e.user == "runisle" && e.AllowsGuestWorkspace() && strings.TrimPrefix(d.EnvdVersion, "v") == "0.10.0" &&
		d.State == "running" && d.EnvdToken != ""
}

// A legacy helper must not disable existing checkpoint or file operations.
func (e *E2B) probeSupervised(ctx context.Context, d e2bInstance) bool {
	if !e.supportsSupervisor(d) {
		return false
	}
	exit, err := e.startProcess(ctx, d, Command{Executable: e2bWorkspaceHelper, Args: []string{guestpty.SupervisorMode, "probe"},
		Directory: "/", PTY: &TerminalSize{Rows: 24, Columns: 80}, Timeout: 2 * time.Second})
	return err == nil && exit.Code == 0 && !exit.Truncated && strings.TrimSpace(exit.Stdout) == guestpty.SupervisorVersion && exit.Stderr == ""
}

func (e *E2B) supervisedGuest(ctx context.Context, ref Ref) (e2bInstance, error) {
	d, err := e.owned(ctx, ref)
	if err != nil {
		return d, err
	}
	if !e.supportsSupervisor(d) {
		return e2bInstance{}, &Error{Code: "UNSUPPORTED_CAPABILITY", Message: "This Guest requires a verified envd terminal and process supervisor.", Status: 422}
	}
	return d, nil
}

func supervisedCommand(input Command, mode string) Command {
	input.Args = append([]string{guestpty.SupervisorMode, mode, input.Timeout.String(), input.Executable}, input.Args...)
	input.Executable = e2bWorkspaceHelper
	input.Timeout += 3 * time.Second
	return input
}

func (e *E2B) processCall(ctx context.Context, d e2bInstance, method string, input any) error {
	raw, err := json.Marshal(input)
	if err != nil || len(raw) > maxConnectMessage {
		return protocolFailure()
	}
	req, err := e.guestRequest(ctx, d, http.MethodPost, "/process.Process/"+method, nil, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	setEnvdDeadline(req, 3*time.Second)
	response, err := e.http.Do(req)
	if err != nil {
		return transportFailure()
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return responseFailure(response)
	}
	var ack map[string]any
	if decodeBody(response.Body, &ack) != nil || ack == nil || len(ack) != 0 {
		return protocolFailure()
	}
	return nil
}

func parseSupervisedExit(exit Exit, err error, reconnected bool) (Exit, error) {
	if err != nil {
		return exit, err
	}
	switch exit.Code {
	case guestpty.Cancelled:
		exit.Cancelled = true
	case guestpty.TimedOut:
		exit.TimedOut = true
	case guestpty.Unverified:
		return exit, &Error{Code: "EXECUTION_CLEANUP_UNVERIFIED", Message: "The Guest did not confirm completion and process cleanup.", Status: 502}
	case guestpty.EscapedExit:
		n := len(exit.Stderr)
		if reconnected || exit.Truncated || n < 3 {
			return exit, protocolFailure()
		}
		code, err := strconv.Atoi(exit.Stderr[n-3:])
		if err != nil || code < guestpty.Cancelled || code > guestpty.EscapedExit {
			return exit, protocolFailure()
		}
		exit.Code, exit.Stderr = code, exit.Stderr[:n-3]
	}
	if reconnected {
		exit.Truncated = true
	}
	return exit, nil
}

func (e *E2B) SupervisedExec(ctx context.Context, ref Ref, command Command) (Exit, error) {
	d, err := e.supervisedGuest(ctx, ref)
	if err != nil {
		return Exit{}, err
	}
	supervised := supervisedCommand(command, "exec")
	exit, err := e.connectStream(ctx, d, "/process.Process/Start", envdStartStdin(supervised, true), supervised.Timeout)
	return parseSupervisedExit(exit, err, false)
}

func (e *E2B) ReconnectSupervised(ctx context.Context, ref Ref, tag string, stop bool) (Exit, error) {
	d, err := e.supervisedGuest(ctx, ref)
	if err != nil {
		return Exit{}, err
	}
	if stop {
		// SIGTERM and SIGHUP can originate in a command. Only the supervisor
		// reads stdin, and accepts one stop request in its lifetime.
		err = e.processCall(ctx, d, "SendInput", map[string]any{"process": processSelector(tag),
			"input": map[string]any{"stdin": []byte{guestpty.CancelInput}}})
		if err != nil && !IsMissing(err) && !IsUncertain(err) {
			return Exit{}, err
		}
	}
	exit, err := e.connectStream(ctx, d, "/process.Process/Connect", map[string]any{"process": processSelector(tag)}, 5*time.Second)
	return parseSupervisedExit(exit, err, true)
}
