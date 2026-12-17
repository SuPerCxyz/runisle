package httpapi

import (
	"net/http"

	"runisle/internal/platform"
)

func (s *Server) repositoryAliasRoutes(mux *http.ServeMux) {
	input := closedObject(schema{"repository_url": textSchema, "provider_instance_id": id, "provider_repo_id": id, "expires_at": dateTimeSchema},
		schema{"previous_alias_id": id, "ssh_aliases": schema{"type": "array", "maxItems": 16, "items": textSchema, "uniqueItems": true}})
	s.handle(mux, "POST /api/v1/projects/{id}/repositories/{repository}/aliases", "repository.alias.register", "", 201, true, true, input, s.registerRepositoryAlias)
	s.handle(mux, "GET /api/v1/projects/{id}/repository-aliases", "repository.alias.list", "", 200, false, false, nil, s.listRepositoryAliases)
}

func (s *Server) registerRepositoryAlias(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	value, err := body[platform.RepositoryAliasInput](r)
	if err != nil {
		return response{}, err
	}
	saved, err := s.service.RegisterRepositoryAlias(r.Context(), r.command(), r.PathValue("id"), r.PathValue("repository"), *version, value)
	return response{status: 201, data: saved}, err
}

func (s *Server) listRepositoryAliases(_ http.ResponseWriter, r request) (response, error) {
	limit, err := accessLimit(r, false)
	if err != nil {
		return response{}, err
	}
	value, err := s.service.ListRepositoryAliasHistory(r.Context(), r.Actor, r.PathValue("id"), r.URL.Query().Get("repository_id"), r.URL.Query().Get("cursor"), limit)
	return response{status: 200, data: value}, err
}
