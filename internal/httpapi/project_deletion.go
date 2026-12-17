package httpapi

import (
	"bytes"
	"io"
	"net/http"

	"runisle/internal/platform"
)

func (s *Server) projectRetentionRoutes(mux *http.ServeMux) {
	s.handle(mux, "GET /api/v1/projects/{id}/deletion", "project.deletion", "", 200, false, false, nil,
		func(w http.ResponseWriter, r request) (response, error) {
			w.Header().Set("Cache-Control", "no-store")
			preview, err := s.service.ProjectDeletionPreview(r.Context(), r.Actor, r.PathValue("id"))
			return response{200, preview, preview.Version}, err
		})
	s.handle(mux, "PUT /api/v1/projects/{id}/retention", "project.retention", "", 200, true, true,
		jsonObject(schema{"retention_days": schema{"type": "integer", "minimum": 1, "maximum": 3650}}, "retention_days"),
		func(_ http.ResponseWriter, r request) (response, error) {
			version, err := r.matchVersion(true)
			if err != nil {
				return response{}, err
			}
			input, err := body[struct {
				Days int `json:"retention_days"`
			}](r)
			if err != nil {
				return response{}, err
			}
			item, err := s.service.SetProjectRetention(r.Context(), r.command(), r.PathValue("id"), *version, input.Days)
			return projectResponse(200, item), err
		})
	s.handle(mux, "POST /api/v1/projects/{id}/deletion-grants", "project.delete.grant", "", 201, true, true,
		jsonObject(schema{"request_digest": schema{"type": "string", "pattern": "^[a-f0-9]{64}$"}}, "request_digest"),
		func(w http.ResponseWriter, r request) (response, error) {
			w.Header().Set("Cache-Control", "no-store")
			version, err := r.matchVersion(true)
			if err != nil {
				return response{}, err
			}
			input, err := body[struct {
				Digest string `json:"request_digest"`
			}](r)
			if err != nil {
				return response{}, err
			}
			grant, err := s.service.GrantProjectDeletion(r.Context(), r.command(), r.PathValue("id"), *version, input.Digest)
			return response{status: 201, data: grant}, err
		})
	s.handle(mux, "DELETE /api/v1/projects/{id}/deletion-grants/{grant}", "project.delete.revoke", "", 200, true, true, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			version, err := retentionVersion(r)
			if err != nil {
				return response{}, err
			}
			grant, err := s.service.RevokeProjectDeletion(r.Context(), r.command(), r.PathValue("id"), version, r.PathValue("grant"))
			return response{status: 200, data: grant}, err
		})
	s.handle(mux, "POST /api/v1/projects/{id}/restore", "project.restore", "", 200, true, true, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			version, err := retentionVersion(r)
			if err != nil {
				return response{}, err
			}
			item, err := s.service.RestoreProject(r.Context(), r.command(), r.PathValue("id"), version)
			return projectResponse(200, item), err
		})
	s.handle(mux, "DELETE /api/v1/projects/{id}", "project.delete", "project_delete", 202, true, true, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			version, err := retentionVersion(r)
			if err != nil {
				return response{}, err
			}
			id := r.PathValue("id")
			if err = s.checkInput("project_delete", map[string]any{"project_id": id, "expected_version": version, "idempotency_key": r.command().Key}); err != nil {
				return response{}, err
			}
			op, err := s.service.DeleteProject(r.Context(), r.command(), id, version)
			return response{status: 202, data: op}, err
		})
}

func retentionVersion(r request) (int, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return 0, err
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 65))
	if len(raw) > 64 {
		return 0, platform.Invalid("No payload is expected.")
	}
	raw = bytes.TrimSpace(raw)
	if err != nil || r.URL.RawQuery != "" || len(raw) != 0 && !bytes.Equal(raw, []byte("null")) {
		return 0, platform.Invalid("This action accepts only the version and idempotency headers.")
	}
	return *version, nil
}
