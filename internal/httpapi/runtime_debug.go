package httpapi

import (
	"net/http"
	"strconv"

	"runisle/internal/platform"
)

func (s *Server) sandboxDebugRoutes(mux *http.ServeMux) {
	s.handle(mux, "POST /api/v1/sandboxes/{id}/debug-sessions", "sandbox.debug.start", "debug_session_start", 201, true, false, nil, s.startDebug)
	s.handle(mux, "GET /api/v1/debug-sessions/{id}", "sandbox.debug.get", "debug_session_get", 200, false, false, nil, s.getDebug)
	s.handle(mux, "POST /api/v1/debug-sessions/{id}/actions", "sandbox.debug.action", "debug_session_action", 200, true, false, nil, s.changeDebug)
	s.handle(mux, "DELETE /api/v1/debug-sessions/{id}", "sandbox.debug.stop", "debug_session_stop", 202, true, false, nil, s.stopDebug)
}

func readDebugInput(r request, identity, id string) (map[string]any, error) {
	fields, err := body[map[string]any](r)
	if err != nil || fields == nil {
		return nil, platform.Invalid("Expected a debug request object.")
	}
	for _, key := range []string{identity, "expected_version", "approval_token", "idempotency_key"} {
		if _, ok := fields[key]; ok {
			return nil, platform.Invalid("Use the debug resource path and request headers for identity and version.")
		}
	}
	version, err := r.matchVersion(false)
	if err != nil {
		return nil, err
	}
	fields[identity], fields["idempotency_key"] = id, r.command().Key
	if version != nil {
		fields["expected_version"] = *version
	}
	return fields, nil
}

func (s *Server) startDebug(_ http.ResponseWriter, r request) (response, error) {
	id := r.PathValue("id")
	fields, err := readDebugInput(r, "sandbox_id", id)
	if err != nil {
		return response{}, err
	}
	if err := s.checkInput("debug_session_start", fields); err != nil {
		return response{}, err
	}
	input, err := cast[platform.StartDebug](fields)
	if err != nil {
		return response{}, platform.Invalid("Invalid debug launch inputs.")
	}
	view, err := s.service.StartDebugSession(r.Context(), r.command(), id, input)
	return response{status: 201, data: view}, err
}

func (s *Server) getDebug(_ http.ResponseWriter, r request) (response, error) {
	query := r.URL.Query()
	var vars bool
	var frame *int
	for field, values := range query {
		if len(values) != 1 {
			return response{}, platform.Invalid("Invalid debug query.")
		}
		switch field {
		case "include_variables":
			value, err := strconv.ParseBool(values[0])
			if err != nil {
				return response{}, platform.Invalid("Invalid debug variable selection.")
			}
			vars = value
		case "frame_id":
			value, err := strconv.ParseInt(values[0], 10, 32)
			if err != nil || value < 0 {
				return response{}, platform.Invalid("Invalid debug stack frame.")
			}
			converted := int(value)
			frame = &converted
		default:
			return response{}, platform.Invalid("Invalid debug query.")
		}
	}
	view, err := s.service.GetDebugSession(r.Context(), r.Actor, r.PathValue("id"), vars, frame)
	return response{status: 200, data: view}, err
}

func (s *Server) changeDebug(_ http.ResponseWriter, r request) (response, error) {
	id := r.PathValue("id")
	fields, err := readDebugInput(r, "debug_session_id", id)
	if err != nil {
		return response{}, err
	}
	if err := s.checkInput("debug_session_action", fields); err != nil {
		return response{}, err
	}
	input, err := cast[platform.ChangeDebug](fields)
	if err != nil {
		return response{}, platform.Invalid("Invalid debug action inputs.")
	}
	view, err := s.service.ChangeDebugSession(r.Context(), r.command(), id, input)
	return response{status: 200, data: view}, err
}

func (s *Server) stopDebug(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	op, err := s.service.StopDebugSession(r.Context(), r.command(), r.PathValue("id"), version)
	return response{status: 202, data: op, version: op.Version}, err
}
