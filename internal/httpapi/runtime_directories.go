package httpapi

import (
	"net/http"

	"runisle/internal/platform"
)

func (s *Server) sandboxDirectoryRoutes(mux *http.ServeMux) {
	s.handle(mux, "GET /api/v1/sandboxes/{id}/files/list", "sandbox.directory.list", "sandbox_list_files", 200, false, false, nil, s.guestDirectory("sandbox_list_files"))
	s.handle(mux, "GET /api/v1/sandboxes/{id}/files/watch", "sandbox.directory.watch", "sandbox_watch_directory", 200, false, false, nil, s.guestDirectory("sandbox_watch_directory"))
	s.handle(mux, "POST /api/v1/sandboxes/{id}/files/mkdir", "sandbox.directory.make", "sandbox_mkdir", 201, true, false, nil, s.guestDirectory("sandbox_mkdir"))
	s.handle(mux, "POST /api/v1/sandboxes/{id}/files/delete", "sandbox.file.delete", "sandbox_delete_file", 202, true, false, nil, s.guestDirectory("sandbox_delete_file"))
}

func (s *Server) guestDirectory(tool string) endpoint {
	return func(_ http.ResponseWriter, r request) (response, error) {
		id := r.PathValue("id")
		var fields map[string]any
		var err error
		if r.Method == http.MethodGet {
			fields, err = queryFields(r, "limit", "wait_seconds")
		} else {
			fields, err = body[map[string]any](r)
		}
		if err != nil || fields == nil {
			return response{}, platform.Invalid("Expected Guest file inputs.")
		}
		for _, key := range []string{"sandbox_id", "idempotency_key", "expected_version", "approval_token"} {
			if _, ok := fields[key]; ok {
				return response{}, platform.Invalid("Use the Sandbox path and request headers for identity and version.")
			}
		}
		fields["sandbox_id"] = id
		if r.Method != http.MethodGet {
			fields["idempotency_key"] = r.command().Key
			version, err := r.matchVersion(false)
			if err != nil {
				return response{}, err
			}
			if version != nil {
				fields["expected_version"] = *version
			}
		}
		if err := s.checkInput(tool, fields); err != nil {
			return response{}, err
		}
		input, err := cast[platform.DirectoryInput](fields)
		if err != nil {
			return response{}, platform.Invalid("Invalid directory fields.")
		}
		switch tool {
		case "sandbox_list_files":
			page, err := s.service.ListSandboxFiles(r.Context(), r.Actor, id, input)
			return response{status: 200, data: page}, err
		case "sandbox_watch_directory":
			page, err := s.service.WatchSandboxDirectory(r.Context(), r.Actor, id, input)
			return response{status: 200, data: page}, err
		case "sandbox_mkdir":
			item, err := s.service.MakeSandboxDirectory(r.Context(), r.command(), id, input)
			return response{status: 201, data: item}, err
		default:
			op, err := s.service.DeleteSandboxFile(r.Context(), r.command(), id, input)
			return response{status: 202, data: op, version: op.Version}, err
		}
	}
}
