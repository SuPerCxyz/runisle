package httpapi

import (
	"net/http"

	"runisle/internal/platform"
)

func accessLimit(r request, keys bool) (int, error) {
	for name, values := range r.URL.Query() {
		if len(values) != 1 || values[0] == "" || name != "limit" && name != "cursor" && (!keys || name != "user_id") {
			return 0, platform.Invalid("Invalid directory filter.")
		}
	}
	return pageSize(r, "limit", 50)
}

func (s *Server) listUsers(_ http.ResponseWriter, r request) (response, error) {
	limit, err := accessLimit(r, false)
	if err != nil {
		return response{}, err
	}
	page, err := s.service.ListUsers(r.Context(), r.Actor, r.URL.Query().Get("cursor"), limit)
	return response{status: http.StatusOK, data: page}, err
}

func (s *Server) getUser(_ http.ResponseWriter, r request) (response, error) {
	user, err := s.service.GetUser(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: http.StatusOK, data: user, version: user.Version}, err
}

func (s *Server) listAPIKeys(_ http.ResponseWriter, r request) (response, error) {
	limit, err := accessLimit(r, true)
	if err != nil {
		return response{}, err
	}
	q := r.URL.Query()
	page, err := s.service.ListAPIKeys(r.Context(), r.Actor, q.Get("user_id"), q.Get("cursor"), limit)
	return response{status: http.StatusOK, data: page}, err
}
