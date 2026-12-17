package httpapi

import (
	"net/http"

	"runisle/internal/platform"
)

func (s *Server) agentRoutes(mux *http.ServeMux) {
	for _, route := range []struct {
		path, contract, field string
		code                  int
		write                 bool
	}{
		{"POST /api/v1/agent-tasks", "agent_task_create", "", 201, true},
		{"GET /api/v1/agent-tasks", "agent_task_list", "", 200, false},
		{"GET /api/v1/agent-tasks/{id}", "agent_task_get", "task_id", 200, false},
		{"POST /api/v1/agent-tasks/{id}/cancel", "agent_task_cancel", "task_id", 202, true},
		{"GET /api/v1/agent-runs/{id}", "agent_run_get", "agent_run_id", 200, false},
	} {
		var fields []string
		if route.field != "" {
			fields = []string{route.field}
		}
		s.handle(mux, route.path, route.contract, route.contract, route.code, route.write, false, nil,
			s.contractEndpoint(route.contract, fields, route.code, false, s.service.AgentAction, platform.AgentResultVersion))
		s.withAPIRequest(route.path, route.contract, fields, route.write)
	}
	s.handle(mux, "POST /api/v1/agent-runs/{id}/finish", "agent_run.finish", "", 200, true, true, nil, s.finishAgentRun)
	s.handle(mux, "POST /api/v1/agent-runs/{id}/retry", "agent_run.retry", "", 201, true, true, nil, s.retryAgentRun)
}

func (s *Server) finishAgentRun(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input, err := body[platform.AgentRunFinish](r)
	if err != nil {
		return response{}, err
	}
	value, err := s.service.FinishAgentRun(r.Context(), r.command(), r.PathValue("id"), *version, input)
	return response{status: 200, data: value}, err
}

func (s *Server) retryAgentRun(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	value, err := s.service.RetryAgentRun(r.Context(), r.command(), r.PathValue("id"), *version)
	return response{status: 201, data: value}, err
}
