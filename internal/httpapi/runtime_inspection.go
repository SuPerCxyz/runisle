package httpapi

import (
	"net/http"
	"strconv"

	"runisle/internal/platform"
)

func (s *Server) sandboxInspectionRoutes(mux *http.ServeMux) {
	s.handle(mux, "GET /api/v1/sandboxes/{id}/logs", "sandbox.logs", "sandbox_logs_get", 200, false, false, nil, s.inspectSandbox("sandbox_logs_get"))
	s.handle(mux, "GET /api/v1/sandboxes/{id}/metrics", "sandbox.metrics", "sandbox_metrics_get", 200, false, false, nil, s.inspectSandbox("sandbox_metrics_get"))
	s.handle(mux, "GET /api/v1/sandboxes/{id}/processes", "sandbox.processes", "sandbox_process_list", 200, false, false, nil, s.inspectSandbox("sandbox_process_list"))
	s.handle(mux, "POST /api/v1/sandboxes/{id}/processes/kill", "sandbox.process.kill", "sandbox_process_kill", 202, true, false, nil, s.killSandboxProcess)
}

func (s *Server) inspectSandbox(tool string) endpoint {
	return func(_ http.ResponseWriter, r request) (response, error) {
		fields, err := queryFields(r, "limit", "step_seconds")
		if err != nil {
			return response{}, err
		}
		if _, ok := fields["sandbox_id"]; ok {
			return response{}, platform.Invalid("Use the Sandbox ID from the resource path.")
		}
		id := r.PathValue("id")
		fields["sandbox_id"] = id
		if err := s.checkInput(tool, fields); err != nil {
			return response{}, err
		}
		q := r.URL.Query()
		limit, err := pageSize(r, "limit", 50)
		if err != nil {
			return response{}, err
		}
		switch tool {
		case "sandbox_metrics_get":
			step, _ := strconv.Atoi(q.Get("step_seconds"))
			page, err := s.service.SandboxMetrics(r.Context(), r.Actor, id, q.Get("since"), q.Get("until"), step)
			return response{status: 200, data: page}, err
		case "sandbox_logs_get":
			page, err := s.service.SandboxLogs(r.Context(), r.Actor, id, q.Get("source"), q.Get("since"), q.Get("cursor"), limit)
			return response{status: 200, data: page}, err
		default:
			page, err := s.service.SandboxProcesses(r.Context(), r.Actor, id, q.Get("cursor"), limit)
			return response{status: 200, data: page}, err
		}
	}
}

func (s *Server) killSandboxProcess(_ http.ResponseWriter, r request) (response, error) {
	fields, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	for _, key := range []string{"sandbox_id", "idempotency_key", "expected_version", "approval_token"} {
		if _, ok := fields[key]; ok {
			return response{}, platform.Invalid("Use the Sandbox path and request headers.")
		}
	}
	id := r.PathValue("id")
	fields["sandbox_id"] = id
	fields["idempotency_key"] = r.command().Key
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	if version != nil {
		fields["expected_version"] = *version
	}
	if err := s.checkInput("sandbox_process_kill", fields); err != nil {
		return response{}, err
	}
	input, err := cast[platform.SignalInput](fields)
	if err != nil {
		return response{}, platform.Invalid("Invalid Guest process request.")
	}
	op, err := s.service.KillSandboxProcess(r.Context(), r.command(), id, input)
	return response{status: 202, data: op, version: op.Version}, err
}
