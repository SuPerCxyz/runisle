package httpapi

import (
	"net/http"
	"runisle/internal/platform"
)

func (s *Server) connectorRoutes(mux *http.ServeMux) {
	input := closedObject(schema{"public_key": textSchema, "directory_fingerprint": textSchema, "source_sha256": textSchema, "source_id": id, "project_revision_manifest_id": id, "signature": textSchema}, nil)
	s.handle(mux, "POST /api/v1/projects/{id}/connectors", "connector.register", "", 201, true, true, input, s.registerConnector)
}

func (s *Server) registerConnector(w http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	v, err := body[platform.ConnectorEnrollment](r)
	if err != nil {
		return response{}, err
	}
	data, err := s.service.RegisterConnector(r.Context(), r.command(), r.PathValue("id"), *version, v)
	if err != nil {
		return response{}, err
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return response{status: 201, data: struct {
		platform.ConnectorBinding
		Token string `json:"workspace_token"`
	}{data.ConnectorBinding, data.Token}}, nil
}
