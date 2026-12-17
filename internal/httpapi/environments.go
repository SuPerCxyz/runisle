package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"runisle/internal/platform"
)

func (s *Server) environmentRoutes(mux *http.ServeMux) {
	s.vmImageRoutes(mux)
	for _, route := range []struct {
		Pattern  string
		Contract string
		Fields   []string
		Status   int
		Version  bool
	}{
		{"POST /api/v1/vm-images/recommend", "vm_image_recommend", nil, 200, false},
		{"POST /api/v1/image-builds", "admin_image_build_start", nil, 202, false},
		{"GET /api/v1/image-builds/{id}", "image_build_get", []string{"image_build_id"}, 200, false},
		{"GET /api/v1/image-catalog", "image_catalog_list", nil, 200, false},
		{"GET /api/v1/image-catalog/{id}", "image_catalog_get", []string{"template_revision_id"}, 200, false},
		{"POST /api/v1/image-catalog", "admin_image_catalog_register", nil, 201, false},
		{"PATCH /api/v1/image-catalog/{id}/status", "admin_image_catalog_set_status", []string{"image_id"}, 200, true},
		{"GET /api/v1/environment-profiles", "environment_profile_list", nil, 200, false},
		{"GET /api/v1/environment-profiles/{id}", "environment_profile_get", []string{"profile_id"}, 200, false},
		{"POST /api/v1/environment-profiles", "environment_profile_create", nil, 201, false},
		{"PATCH /api/v1/environment-profiles/{id}", "environment_profile_update", []string{"profile_id"}, 200, true},
		{"POST /api/v1/environment-profiles/{id}/archive", "environment_profile_archive", []string{"profile_id"}, 200, true},
		{"GET /api/v1/projects/{id}/environment-bindings", "project_environment_list", []string{"project_id"}, 200, false},
		{"POST /api/v1/projects/{id}/environment-bindings", "project_environment_bind", []string{"project_id"}, 200, true},
		{"DELETE /api/v1/projects/{id}/environment-bindings/{binding}", "project_environment_unbind", []string{"project_id", "binding_id"}, 200, true},
		{"GET /api/v1/projects/{id}/environment-history", "project_environment_history", []string{"project_id"}, 200, false},
		{"POST /api/v1/environments/analyze", "environment_analyze", nil, 200, false},
		{"POST /api/v1/environments/resolve", "environment_resolve", nil, 200, false},
		{"GET /api/v1/environments/plans/{id}", "environment_plan_get", []string{"plan_id"}, 200, false},
		{"GET /api/v1/runtime-providers/{id}", "runtime_provider_get", []string{"runtime_instance_id"}, 200, false},
	} {
		method, _, _ := strings.Cut(route.Pattern, " ")
		s.handle(mux, route.Pattern, route.Contract, route.Contract, route.Status, method != http.MethodGet, route.Version, nil,
			s.contractEndpoint(route.Contract, route.Fields, route.Status, route.Version, s.service.EnvironmentAction, platform.EnvironmentResultVersion))
		s.withAPIRequest(route.Pattern, route.Contract, route.Fields, method != http.MethodGet && !route.Version)
	}
	s.handle(mux, "GET /api/v1/image-build-recipes", "image.recipe.list", "", 200, false, false, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			items, err := s.service.ListImageRecipes(r.Context(), r.Actor)
			return response{status: 200, data: map[string]any{"items": items}}, err
		})
	s.handle(mux, "GET /api/v1/image-builds", "image.build.list", "", 200, false, false, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			limit, err := pageSize(r, "limit", 50)
			if err != nil {
				return response{}, err
			}
			items, err := s.service.ListImageBuilds(r.Context(), r.Actor, r.URL.Query().Get("cursor"), limit)
			return response{status: 200, data: items}, err
		})
	s.handle(mux, "GET /api/v1/image-builds/{id}/artifacts/{artifact}", "image.build.artifact", "", 200, false, false, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			item, err := s.service.GetImageBuildArtifact(r.Context(), r.Actor, r.PathValue("id"), r.PathValue("artifact"))
			return response{status: 200, data: item}, err
		})
	s.handle(mux, "GET /api/v1/environments/evidence/{id}", "environment.evidence.get", "", 200, false, false, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			result, err := s.service.GetEnvironmentEvidence(r.Context(), r.Actor, r.PathValue("id"))
			return response{status: 200, data: result}, err
		})
}

func (s *Server) contractEndpoint(contract string, pathFields []string, code int, needsVersion bool,
	action func(context.Context, platform.Command, string, map[string]any) (any, error), versionOf func(any) int) endpoint {
	return func(_ http.ResponseWriter, r request) (response, error) {
		if strings.HasPrefix(contract, "admin_") && r.Actor.Role != "admin" {
			return response{}, platform.Forbidden()
		}
		data := make(map[string]any)
		if r.Method == http.MethodGet {
			var err error
			data, err = queryFields(r, "limit")
			if err != nil {
				return response{}, err
			}
			if raw, ok := data["scope"].(string); ok {
				var scope map[string]any
				if err := json.Unmarshal([]byte(raw), &scope); err != nil || scope == nil {
					return response{}, platform.Invalid("Scope query parameter must be a JSON object.")
				}
				data["scope"] = scope
			}
		} else {
			if r.ContentLength != 0 && r.Method != http.MethodDelete {
				var err error
				data, err = body[map[string]any](r)
				if err != nil {
					return response{}, err
				}
			}
			for _, field := range []string{"expected_version", "idempotency_key", "approval_token"} {
				if _, ok := data[field]; ok {
					return response{}, platform.Invalid("Request controls must be sent in HTTP headers.")
				}
			}
			version, err := r.matchVersion(needsVersion)
			if err != nil {
				return response{}, err
			}
			if version != nil {
				data["expected_version"] = *version
			}
			data["idempotency_key"] = r.command().Key
		}
		for i, field := range pathFields {
			if _, duplicate := data[field]; duplicate {
				return response{}, platform.Invalid("Resource identifiers must be sent in the HTTP path.")
			}
			value := r.PathValue("id")
			if i == 1 {
				value = r.PathValue("binding")
			}
			data[field] = value
		}
		if err := s.checkInput(contract, data); err != nil {
			return response{}, err
		}
		result, err := action(r.Context(), r.command(), contract, data)
		return response{status: code, data: result, version: versionOf(result)}, err
	}
}
