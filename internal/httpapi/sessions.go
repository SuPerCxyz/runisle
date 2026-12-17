package httpapi

import (
	"net/http"

	"runisle/internal/platform"
)

func (s *Server) sessionRoutes(mux *http.ServeMux) {
	s.handle(mux, "POST /api/v1/projects/resolve", "project.resolve", "project_resolve", 200, false, false, nil, s.resolveProject)
	s.handle(mux, "POST /api/v1/sessions/open", "session.open", "session_open", 200, true, false, nil, s.openSession)
	s.handle(mux, "GET /api/v1/sessions", "session.list", "session_list", 200, false, false, nil, s.listSessions)
	s.handle(mux, "GET /api/v1/sessions/{id}", "session.get", "session_get", 200, false, false, nil, s.getSession)
	s.handle(mux, "POST /api/v1/session-clients", "session.client.register", "", 201, true, false,
		jsonObject(map[string]any{"client_namespace": map[string]any{"type": "string", "maxLength": 256}}, "client_namespace"), s.registerSessionClient)
	s.handle(mux, "GET /api/v1/sessions/{id}/project-bindings", "session.bindings.list", "", 200, false, false, nil, s.listSessionBindings)
	s.handle(mux, "POST /api/v1/sessions/{id}/project-bindings", "session.project.bind", "session_bind_project", 200, true, false, nil, s.bindSessionProject)
	s.handle(mux, "DELETE /api/v1/sessions/{id}/project-bindings/{binding}", "session.project.unbind", "", 200, true, true, nil, s.unbindSessionProject)
	s.handle(mux, "GET /api/v1/sessions/{id}/sync-plans/{plan}", "session.sync_plan.get", "", 200, false, false, nil, s.getSessionSyncPlan)
	s.handle(mux, "POST /api/v1/sessions/{id}/close", "session.close", "", 200, true, true, nil, s.closeSession)
}

func (s *Server) resolveProject(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	if err := s.checkInput("project_resolve", input); err != nil {
		return response{}, err
	}
	wire, err := cast[struct {
		SessionID string                `json:"session_id"`
		Hints     platform.ResolveHints `json:"hints"`
	}](input)
	if err != nil {
		return response{}, platform.Invalid("Invalid project resolution input.")
	}
	result, err := s.service.ResolveProject(r.Context(), r.Actor, wire.SessionID, wire.Hints)
	return response{status: 200, data: result}, err
}

func (s *Server) sessionInput(r request, contract string) (map[string]any, error) {
	input, err := body[map[string]any](r)
	if err != nil {
		return nil, err
	}
	for _, field := range []string{"idempotency_key", "expected_version", "approval_token", "session_id"} {
		if _, exists := input[field]; exists && (field != "session_id" || contract != "session_open") {
			return nil, platform.Invalid("Request control fields use HTTP headers or the resource path.")
		}
	}
	input["idempotency_key"] = r.command().Key
	version, err := r.matchVersion(false)
	if err != nil {
		return nil, err
	}
	if version != nil {
		input["expected_version"] = *version
	}
	if contract != "session_open" {
		input["session_id"] = r.PathValue("id")
	}
	return input, s.checkInput(contract, input)
}

func (s *Server) openSession(_ http.ResponseWriter, r request) (response, error) {
	input, err := s.sessionInput(r, "session_open")
	if err != nil {
		return response{}, err
	}
	wire, err := cast[platform.SessionOpen](input)
	if err != nil {
		return response{}, platform.Invalid("Invalid session input.")
	}
	result, err := s.service.OpenSession(r.Context(), r.command(), wire)
	status := http.StatusOK
	if result.Status() == "conflict" {
		status = http.StatusConflict
	}
	return response{status: status, data: result}, err
}

func (s *Server) getSession(_ http.ResponseWriter, r request) (response, error) {
	value, err := s.service.GetSession(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: 200, data: value, version: value.Version}, err
}

func (s *Server) listSessions(_ http.ResponseWriter, r request) (response, error) {
	fields, err := queryFields(r, "limit")
	if err != nil {
		return response{}, err
	}
	if err := s.checkInput("session_list", fields); err != nil {
		return response{}, err
	}
	limit, err := pageSize(r, "limit", 50)
	if err != nil {
		return response{}, err
	}
	page, err := s.service.ListSessions(r.Context(), r.Actor, r.URL.Query().Get("project_id"), r.URL.Query().Get("cursor"), limit)
	return response{status: 200, data: page}, err
}

func (s *Server) registerSessionClient(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[struct {
		Namespace string `json:"client_namespace"`
	}](r)
	if err != nil {
		return response{}, err
	}
	name, err := s.service.RegisterSessionClient(r.Context(), r.command(), input.Namespace)
	return response{status: 201, data: map[string]string{"client_namespace": name}}, err
}

func (s *Server) listSessionBindings(_ http.ResponseWriter, r request) (response, error) {
	items, err := s.service.SessionBindings(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: 200, data: map[string]any{"items": items}}, err
}

func (s *Server) bindSessionProject(_ http.ResponseWriter, r request) (response, error) {
	input, err := s.sessionInput(r, "session_bind_project")
	if err != nil {
		return response{}, err
	}
	wire, err := cast[platform.SessionBindingChange](input)
	if err != nil {
		return response{}, platform.Invalid("Invalid session binding input.")
	}
	value, err := s.service.ChangeSessionBinding(r.Context(), r.command(), r.PathValue("id"), wire, false)
	return response{status: 200, data: value, version: value.Version}, err
}

func (s *Server) unbindSessionProject(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	value, err := s.service.UnbindSessionByID(r.Context(), r.command(), r.PathValue("id"), r.PathValue("binding"), *version, nil)
	return response{status: 200, data: value, version: value.Version}, err
}

func (s *Server) getSessionSyncPlan(_ http.ResponseWriter, r request) (response, error) {
	value, err := s.service.GetSessionSyncPlan(r.Context(), r.Actor, r.PathValue("id"), r.PathValue("plan"))
	return response{status: 200, data: value}, err
}

func (s *Server) closeSession(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	value, err := s.service.CloseSession(r.Context(), r.command(), r.PathValue("id"), *version)
	return response{status: 200, data: value, version: value.Version}, err
}
