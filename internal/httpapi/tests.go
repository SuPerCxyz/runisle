package httpapi

import (
	"net/http"
	"strings"

	"runisle/internal/platform"
)

func (s *Server) testRoutes(mux *http.ServeMux) {
	s.handle(mux, "GET /api/v1/test-runs/{id}/preview", "test_run_preview_get", "", http.StatusOK, false, false, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			value, err := s.service.ReadTestRunPreview(r.Context(), r.Actor, r.PathValue("id"))
			return response{status: http.StatusOK, data: value}, err
		})
	s.handle(mux, "POST /api/v1/test-runs/{id}/retry-previews", "test_run_retry_preview", "", http.StatusCreated, true, true, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			version, err := r.matchVersion(true)
			if err != nil {
				return response{}, err
			}
			value, err := s.service.RetryTestRunPreview(r.Context(), r.command(), r.PathValue("id"), *version)
			return response{status: http.StatusCreated, data: value}, err
		})
	s.handle(mux, "GET /api/v1/test-runs/{id}/artifacts/{artifact}", "test_artifact_read", "", http.StatusOK, false, false, nil,
		func(w http.ResponseWriter, r request) (response, error) {
			media, body, err := s.service.ReadTestArtifact(r.Context(), r.Actor, r.PathValue("id"), r.PathValue("artifact"))
			if err != nil {
				return response{}, err
			}
			w.Header().Set("Content-Type", media)
			w.Header().Set("Content-Disposition", "attachment")
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'")
			_, _ = w.Write(body)
			return response{}, nil
		})
	for _, route := range []struct {
		Pattern  string
		Contract string
		Field    string
		Status   int
		Version  bool
	}{
		{"POST /api/v1/projects/{id}/import", "project_import", "project_id", 201, true},
		{"POST /api/v1/test-targets", "test_target_create", "", 201, false},
		{"GET /api/v1/test-targets", "test_target_list", "", 200, false},
		{"GET /api/v1/test-targets/{id}", "test_target_get", "target_id", 200, false},
		{"PATCH /api/v1/test-targets/{id}", "test_target_update", "target_id", 200, true},
		{"POST /api/v1/test-targets/{id}/archive", "test_target_archive", "target_id", 200, true},
		{"POST /api/v1/test-plans", "test_plan_create", "", 201, false},
		{"GET /api/v1/test-plans", "test_plan_list", "", 200, false},
		{"GET /api/v1/test-plans/{id}", "test_plan_get", "test_plan_id", 200, false},
		{"PATCH /api/v1/test-plans/{id}", "test_plan_update", "test_plan_id", 200, true},
		{"POST /api/v1/test-plans/{id}/archive", "test_plan_archive", "test_plan_id", 200, true},
		{"POST /api/v1/test-plans/{id}/matrix-previews", "test_matrix_preview", "test_plan_id", 200, true},
		{"POST /api/v1/test-runs", "test_run_start", "", 200, true},
		{"GET /api/v1/test-runs", "test_run_list", "", 200, false},
		{"GET /api/v1/test-runs/{id}", "test_run_get", "test_run_id", 200, false},
		{"POST /api/v1/test-runs/{id}/cancel", "test_run_cancel", "test_run_id", 200, true},
		{"GET /api/v1/test-runs/{id}/artifacts", "test_artifact_list", "test_run_id", 200, false},
	} {
		method, _, _ := strings.Cut(route.Pattern, " ")
		var fields []string
		if route.Field != "" {
			fields = []string{route.Field}
		}
		action := s.service.TestAction
		if route.Contract == "test_run_get" || route.Contract == "test_run_list" {
			action = s.service.TestRunREST
		}
		s.handle(mux, route.Pattern, route.Contract, route.Contract, route.Status, method != http.MethodGet, route.Version, nil,
			s.contractEndpoint(route.Contract, fields, route.Status, route.Version, action, platform.TestResultVersion))
		s.withAPIRequest(route.Pattern, route.Contract, fields, method != http.MethodGet && !route.Version)
	}
}
