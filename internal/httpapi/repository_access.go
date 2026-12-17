package httpapi

import (
	"net/http"

	"runisle/internal/platform"
)

func grantFields() schema {
	return schema{
		"project_id": id, "name": schema{"type": "string", "minLength": 1, "maxLength": 64},
		"host": schema{"type": "string", "minLength": 1, "maxLength": 253}, "port": schema{"type": "integer", "minimum": 1, "maximum": 65535},
		"username":        schema{"type": "string", "pattern": "^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}$"},
		"repository_path": schema{"type": "string", "minLength": 1, "maxLength": 256},
		"host_key_sha256": schema{"type": "string", "pattern": "^SHA256:[a-zA-Z0-9+/]{43}$"},
		"auth_type":       stringEnum("ssh_password", "ssh_private_key"), "enabled": booleanSchema,
	}
}
func grantResponse() schema {
	fields := grantFields()
	fields["version"] = positiveInteger
	fields["access_id"] = id
	fields["created_at"] = dateTimeSchema
	fields["updated_at"] = dateTimeSchema
	return closedObject(fields, nil)
}
func (s *Server) repositoryAccessRoutes(mux *http.ServeMux) {
	secret := schema{"type": "string", "writeOnly": true, "minLength": 1, "maxLength": 16384}
	fields := grantFields()
	fields["secret"] = secret
	update := schema{"oneOf": []schema{closedObject(schema{"enabled": booleanSchema}, nil), closedObject(schema{"auth_type": fields["auth_type"], "secret": secret}, nil)}}
	s.handle(mux, "POST /api/v1/sandboxes/{id}/repository-imports", "sandbox.repository.import", "sandbox_repository_import", 200, true, false, nil, s.importRepository)
	const path = "/api/v1/me/repository-access"
	s.handle(mux, "GET "+path, "repository.access.list", "repository_access_list", 200, false, false, nil, s.repositoryAccess)
	s.handleSized(mux, "POST "+path, "repository.access.create", "", 201, true, false, closedObject(fields, nil), 49152, s.repositoryAccess)
	s.handleSized(mux, "PATCH "+path+"/{id}", "repository.access.update", "", 200, true, true, update, 49152, s.repositoryAccess)
	s.handle(mux, "DELETE "+path+"/{id}", "repository.access.revoke", "", 200, true, true, nil, s.repositoryAccess)
}
func (s *Server) repositoryAccess(w http.ResponseWriter, r request) (response, error) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		return response{}, platform.Invalid("No query is accepted.")
	}
	if r.Method == "GET" {
		d, err := s.service.RepositoryDirectory(r.Context(), r.Actor)
		return response{status: 200, data: d}, err
	}
	if !s.web.trusted(r.Request) || s.web.tenant != r.Actor.TenantID {
		return response{}, platform.Forbidden()
	}
	var input platform.RepositoryCreate
	status, version := 200, 0
	if r.Method == "POST" {
		value, err := body[platform.RepositoryCreate](r)
		if err != nil {
			return response{}, err
		}
		input = value
		status = 201
	} else {
		v, err := r.matchVersion(true)
		if err != nil {
			return response{}, err
		}
		version = *v
		if r.Method == "PATCH" {
			change, err := body[platform.RepositoryChange](r)
			if err != nil {
				return response{}, err
			}
			input.RepositoryChange = change
		} else if r.ContentLength != 0 {
			return response{}, platform.Invalid("No content is accepted.")
		}
	}
	grant, err := s.service.ChangeRepository(r.Context(), r.command(), r.PathValue("id"), version, input, r.Method == "DELETE")
	return response{status: status, data: grant, version: grant.Version}, err
}

func (s *Server) importRepository(w http.ResponseWriter, r request) (response, error) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		return response{}, platform.Invalid("No query is accepted.")
	}
	in, err := body[platform.GuestRepositoryInput](r)
	if err != nil {
		return response{}, err
	}
	result, err := s.service.ImportGuestRepository(r.Context(), r.command(), r.PathValue("id"), in)
	return response{status: 200, data: result}, err
}
