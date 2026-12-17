package httpapi

import (
	"net/http"
)

func (s *Server) browserProviderRoutes(mux *http.ServeMux) {
	s.handle(mux, "GET /api/v1/browser-providers", "browser_provider_list", "", http.StatusOK, false, false, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			items, err := s.service.BrowserProviders(r.Context(), r.Actor)
			return response{status: http.StatusOK, data: map[string]any{"items": items}}, err
		})
	s.handle(mux, "GET /api/v1/browser-providers/{id}", "browser_provider_get", "", http.StatusOK, false, false, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			item, err := s.service.ReadBrowserProvider(r.Context(), r.Actor, r.PathValue("id"))
			return response{status: http.StatusOK, data: item, version: item.Version}, err
		})
	s.handle(mux, "POST /api/v1/browser-providers/{id}/probe", "browser_provider_probe", "", http.StatusOK, true, false, nil,
		func(_ http.ResponseWriter, r request) (response, error) {
			probe, err := s.service.ProbeBrowserProvider(r.Context(), r.command(), r.PathValue("id"))
			return response{status: http.StatusOK, data: probe}, err
		})
}
