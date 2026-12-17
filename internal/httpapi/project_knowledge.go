package httpapi

import (
	"net/http"
	"strings"

	"runisle/internal/platform"
)

func (s *Server) knowledgeRoutes(mux *http.ServeMux) {
	s.handle(mux, "GET /api/v1/projects/{id}/knowledge/indexes", "knowledge.index.list", "", 200, false, false, nil, s.listKnowledgeIndexes)
	for _, route := range []struct {
		path   string
		name   string
		fields []string
		code   int
	}{
		{"POST /api/v1/projects/{id}/knowledge/indexes", "project_index_build", []string{"project_id"}, 201},
		{"GET /api/v1/projects/{id}/knowledge/search", "project_knowledge_search", []string{"project_id"}, 200},
		{"GET /api/v1/projects/{id}/knowledge/entries/{binding}", "project_knowledge_get", []string{"project_id", "entry_id"}, 200},
		{"DELETE /api/v1/projects/{id}/knowledge/indexes/{binding}", "project_index_delete", []string{"project_id", "index_id"}, 200},
	} {
		s.handle(mux, route.path, route.name, route.name, route.code, !strings.HasPrefix(route.path, "GET "), false, nil,
			s.contractEndpoint(route.name, route.fields, route.code, false, s.service.KnowledgeAction, platform.AgentResultVersion))
		s.withAPIRequest(route.path, route.name, route.fields, !strings.HasPrefix(route.path, "GET "))
	}
}

func (s *Server) listKnowledgeIndexes(_ http.ResponseWriter, r request) (response, error) {
	limit, err := pageSize(r, "limit", 50)
	if err != nil {
		return response{}, err
	}
	result, err := s.service.ListKnowledgeIndexes(r.Context(), r.Actor, r.PathValue("id"), r.URL.Query().Get("cursor"), limit)
	return response{status: 200, data: result}, err
}
