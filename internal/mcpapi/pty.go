package mcpapi

import (
	"context"

	"runisle/internal/platform"
)

// The legacy tools use the existing PtySession schema. REST also exposes the
// measured dimensions, input sequence and the end-of-stream indicator.
func terminalResult(view platform.TerminalView, err error) (string, any, error) {
	return success(map[string]any{"pty_id": view.ID, "state": view.State, "output": view.Output,
		"output_cursor": view.Cursor, "truncated": view.Truncated}, err)
}

func (s *toolsServer) openPTY(ctx context.Context, call caller, a arguments) (string, any, error) {
	if refs, _ := a["secret_env_refs"].([]any); len(refs) != 0 {
		return "", nil, platform.Unsupported("Secret environment bindings are unavailable for Guest terminals.")
	}
	input, err := decode[platform.OpenPTY](a)
	if err != nil {
		return "", nil, platform.Invalid("Invalid Guest terminal configuration.")
	}
	return terminalResult(s.service.OpenSandboxPTY(ctx, a.command(call), a.text("sandbox_id"), input))
}

func (s *toolsServer) writePTY(ctx context.Context, call caller, a arguments) (string, any, error) {
	return terminalResult(s.service.WriteSandboxPTY(ctx, a.command(call), a.text("sandbox_id"), a.text("pty_id"),
		int64(a.integer("sequence", -1)), []byte(a.text("input")), a.optionalInt("expected_version")))
}

func (s *toolsServer) resizePTY(ctx context.Context, call caller, a arguments) (string, any, error) {
	return terminalResult(s.service.ResizeSandboxPTY(ctx, a.command(call), a.text("sandbox_id"), a.text("pty_id"),
		a.integer("rows", 0), a.integer("cols", 0), a.optionalInt("expected_version")))
}

func (s *toolsServer) closePTY(ctx context.Context, call caller, a arguments) (string, any, error) {
	return operationResult(s.service.CloseSandboxPTY(ctx, a.command(call), a.text("sandbox_id"), a.text("pty_id"),
		a.optionalInt("expected_version")))
}
