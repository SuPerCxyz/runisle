package httpapi

import (
	"encoding/json"
	"net/http"
	"strconv"

	"runisle/contracts"
	"runisle/internal/platform"
)

func projectResponse(status int, project platform.Project) response {
	return response{status, project, project.Version}
}

func (s *Server) createProject(_ http.ResponseWriter, r request) (response, error) {
	value, err := contracts.Decode(r.Body)
	if err != nil {
		return response{}, platform.Invalid("Invalid JSON request body.")
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return response{}, platform.Invalid("The project request must be an object.")
	}
	for _, key := range []string{"idempotency_key", "expected_version", "approval_token"} {
		if _, exists := obj[key]; exists {
			return response{}, platform.Invalid("Request control fields use HTTP headers.")
		}
	}
	obj["idempotency_key"] = r.command().Key
	if err := s.checkInput("project_create", obj); err != nil {
		return response{}, err
	}
	input, err := cast[platform.CreateProject](obj)
	if err != nil {
		return response{}, platform.Invalid("Invalid project fields.")
	}
	project, err := s.service.CreateProject(r.Context(), r.command(), input)
	return projectResponse(201, project), err
}

func queryFields(r request, numeric ...string) (map[string]any, error) {
	result := make(map[string]any)
	for name, values := range r.URL.Query() {
		if len(values) != 1 {
			return nil, platform.Invalid("Duplicate query fields are not allowed.")
		}
		result[name] = values[0]
		for _, key := range numeric {
			if name == key {
				number, err := strconv.ParseInt(values[0], 10, 32)
				if err != nil {
					return nil, platform.Invalid("Invalid numeric query field.")
				}
				result[name] = json.Number(strconv.FormatInt(number, 10))
			}
		}
	}
	return result, nil
}

func (s *Server) listProjects(_ http.ResponseWriter, r request) (response, error) {
	obj, err := queryFields(r, "limit")
	if err != nil {
		return response{}, err
	}
	if err := s.checkInput("project_list", obj); err != nil {
		return response{}, err
	}
	filter, err := cast[platform.ProjectFilter](obj)
	if err != nil {
		return response{}, platform.Invalid("Invalid project filters.")
	}
	result, err := s.service.ListProjects(r.Context(), r.Actor, filter)
	return response{status: 200, data: result}, err
}

func (s *Server) getProject(_ http.ResponseWriter, r request) (response, error) {
	if err := s.checkInput("project_get", map[string]any{"project_id": r.PathValue("id")}); err != nil {
		return response{}, err
	}
	project, err := s.service.GetProject(r.Context(), r.Actor, r.PathValue("id"))
	return projectResponse(200, project), err
}

func (s *Server) updateProject(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input, err := body[struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
	}](r)
	if err != nil {
		return response{}, err
	}
	project, err := s.service.UpdateProject(r.Context(), r.command(), r.PathValue("id"), *version, input.Name, input.Description)
	return projectResponse(200, project), err
}

func (s *Server) archiveProject(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input := map[string]any{"project_id": r.PathValue("id"), "expected_version": *version, "idempotency_key": r.command().Key}
	if err := s.checkInput("project_archive", input); err != nil {
		return response{}, err
	}
	op, err := s.service.ArchiveProject(r.Context(), r.command(), r.PathValue("id"), *version)
	return response{status: 202, data: op}, err
}

func (s *Server) revokeIdentity(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	project, err := s.service.RevokeProjectIdentity(r.Context(), r.command(), r.PathValue("id"), r.PathValue("identity"), *version)
	return projectResponse(200, project), err
}

func (s *Server) getOperation(_ http.ResponseWriter, r request) (response, error) {
	if err := s.checkInput("operation_get", map[string]any{"operation_id": r.PathValue("id")}); err != nil {
		return response{}, err
	}
	op, err := s.service.GetOperation(r.Context(), r.Actor, r.PathValue("id"))
	return response{200, op, op.Version}, err
}

func (s *Server) cancelOperation(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	input := map[string]any{"operation_id": r.PathValue("id"), "idempotency_key": r.command().Key}
	if version != nil {
		input["expected_version"] = *version
	}
	if err := s.checkInput("operation_cancel", input); err != nil {
		return response{}, err
	}
	op, err := s.service.ChangeOperation(r.Context(), r.command(), r.PathValue("id"), version, false)
	return response{200, op, op.Version}, err
}

func (s *Server) retryOperation(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	op, err := s.service.ChangeOperation(r.Context(), r.command(), r.PathValue("id"), version, true)
	return response{202, op, op.Version}, err
}
