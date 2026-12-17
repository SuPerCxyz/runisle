package httpapi

import (
	"net/http"
	"runisle/internal/platform"
)

func (s *Server) guestSettingsRoutes(mux *http.ServeMux) {
	s.handle(mux, "GET /api/v1/me/guest-settings", "personal.settings.get", "personal_settings_get", 200, false, false, nil, s.guestSettings(false, false))
	s.handle(mux, "PUT /api/v1/me/guest-settings", "personal.settings.set", "personal_settings_set", 200, true, true, nil, s.guestSettings(false, true))
	s.handle(mux, "GET /api/v1/outbound-policies", "outbound.policy.list", "outbound_policy_list", 200, false, false, nil, s.listOutboundPolicies)
	s.handle(mux, "POST /api/v1/outbound-policies", "outbound.policy.create", "outbound_policy_create", 201, true, false, nil, s.createOutboundPolicy)
	s.handle(mux, "GET /api/v1/outbound-policies/{id}", "outbound.policy.get", "outbound_policy_get", 200, false, false, nil, s.getOutboundPolicy)
	s.handle(mux, "PUT /api/v1/outbound-policies/{id}", "outbound.policy.update", "outbound_policy_update", 200, true, true, nil, s.updateOutboundPolicy)
	s.handle(mux, "DELETE /api/v1/outbound-policies/{id}", "outbound.policy.delete", "outbound_policy_delete", 200, true, true, nil, s.deleteOutboundPolicy)
	s.handle(mux, "GET /api/v1/projects/{id}/outbound", "project.outbound.get", "project_outbound_get", 200, false, false, nil, s.guestSettings(true, false))
	s.handle(mux, "PUT /api/v1/projects/{id}/outbound", "project.outbound.set", "project_outbound_set", 200, true, true, nil, s.guestSettings(true, true))
	s.handle(mux, "GET /api/v1/sandboxes/{id}/settings", "sandbox.settings.get", "sandbox_settings_get", 200, false, false, nil, s.guestSettings(false, false))
	s.handle(mux, "PATCH /api/v1/sandboxes/{id}/settings", "sandbox.settings.set", "sandbox_settings_set", 200, true, true, nil, s.guestSettings(false, true))
}

func (s *Server) guestSettings(project, write bool) endpoint {
	return func(_ http.ResponseWriter, r request) (response, error) {
		id := r.PathValue("id")
		if r.URL.RawQuery != "" {
			return response{}, platform.Invalid("Settings do not accept query parameters.")
		}
		if !write {
			if id == "" && !project {
				v, err := s.service.PersonalSettings(r.Context(), r.Actor)
				return response{status: 200, data: v, version: v.Version}, err
			}
			if project {
				p, err := s.service.ProjectOutbound(r.Context(), r.Actor, id)
				return response{status: 200, data: p, version: p.Version}, err
			}
			v, err := s.service.SandboxSettings(r.Context(), r.Actor, id)
			return response{status: 200, data: v, version: v.Version}, err
		}
		version, err := r.matchVersion(true)
		if err != nil {
			return response{}, err
		}
		fields, err := body[map[string]any](r)
		if err != nil {
			return response{}, err
		}
		tool, key := "sandbox_settings_set", "sandbox_id"
		if project {
			tool, key = "project_outbound_set", "project_id"
		}
		for _, name := range []string{key, "expected_version", "idempotency_key"} {
			if _, ok := fields[name]; ok {
				return response{}, platform.Invalid("Supply identifiers and controls outside the request body.")
			}
		}
		fields["expected_version"], fields["idempotency_key"] = *version, r.command().Key
		if id == "" && !project {
			if err = s.checkInput("personal_settings_set", fields); err != nil {
				return response{}, err
			}
			in, err := platform.DecodePersonal(fields)
			if err != nil {
				return response{}, err
			}
			v, err := s.service.ChangePersonal(r.Context(), r.command(), in, *version)
			return response{status: 200, data: v, version: v.Version}, err
		}
		fields[key] = id
		if err = s.checkInput(tool, fields); err != nil {
			return response{}, err
		}
		if project {
			in, err := platform.DecodeProjectOutbound(fields)
			if err != nil {
				return response{}, err
			}
			p, err := s.service.SetProjectOutbound(r.Context(), r.command(), id, in, *version)
			return response{status: 200, data: p, version: p.Version}, err
		}
		in, err := platform.DecodeGuestSettings(fields)
		if err != nil {
			return response{}, err
		}
		v, err := s.service.ChangeGuestSettings(r.Context(), r.command(), id, in, *version)
		return response{status: 200, data: v, version: v.Version}, err
	}
}
