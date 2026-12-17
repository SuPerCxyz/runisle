package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	maxConnectMessage = 4 << 20
	maxStreamBytes    = 32 << 20
	maxExecutionOut   = 256 << 10
	guestBuildPath    = "/opt/runisle/share/build"
	legacyBuildPath   = "/usr/local/share/runisle-build"
)

func (e *E2B) Probe(ctx context.Context, ref Ref, markerSHA256 string) (Readiness, error) {
	var status Readiness
	data, err := e.owned(ctx, ref)
	if err != nil {
		return status, err
	}
	req, err := e.guestRequest(ctx, data, http.MethodGet, "/health", nil, nil)
	if err != nil {
		return status, err
	}
	resp, err := e.http.Do(req)
	if err != nil {
		return status, transportFailure()
	}
	if resp.StatusCode != http.StatusNoContent {
		defer resp.Body.Close()
		return status, responseFailure(resp)
	}
	resp.Body.Close()
	exit, err := e.startProcess(ctx, data, Command{Executable: "/usr/bin/id", Args: []string{"-u"}, Directory: "/", Timeout: 3 * time.Second})
	if err != nil {
		return status, err
	}
	uid, parseErr := strconv.ParseUint(strings.TrimSpace(exit.Stdout), 10, 32)
	if exit.Code != 0 || exit.Truncated || parseErr != nil || uid == 0 || data.EnvdVersion == "" {
		return status, &Error{Code: "GUEST_NOT_READY", Message: "The Guest did not confirm non-root execution and an envd version.", Status: 409}
	}
	status.GuestAgentReady = true
	markerPath := guestBuildPath
	marker, err := e.download(ctx, data, markerPath, 4096)
	if IsMissing(err) {
		markerPath = legacyBuildPath
		marker, err = e.download(ctx, data, markerPath, 4096)
	}
	if err != nil {
		return status, err
	}
	if err := e.verifyArtifactPermissions(ctx, data, markerPath); err != nil {
		return status, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(marker)) != markerSHA256 {
		return status, &Error{Code: "GUEST_BUILD_MISMATCH", Message: "The Guest build marker does not match the pinned template.", Status: 409}
	}
	if e.AllowsGuestWorkspace() {
		if err := e.verifyArtifactPermissions(ctx, data, e2bWorkspaceHelper); err != nil {
			return status, err
		}
		helper, err := e.download(ctx, data, e2bWorkspaceHelper, 16<<20)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(helper)) != e.helperHash {
			return status, &Error{Code: "GUEST_BUILD_MISMATCH", Message: "The Guest workspace helper does not match the pinned template.", Status: 409}
		}
	}
	status.PTYSupported = e.probeSupervised(ctx, data)
	status.BuildVerified = true
	return status, nil
}

func (e *E2B) verifyArtifactPermissions(ctx context.Context, sandbox e2bInstance, artifact string) error {
	paths := []string{artifact}
	for parent := path.Dir(artifact); ; parent = path.Dir(parent) {
		paths = append(paths, parent)
		if parent == "/" {
			break
		}
	}
	mode, err := e.startProcess(ctx, sandbox, Command{Executable: "/usr/bin/stat",
		Args: append([]string{"--format=%u:%f", "--"}, paths...), Directory: "/", Timeout: 3 * time.Second})
	if err != nil {
		return err
	}
	lines := strings.Fields(mode.Stdout)
	valid := mode.Code == 0 && !mode.Truncated && len(lines) == len(paths)
	for i, line := range lines {
		owner, rawMode, found := strings.Cut(line, ":")
		permissions, err := strconv.ParseUint(rawMode, 16, 32)
		expected := uint64(0040000)
		if i == 0 {
			expected = 0100000
		}
		valid = valid && found && err == nil && owner == "0" && permissions&0170000 == expected && permissions&0022 == 0
	}
	if !valid {
		return &Error{Code: "GUEST_BUILD_MISMATCH", Message: "A Guest build artifact or its parent path is writable or unverified.", Status: 409}
	}
	return nil
}

func (e *E2B) download(ctx context.Context, sandbox e2bInstance, path string, limit int64) ([]byte, error) {
	input, err := e.openDownload(ctx, sandbox, path)
	if err != nil {
		return nil, err
	}
	defer input.Close()
	payload, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil || int64(len(payload)) > limit {
		return nil, protocolFailure()
	}
	return payload, nil
}

func (e *E2B) openDownload(ctx context.Context, sandbox e2bInstance, path string) (io.ReadCloser, error) {
	query := url.Values{"path": {path}, "username": {e.user}}
	req, err := e.guestRequest(ctx, sandbox, http.MethodGet, "/files", query, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := e.http.Do(req)
	if err != nil {
		return nil, transportFailure()
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, responseFailure(resp)
	}
	return resp.Body, nil
}

func (e *E2B) Exec(ctx context.Context, ref Ref, command Command) (Exit, error) {
	sandbox, err := e.owned(ctx, ref)
	if err != nil {
		return Exit{}, err
	}
	return e.startProcess(ctx, sandbox, command)
}

func (e *E2B) startProcess(ctx context.Context, sandbox e2bInstance, command Command) (Exit, error) {
	return e.connectStream(ctx, sandbox, "/process.Process/Start", envdStart(command), command.Timeout)
}

func envdStart(command Command) any {
	return envdStartStdin(command, false)
}

func envdStartStdin(command Command, stdin bool) any {
	type process struct {
		Command string            `json:"cmd"`
		Args    []string          `json:"args,omitempty"`
		Env     map[string]string `json:"envs,omitempty"`
		Cwd     string            `json:"cwd"`
	}
	payload := struct {
		Process process                  `json:"process"`
		Tag     string                   `json:"tag,omitempty"`
		Stdin   bool                     `json:"stdin"`
		PTY     map[string]*TerminalSize `json:"pty,omitempty"`
	}{
		Process: process{Command: command.Executable, Args: command.Args, Env: command.Env, Cwd: command.Directory},
		Tag:     command.Tag,
		Stdin:   stdin,
	}
	if command.PTY != nil {
		payload.PTY = map[string]*TerminalSize{"size": command.PTY}
	}
	return payload
}

func processSelector(tag string) map[string]string { return map[string]string{"tag": tag} }

func (e *E2B) ReconnectExec(ctx context.Context, ref Ref, tag string) (Exit, error) {
	sandbox, err := e.owned(ctx, ref)
	if err != nil {
		return Exit{}, err
	}
	return e.connectStream(ctx, sandbox, "/process.Process/Connect", map[string]any{"process": processSelector(tag)}, 5*time.Second)
}

func (e *E2B) TerminateExec(ctx context.Context, ref Ref, tag string) error {
	sandbox, err := e.owned(ctx, ref)
	if err != nil {
		return err
	}
	input := map[string]any{"process": processSelector(tag), "signal": "SIGNAL_SIGKILL"}
	payload, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := e.guestRequest(ctx, sandbox, http.MethodPost, "/process.Process/SendSignal", nil, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	setEnvdDeadline(req, 3*time.Second)
	resp, err := e.http.Do(req)
	if err != nil {
		return transportFailure()
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return responseFailure(resp)
	}
	return nil
}

func (e *E2B) connectStream(ctx context.Context, data e2bInstance, path string, input any, timeout time.Duration) (Exit, error) {
	body, err := e.openEnvdStream(ctx, data, path, input, timeout)
	if err != nil {
		return Exit{}, err
	}
	defer body.Close()
	return readExit(io.LimitReader(body, maxStreamBytes))
}

func (e *E2B) openEnvdStream(ctx context.Context, data e2bInstance, path string, input any, timeout time.Duration) (io.ReadCloser, error) {
	payload, err := json.Marshal(input)
	if err != nil || len(payload) > maxConnectMessage {
		return nil, protocolFailure()
	}
	framed := make([]byte, 5+len(payload))
	binary.BigEndian.PutUint32(framed[1:5], uint32(len(payload)))
	copy(framed[5:], payload)
	req, err := e.guestRequest(ctx, data, http.MethodPost, path, nil, bytes.NewReader(framed))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/connect+json")
	setEnvdDeadline(req, timeout)
	resp, err := e.http.Do(req)
	if err != nil {
		return nil, transportFailure()
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, responseFailure(resp)
	}
	contentType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || contentType != "application/connect+json" {
		resp.Body.Close()
		return nil, protocolFailure()
	}
	return resp.Body, nil
}

type envdEvent struct {
	Event struct {
		Start *struct {
			PID uint32 `json:"pid"`
		} `json:"start"`
		Data *struct {
			Stdout []byte `json:"stdout"`
			Stderr []byte `json:"stderr"`
			PTY    []byte `json:"pty"`
		} `json:"data"`
		End *struct {
			Code   int    `json:"exitCode"`
			Exited bool   `json:"exited"`
			Error  string `json:"error"`
		} `json:"end"`
		Keepalive *struct{} `json:"keepalive"`
	} `json:"event"`
}

func readExit(stream io.Reader) (Exit, error) {
	return consumeEnvdStream(stream, nil)
}

func consumeEnvdStream(stream io.Reader, callback func(uint32, []byte) error) (exit Exit, resultErr error) {
	var stdout, stderr bytes.Buffer
	defer func() {
		exit.Stdout = strings.ToValidUTF8(stdout.String(), "\uFFFD")
		exit.Stderr = strings.ToValidUTF8(stderr.String(), "\uFFFD")
	}()
	var header [5]byte
	ended := false
	for {
		if _, err := io.ReadFull(stream, header[:]); err != nil {
			return exit, protocolFailure()
		}
		size := binary.BigEndian.Uint32(header[1:])
		if size == 0 || size > maxConnectMessage || (header[0] != 0 && header[0] != 2) {
			return exit, protocolFailure()
		}
		payload := make([]byte, size)
		if _, err := io.ReadFull(stream, payload); err != nil {
			return exit, protocolFailure()
		}
		if header[0] == 2 {
			var status struct {
				Error *struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(payload, &status); err != nil || bytes.Equal(bytes.TrimSpace(payload), []byte("null")) {
				return exit, protocolFailure()
			}
			if status.Error != nil {
				if status.Error.Code == "not_found" {
					return exit, &Error{Code: "PROVIDER_NOT_FOUND", Message: "The Guest process is no longer observable.", Status: 404}
				}
				if status.Error.Code == "deadline_exceeded" {
					return exit, &Error{Code: "EXECUTION_DEADLINE_UNKNOWN", Message: "The execution elapsed without a confirmed exit.", Status: 504, Uncertain: true}
				}
				return exit, protocolFailure()
			}
			if !ended {
				return exit, protocolFailure()
			}
			if _, err := io.ReadFull(stream, header[:1]); err != io.EOF {
				return exit, protocolFailure()
			}
			return exit, nil
		}
		if ended {
			return exit, protocolFailure()
		}
		var message envdEvent
		if err := json.Unmarshal(payload, &message); err != nil {
			return exit, protocolFailure()
		}
		event := message.Event
		switch {
		case event.Start != nil && exit.PID == 0 && event.Start.PID > 0:
			exit.PID = event.Start.PID
			if callback != nil {
				if err := callback(exit.PID, nil); err != nil {
					return exit, err
				}
			}
		case event.Data != nil && exit.PID != 0:
			if callback != nil {
				if len(event.Data.Stdout) > 0 || len(event.Data.Stderr) > 0 {
					return exit, protocolFailure()
				}
				if err := callback(exit.PID, event.Data.PTY); err != nil {
					return exit, err
				}
				continue
			}
			addOutput(&stdout, event.Data.Stdout, &exit.Truncated)
			addOutput(&stderr, event.Data.Stderr, &exit.Truncated)
			addOutput(&stdout, event.Data.PTY, &exit.Truncated)
		case event.End != nil && exit.PID != 0:
			if !event.End.Exited {
				return exit, &Error{Code: "EXECUTION_NO_NORMAL_EXIT", Message: "The Guest process terminated without a normal exit.", Status: 502}
			}
			exit.Code, ended = event.End.Code, true
		case event.Keepalive != nil:
		default:
			return exit, protocolFailure()
		}
	}
}

func addOutput(target *bytes.Buffer, value []byte, truncated *bool) {
	room := maxExecutionOut - target.Len()
	if len(value) > room {
		value = value[:room]
		*truncated = true
	}
	_, _ = target.Write(value)
}
