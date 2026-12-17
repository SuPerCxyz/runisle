package httpapi

import (
	"net/http"

	"runisle/internal/platform"
)

func (s *Server) workspaceMergeRoutes(mux *http.ServeMux) {
	s.handle(mux, "POST /api/v1/workspaces/{id}/merge-plans", "workspace_merge_plan", "workspace_merge_plan", 200, false, false, nil, s.planWorkspaceMerge)
	s.handle(mux, "GET /api/v1/workspaces/{id}/merge-plans/{binding}", "workspace.merge_plan.get", "", 200, false, false, nil, s.getWorkspaceMerge)
	s.handle(mux, "POST /api/v1/workspaces/{id}/merges", "workspace_merge_apply", "workspace_merge_apply", 200, true, false, nil, s.applyWorkspaceMerge)
}

func (s *Server) planWorkspaceMerge(_ http.ResponseWriter, r request) (response, error) {
	data, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	if _, duplicate := data["target_workspace_id"]; duplicate {
		return response{}, platform.Invalid("The target workspace belongs in the request path.")
	}
	data["target_workspace_id"] = r.PathValue("id")
	if err := s.checkInput("workspace_merge_plan", data); err != nil {
		return response{}, err
	}
	result, err := s.service.WorkspaceMergeAction(r.Context(), r.command(), "workspace_merge_plan", data)
	return response{status: 200, data: result}, err
}

func (s *Server) getWorkspaceMerge(_ http.ResponseWriter, r request) (response, error) {
	value, err := s.service.GetWorkspaceMergePlan(r.Context(), r.Actor, r.PathValue("id"), r.PathValue("binding"))
	return response{status: 200, data: value}, err
}

func (s *Server) applyWorkspaceMerge(_ http.ResponseWriter, r request) (response, error) {
	data, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	for _, header := range []string{"expected_version", "idempotency_key", "approval_token"} {
		if _, duplicate := data[header]; duplicate {
			return response{}, platform.Invalid("Request controls must be sent in HTTP headers.")
		}
	}
	if version, err := r.matchVersion(false); err != nil {
		return response{}, err
	} else if version != nil {
		data["expected_version"] = *version
	}
	data["idempotency_key"] = r.command().Key
	if err := s.checkInput("workspace_merge_apply", data); err != nil {
		return response{}, err
	}
	result, err := s.service.ApplyWorkspaceMergeAtTarget(r.Context(), r.command(), data, r.PathValue("id"))
	return response{status: 200, data: result}, err
}
