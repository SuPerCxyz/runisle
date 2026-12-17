package httpapi

import (
	"net/http"

	"runisle/internal/platform"
)

func (s *Server) sandboxNetworkRoutes(mux *http.ServeMux) {
	s.guestSettingsRoutes(mux)
	s.repositoryAccessRoutes(mux)
	s.handle(mux, "GET /api/v1/sandboxes/{id}/network", "sandbox.network.get", "sandbox_network_get", 200, false, false, nil, s.guestNetwork("sandbox_network_get"))
	s.handle(mux, "PUT /api/v1/sandboxes/{id}/network", "sandbox.network.set", "sandbox_network_policy_set", 200, true, false, nil, s.guestNetwork("sandbox_network_policy_set"))

	// V3 migration tombstones are intentionally absent from OpenAPI.
	for _, path := range []string{"/api/v1/sandboxes/{id}/port-mappings", "/api/v1/sandboxes/{id}/port-mappings/{rest...}", "/preview", "/preview/{rest...}", "/ports"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			id := platform.NewID("req")
			w.Header().Set("X-Request-ID", id)
			s.writeError(w, id, platform.GuestIngressDisabled())
		})
	}
}

func (s *Server) guestNetwork(tool string) endpoint {
	return func(_ http.ResponseWriter, r request) (response, error) {
		id := r.PathValue("id")
		if r.URL.RawQuery != "" {
			return response{}, platform.Invalid("Network requests do not accept query parameters.")
		}
		if tool == "sandbox_network_get" {
			policy, err := s.service.GetNetwork(r.Context(), r.Actor, id)
			return response{status: 200, data: policy}, err
		}
		data, err := body[struct {
			Policy string `json:"network_policy_id"`
		}](r)
		if err != nil {
			return response{}, err
		}
		version, err := r.matchVersion(false)
		if err != nil {
			return response{}, err
		}
		fields := map[string]any{"sandbox_id": id, "network_policy_id": data.Policy, "idempotency_key": r.command().Key}
		if version != nil {
			fields["expected_version"] = *version
		}
		if err = s.checkInput(tool, fields); err != nil {
			return response{}, err
		}
		op, err := s.service.SetNetwork(r.Context(), r.command(), id, data.Policy, version)
		return response{status: 200, data: op, version: op.Version}, err
	}
}
