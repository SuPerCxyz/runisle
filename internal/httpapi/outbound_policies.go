package httpapi

import (
	"net/http"

	"runisle/internal/platform"
)

func (s *Server) listOutboundPolicies(_ http.ResponseWriter, r request) (response, error) {
	for key := range r.URL.Query() {
		if key != "limit" {
			return response{}, platform.Invalid("Outbound policies only accept the limit query parameter.")
		}
	}
	limit, err := pageSize(r, "limit", 100)
	if err != nil || limit > 200 {
		return response{}, platform.Invalid("Invalid numeric query field.")
	}
	page, err := s.service.ListOutboundPolicies(r.Context(), r.Actor)
	return response{status: http.StatusOK, data: page}, err
}

func (s *Server) getOutboundPolicy(_ http.ResponseWriter, r request) (response, error) {
	id := r.PathValue("id")
	if err := s.checkInput("outbound_policy_get", map[string]any{"outbound_policy_id": id}); err != nil {
		return response{}, err
	}
	cfg, err := s.service.GetOutboundPolicy(r.Context(), r.Actor, id)
	return response{status: http.StatusOK, data: cfg, version: cfg.Version}, err
}

func (s *Server) createOutboundPolicy(_ http.ResponseWriter, r request) (response, error) {
	fields, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	for _, name := range []string{"outbound_policy_id", "version", "scope", "built_in", "owner_id", "reference_count", "created_at", "updated_at", "idempotency_key"} {
		if _, exists := fields[name]; exists {
			return response{}, platform.Invalid("Supply identifiers and controls outside the request body.")
		}
	}
	fields["idempotency_key"] = r.command().Key
	if err := s.checkInput("outbound_policy_create", fields); err != nil {
		return response{}, err
	}
	in, err := platform.DecodeOutboundConfigInput(fields)
	if err != nil {
		return response{}, err
	}
	cfg, err := s.service.CreateOutboundPolicy(r.Context(), r.command(), in)
	return response{status: http.StatusCreated, data: cfg, version: cfg.Version}, err
}

func (s *Server) updateOutboundPolicy(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	id := r.PathValue("id")
	fields, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	for _, name := range []string{"outbound_policy_id", "expected_version", "idempotency_key", "version", "scope", "built_in", "owner_id", "reference_count", "created_at", "updated_at"} {
		if _, exists := fields[name]; exists {
			return response{}, platform.Invalid("Supply identifiers and controls outside the request body.")
		}
	}
	fields["outbound_policy_id"], fields["expected_version"], fields["idempotency_key"] = id, *version, r.command().Key
	if err := s.checkInput("outbound_policy_update", fields); err != nil {
		return response{}, err
	}
	in, err := platform.DecodeOutboundConfigInput(fields)
	if err != nil {
		return response{}, err
	}
	cfg, err := s.service.UpdateOutboundPolicy(r.Context(), r.command(), id, in, *version)
	return response{status: http.StatusOK, data: cfg, version: cfg.Version}, err
}

func (s *Server) deleteOutboundPolicy(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	id := r.PathValue("id")
	fields := map[string]any{"outbound_policy_id": id, "expected_version": *version, "idempotency_key": r.command().Key}
	if err := s.checkInput("outbound_policy_delete", fields); err != nil {
		return response{}, err
	}
	result, err := s.service.DeleteOutboundPolicy(r.Context(), r.command(), id, *version)
	return response{status: http.StatusOK, data: result}, err
}
