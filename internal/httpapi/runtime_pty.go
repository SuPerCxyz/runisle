package httpapi

import (
	"encoding/base64"
	"net/http"

	"runisle/internal/guestpty"
	"runisle/internal/platform"
)

func (s *Server) sandboxPTYRoutes(mux *http.ServeMux) {
	executable := map[string]any{"type": "string", "maxLength": 4096}
	size := ptySizeSchema()
	open := jsonObject(map[string]any{
		"executable": executable, "args": map[string]any{"type": "array", "items": executable, "maxItems": 64},
		"working_dir": executable, "rows": size, "cols": size,
	}, "executable", "working_dir", "rows", "cols")
	input := jsonObject(map[string]any{
		"input":    map[string]any{"type": "string", "contentEncoding": "base64"},
		"sequence": map[string]any{"type": "integer", "minimum": 0, "maximum": guestpty.MaxSequence - 1},
	}, "input", "sequence")
	resize := jsonObject(map[string]any{"rows": size, "cols": size}, "rows", "cols")
	s.handle(mux, "POST /api/v1/sandboxes/{id}/ptys", "sandbox.pty.open", "", 200, true, false, open, s.openPTY)
	s.handle(mux, "GET /api/v1/sandboxes/{id}/ptys/{pty}", "sandbox.pty.read", "", 200, false, false, nil, s.readPTY)
	s.handleSized(mux, "POST /api/v1/sandboxes/{id}/ptys/{pty}/input", "sandbox.pty.write", "", 200, true, false, input, 128<<10, s.writePTY)
	s.handle(mux, "POST /api/v1/sandboxes/{id}/ptys/{pty}/size", "sandbox.pty.resize", "", 200, true, false, resize, s.resizePTY)
	s.handle(mux, "DELETE /api/v1/sandboxes/{id}/ptys/{pty}", "sandbox.pty.close", "sandbox_pty_close", 202, true, false, nil, s.closePTY)
}

func ptySizeSchema() schema {
	return schema{"type": "integer", "minimum": 1, "maximum": guestpty.MaxSize}
}

func ptyViewSchema() schema {
	size := ptySizeSchema()
	return closedObject(schema{"pty_id": id, "state": stringEnum(guestpty.Running, guestpty.Exited, guestpty.Closed,
		guestpty.Expired, guestpty.Lost), "rows": size, "cols": size,
		"output":        schema{"type": "string", "contentEncoding": "base64", "maxLength": base64.StdEncoding.EncodedLen(guestpty.MaxOutput)},
		"output_cursor": ptyCursorSchema(), "truncated": booleanSchema, "next_input_sequence": nonnegative, "eof": booleanSchema}, nil)
}

func ptyCursorSchema() schema {
	return schema{"type": "string", "pattern": "^(0|[1-9][0-9]{0,18})$"}
}

func (s *Server) openPTY(w http.ResponseWriter, r request) (response, error) {
	w.Header().Set("Cache-Control", "no-store")
	input, err := body[platform.OpenPTY](r)
	if err != nil {
		return response{}, err
	}
	if input.Version != nil {
		return response{}, platform.Invalid("The expected Sandbox version uses the If-Match header.")
	}
	input.Version, err = r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	state, err := s.service.OpenSandboxPTY(r.Context(), r.command(), r.PathValue("id"), input)
	return response{status: http.StatusOK, data: state}, err
}

func (s *Server) readPTY(w http.ResponseWriter, r request) (response, error) {
	w.Header().Set("Cache-Control", "no-store")
	query := r.URL.Query()
	cursor := query.Get("cursor")
	if len(query) > 1 || (len(query) == 1 && len(query["cursor"]) != 1) {
		return response{}, platform.Invalid("The terminal read accepts a single cursor.")
	}
	state, err := s.service.ReadSandboxPTY(r.Context(), r.Actor, r.PathValue("id"), r.PathValue("pty"), cursor)
	return response{status: http.StatusOK, data: state}, err
}

func (s *Server) writePTY(w http.ResponseWriter, r request) (response, error) {
	w.Header().Set("Cache-Control", "no-store")
	body, err := body[struct {
		Input    *string `json:"input"`
		Sequence *int64  `json:"sequence"`
	}](r)
	if err != nil {
		return response{}, err
	}
	if body.Input == nil || body.Sequence == nil || len(*body.Input) > base64.StdEncoding.EncodedLen(guestpty.MaxInput) {
		return response{}, platform.Invalid("Terminal input and sequence are required.")
	}
	input, err := base64.StdEncoding.Strict().DecodeString(*body.Input)
	if err != nil {
		return response{}, platform.Invalid("Terminal input must be standard base64.")
	}
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	state, err := s.service.WriteSandboxPTY(r.Context(), r.command(), r.PathValue("id"), r.PathValue("pty"),
		*body.Sequence, input, version)
	return response{status: http.StatusOK, data: state}, err
}

func (s *Server) resizePTY(w http.ResponseWriter, r request) (response, error) {
	w.Header().Set("Cache-Control", "no-store")
	input, err := body[struct {
		Rows int `json:"rows"`
		Cols int `json:"cols"`
	}](r)
	if err != nil {
		return response{}, err
	}
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	state, err := s.service.ResizeSandboxPTY(r.Context(), r.command(), r.PathValue("id"), r.PathValue("pty"), input.Rows, input.Cols, version)
	return response{status: http.StatusOK, data: state}, err
}

func (s *Server) closePTY(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	op, err := s.service.CloseSandboxPTY(r.Context(), r.command(), r.PathValue("id"), r.PathValue("pty"), version)
	return response{status: http.StatusAccepted, data: op, version: op.Version}, err
}
