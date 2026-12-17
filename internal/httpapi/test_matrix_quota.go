package httpapi

import (
	"net/http"

	"runisle/internal/platform"
)

func matrixQuotaFields() schema {
	limit := func(maximum int) schema { return schema{"type": "integer", "minimum": 1, "maximum": maximum} }
	return schema{"max_cells": limit(platform.MaxTestCells), "parallelism_limit": limit(platform.MaxTestParallelism),
		"max_platform_attempts": limit(platform.MaxTestAttempts), "timeout_seconds": limit(platform.MaxTestSeconds)}
}

func (s *Server) registerMatrixQuota(mux *http.ServeMux) {
	const path = "/api/v1/tenants/{id}/matrix-quota"
	patch := jsonObject(matrixQuotaFields())
	patch["minProperties"] = 1
	s.handle(mux, "GET "+path, "tenant.matrix_quota.get", "", 200, false, false, nil, s.matrixQuota)
	s.handle(mux, "PATCH "+path, "tenant.matrix_quota", "", 200, true, true, patch, s.matrixQuota)
}

func (s *Server) matrixQuota(_ http.ResponseWriter, r request) (response, error) {
	if r.PathValue("id") != r.Actor.TenantID {
		return response{}, platform.NotFound()
	}
	if r.Method == http.MethodGet {
		quota, err := s.service.GetMatrixQuota(r.Context(), r.Actor)
		return response{200, quota, quota.Version}, err
	}
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input, err := body[platform.MatrixQuotaPatch](r)
	if err != nil {
		return response{}, err
	}
	quota, err := s.service.SetMatrixQuota(r.Context(), r.command(), *version, input)
	return response{200, quota, quota.Version}, err
}
