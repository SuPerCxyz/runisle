package httpapi

import "net/http"

func (s *Server) getProjectAccess(_ http.ResponseWriter, r request) (response, error) {
	limit, err := accessLimit(r, false)
	if err != nil {
		return response{}, err
	}
	view, err := s.service.GetProjectAccess(r.Context(), r.Actor, r.PathValue("id"), r.URL.Query().Get("cursor"), limit)
	return response{status: http.StatusOK, data: view, version: view.Version}, err
}

func (s *Server) changeProjectMember(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	var role *string
	if r.Method == http.MethodPatch {
		input, err := body[struct {
			Role string `json:"role"`
		}](r)
		if err != nil {
			return response{}, err
		}
		role = &input.Role
	}
	receipt, err := s.service.ChangeProjectMember(r.Context(), r.command(), r.PathValue("id"), r.PathValue("user"), *version, role)
	return response{status: http.StatusOK, data: receipt, version: receipt.Version}, err
}
