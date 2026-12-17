package httpapi

import (
	"errors"
	"io"
	"net/http"

	"runisle/internal/platform"
)

func (s *Server) registerRepositorySecrets(mux *http.ServeMux) {
	source := jsonObject(schema{"source_id": id}, "source_id")
	s.handle(mux, "GET /api/v1/secret-sources", "secret.sources", "", 200, false, false, nil, s.listSecretSources)
	s.handle(mux, "GET /api/v1/secret-refs", "secret.list", "", 200, false, false, nil, s.listSecretRefs)
	s.handle(mux, "GET /api/v1/secret-refs/{id}", "secret.get", "", 200, false, false, nil, s.getSecretRef)
	s.handle(mux, "GET /api/v1/secret-refs/{id}/versions", "secret.versions", "", 200, false, false, nil, s.listSecretRefs)
	s.handle(mux, "POST /api/v1/secret-refs", "secret.create", "", 201, true, false, source, s.changeSecretRef)
	s.handle(mux, "POST /api/v1/secret-refs/{id}/rotate", "secret.rotate", "", 200, true, true, source, s.changeSecretRef)
	s.handle(mux, "DELETE /api/v1/secret-refs/{id}", "secret.revoke", "", 200, true, true, nil, s.changeSecretRef)
	s.handle(mux, "GET /api/v1/projects/{id}/repository-connections", "repository.connections", "", 200, false, false, nil, s.listRepositoryConnections)
}

func (s *Server) listSecretSources(_ http.ResponseWriter, r request) (response, error) {
	items, err := s.service.ListRepositorySecretSources(r.Context(), r.Actor)
	return response{status: 200, data: items}, err
}

func (s *Server) listSecretRefs(_ http.ResponseWriter, r request) (response, error) {
	limit, err := accessLimit(r, false)
	if err != nil {
		return response{}, err
	}
	page, err := s.service.ListRepositorySecrets(r.Context(), r.Actor, r.PathValue("id"), r.URL.Query().Get("cursor"), limit)
	return response{status: 200, data: page}, err
}

func (s *Server) getSecretRef(_ http.ResponseWriter, r request) (response, error) {
	value, err := s.service.GetRepositorySecret(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: 200, data: value, version: value.Version}, err
}

func (s *Server) changeSecretRef(_ http.ResponseWriter, r request) (response, error) {
	ref := r.PathValue("id")
	version, err := r.matchVersion(ref != "")
	if err != nil {
		return response{}, err
	}
	if r.URL.RawQuery != "" {
		return response{}, platform.Invalid("Unexpected credential parameters.")
	}
	var value platform.RepositorySecret
	status := 200
	if r.Method == http.MethodDelete {
		if n, err := io.CopyN(io.Discard, r.Body, 1); n != 0 || !errors.Is(err, io.EOF) {
			return response{}, platform.Invalid("Revocation does not accept a request body.")
		}
		value, err = s.service.RevokeRepositorySecret(r.Context(), r.command(), ref, *version)
	} else {
		fields, problem := body[struct {
			Source string `json:"source_id"`
		}](r)
		if problem != nil {
			return response{}, problem
		}
		if ref == "" {
			status = 201
			value, err = s.service.CreateRepositorySecret(r.Context(), r.command(), fields.Source)
		} else {
			value, err = s.service.RotateRepositorySecret(r.Context(), r.command(), ref, *version, fields.Source)
		}
	}
	return response{status: status, data: value, version: value.Version}, err
}

func (s *Server) listRepositoryConnections(_ http.ResponseWriter, r request) (response, error) {
	items, err := s.service.ListRepositoryConnections(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: 200, data: items}, err
}
