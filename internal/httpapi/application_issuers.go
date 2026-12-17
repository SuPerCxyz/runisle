package httpapi

import (
	"net/http"

	"runisle/internal/platform"
)

type issuerEndpoint struct {
	*Server
	purpose platform.IssuerPurpose
}

func (s *Server) applicationRoutes(mux *http.ServeMux) {
	s.issuerRoutes(mux, platform.ApplicationIssuerPurpose, "application", "application_id")
	s.issuerRoutes(mux, platform.SuiteIssuerPurpose, "suite", "suite_id")
	input := closedObject(schema{"project_revision_manifest_id": id, "expires_at": dateTimeSchema}, nil)
	s.handle(mux, "POST /api/v1/projects/{id}/manifest-signatures", "manifest.issue", "", 201, true, true, input, s.issueManifest)
}

func (s *Server) issueManifest(w http.ResponseWriter, r request) (response, error) {
	w.Header().Set("Cache-Control", "private, no-store")
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	in, err := body[platform.ManifestIssue](r)
	if err != nil {
		return response{}, err
	}
	value, err := s.service.IssueManifest(r.Context(), r.command(), r.PathValue("id"), *version, in)
	return response{status: 201, data: value}, err
}

func (s *Server) issuerRoutes(mux *http.ServeMux, purpose platform.IssuerPurpose, prefix, field string) {
	e := issuerEndpoint{s, purpose}
	path := "/api/v1/" + prefix + "-issuers"
	key := closedObject(schema{"namespace": id, "public_key": textSchema, "expires_at": dateTimeSchema}, nil)
	s.handle(mux, "GET "+path, prefix+".issuer.list", "", 200, false, false, nil, e.list)
	s.handle(mux, "POST "+path, prefix+".issuer.register", "", 201, true, false, key, e.set)
	s.handle(mux, "POST "+path+"/{id}/replace", prefix+".issuer.replace", "", 201, true, true, key, e.set)
	s.handle(mux, "DELETE "+path+"/{id}", prefix+".issuer.revoke", "", 200, true, true, nil, e.set)
	var extra schema
	if purpose == platform.SuiteIssuerPurpose {
		extra = schema{"replaces_identity_id": id}
	}
	statement := closedObject(schema{
		"audience": stringEnum("runisle.project-identity/v1"), "purpose": stringEnum("bind_" + string(purpose)), "tenant_id": id,
		"user_id": id, "project_id": id, "project_version": positiveInteger, "namespace": id, "issuer_id": id, field: id,
		"nonce": id, "issued_at": positiveInteger, "bind_before": positiveInteger, "expires_at": positiveInteger}, extra)
	input := closedObject(schema{"statement": statement, "signature": schema{"type": "string", "writeOnly": true}}, nil)
	s.handle(mux, "POST /api/v1/projects/{id}/"+prefix+"-proofs", prefix+".proof.register", "", 201, true, true, input, e.submit)
}
func (s issuerEndpoint) list(_ http.ResponseWriter, r request) (response, error) {
	limit, err := accessLimit(r, false)
	if err != nil {
		return response{}, err
	}
	v, err := s.service.TrustedIssuers(r.Context(), r.Actor, s.purpose, r.URL.Query().Get("cursor"), limit)
	return response{status: 200, data: v}, err
}
func (s issuerEndpoint) set(_ http.ResponseWriter, r request) (response, error) {
	id := r.PathValue("id")
	version, err := r.matchVersion(id != "")
	if err != nil {
		return response{}, err
	}
	if r.Method == http.MethodDelete {
		v, err := s.service.RevokeTrustedIssuer(r.Context(), r.command(), s.purpose, id, *version)
		return response{200, v, v.Version}, err
	}
	input, err := body[platform.ApplicationIssuerInput](r)
	if err != nil {
		return response{}, err
	}
	if input.Previous != "" || id == "" && version != nil {
		return response{}, platform.Invalid("Choose the issuer by its registered identifier.")
	}
	input.Previous = id
	previous := 0
	if version != nil {
		previous = *version
	}
	v, err := s.service.RegisterTrustedIssuer(r.Context(), r.command(), s.purpose, previous, input)
	return response{201, v, v.Version}, err
}
func (s issuerEndpoint) submit(w http.ResponseWriter, r request) (response, error) {
	w.Header().Set("Cache-Control", "private, no-store")
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input, err := body[platform.ApplicationAttestation](r)
	if err != nil {
		return response{}, err
	}
	value, err := s.service.RegisterIssuedProof(r.Context(), r.command(), s.purpose, r.PathValue("id"), *version, input)
	return response{status: 201, data: value}, err
}
