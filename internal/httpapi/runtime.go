package httpapi

import (
	"net/http"
	"strconv"

	"runisle/internal/platform"
)

func (s *Server) runtimeRoutes(mux *http.ServeMux) {
	s.nativeHostRoutes(mux)
	s.sandboxDirectoryRoutes(mux)
	s.sandboxTransferRoutes(mux)
	s.sandboxInspectionRoutes(mux)
	s.sandboxNetworkRoutes(mux)
	s.sandboxPTYRoutes(mux)
	s.sandboxDebugRoutes(mux)
	s.handle(mux, "GET /api/v1/runtime-providers", "runtime.list", "", 200, false, false, nil, s.runtimeInfo)
	s.handle(mux, "POST /api/v1/sandboxes", "sandbox.create", "sandbox_create", 202, true, false, nil, s.createSandbox)
	s.handle(mux, "GET /api/v1/sandboxes", "sandbox.list", "sandbox_list", 200, false, false, nil, s.listSandboxes)
	s.handle(mux, "GET /api/v1/sandboxes/{id}", "sandbox.get", "sandbox_get", 200, false, false, nil, s.getSandbox)
	s.handle(mux, "GET /api/v1/sandboxes/{id}/readiness", "sandbox.readiness", "", 200, false, false, nil, s.sandboxReadiness)
	s.handle(mux, "GET /api/v1/sandboxes/{id}/events", "sandbox.events.list", "sandbox_events_list", 200, false, false, nil, s.sandboxEvents)
	s.handle(mux, "POST /api/v1/sandboxes/{id}/connect", "sandbox.connect", "", 202, true, false, nil, s.sandboxAction("connect"))
	s.handle(mux, "POST /api/v1/sandboxes/{id}/reconcile", "sandbox.reconcile", "", 202, true, false, nil, s.sandboxAction("reconcile"))
	s.handle(mux, "POST /api/v1/sandboxes/{id}/image-probe", "sandbox.image_probe", "", 202, true, false, nil, s.sandboxAction("image_probe"))
	for _, action := range []string{"start", "stop", "reboot"} {
		s.handle(mux, "POST /api/v1/sandboxes/{id}/"+action, "sandbox."+action, "sandbox_"+action, 202, true, false, nil, s.sandboxPower(action))
	}
	s.handle(mux, "POST /api/v1/sandboxes/{id}/pause", "sandbox.pause", "sandbox_pause", 202, true, false, nil, s.sandboxAction("pause"))
	s.handle(mux, "POST /api/v1/sandboxes/{id}/resume", "sandbox.resume", "sandbox_resume", 202, true, false, nil, s.sandboxAction("resume"))
	s.handle(mux, "POST /api/v1/sandboxes/{id}/hibernate", "sandbox.hibernate", "sandbox_hibernate", 202, true, false, nil, s.sandboxAction("hibernate"))
	s.handle(mux, "POST /api/v1/sandboxes/{id}/unhibernate", "sandbox.unhibernate", "sandbox_unhibernate", 202, true, false, nil, s.sandboxAction("unhibernate"))
	s.handle(mux, "DELETE /api/v1/sandboxes/{id}/snapshots/{snapshot_id}", "sandbox.snapshot.reclaim", "sandbox_snapshot_reclaim", 200, true, false, nil, s.reclaimSnapshot)
	s.handle(mux, "GET /api/v1/sandbox-snapshots", "sandbox.snapshot.history", "", 200, false, false, nil, s.listSnapshots)
	s.handle(mux, "GET /api/v1/sandboxes/{id}/snapshots", "sandbox.snapshot.list", "sandbox_snapshot_list", 200, false, false, nil, s.listSandboxSnapshots)
	s.handle(mux, "POST /api/v1/sandboxes/{id}/snapshot", "sandbox.snapshot.create", "sandbox_snapshot_create", 202, true, false, nil, s.createSandboxSnapshot)
	s.handle(mux, "POST /api/v1/sandboxes/{id}/fork", "sandbox.fork", "sandbox_fork", 202, true, false, nil, s.forkSandbox)
	s.handle(mux, "POST /api/v1/sandboxes/{id}/restore", "sandbox.snapshot.restore", "sandbox_snapshot_restore", 202, true, false, nil, s.restoreSandboxSnapshot)
	s.handle(mux, "POST /api/v1/sandboxes/{id}/extend-ttl", "sandbox.extend_ttl", "sandbox_extend_ttl", 200, true, true, nil, s.extendSandboxTTL)
	s.handle(mux, "PATCH /api/v1/sandboxes/{id}/lifecycle-policy", "sandbox.lifecycle_policy", "sandbox_set_lifecycle_policy", 200, true, true, nil, s.setLifecyclePolicy)
	s.handle(mux, "POST /api/v1/sandboxes/{id}/kill", "sandbox.kill", "sandbox_kill", 202, true, false, nil, s.sandboxAction("kill"))
	s.handle(mux, "DELETE /api/v1/sandboxes/{id}", "sandbox.destroy", "sandbox_destroy", 202, true, false, nil, s.sandboxAction("destroy"))
	execSchema := jsonObject(map[string]any{
		"executable": schema{"type": "string", "pattern": "^/", "maxLength": 4096}, "args": schema{"type": "array", "maxItems": 256, "items": schema{"type": "string", "maxLength": 16384}},
		"working_dir": schema{"type": "string", "pattern": "^/workspace(/|$)", "maxLength": 4096}, "timeout_seconds": map[string]any{"type": "integer", "minimum": 1, "maximum": 86400},
		"environment": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
	}, "executable", "args", "working_dir", "timeout_seconds")
	s.handle(mux, "POST /api/v1/sandboxes/{id}/exec", "sandbox.exec", "", 202, true, false, execSchema, s.queueExecution)
	s.handle(mux, "GET /api/v1/executions/{id}", "execution.get", "", 200, false, false, nil, s.getExecution)
	s.handle(mux, "POST /api/v1/executions/{id}/cancel", "execution.cancel", "", 200, true, false, nil, s.cancelExecution)
	s.handle(mux, "GET /api/v1/sandboxes/{id}/files", "sandbox.file.read", "sandbox_read_file", 200, false, false, nil, s.readGuestFile)
	s.handleSized(mux, "PUT /api/v1/sandboxes/{id}/files", "sandbox.file.write", "sandbox_write_file", 200, true, false, nil, 2<<20, s.writeGuestFile)
}

func (s *Server) runtimeInfo(_ http.ResponseWriter, r request) (response, error) {
	items := s.service.RuntimeInfos(r.Actor)
	return response{status: 200, data: map[string]any{"items": items, "next_cursor": nil}}, nil
}

func (s *Server) createSandbox(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	input["idempotency_key"] = r.command().Key
	if err := s.checkInput("sandbox_create", input); err != nil {
		return response{}, err
	}
	wire, err := platform.DecodeSandboxCreate(input)
	if err != nil {
		return response{}, err
	}
	op, err := s.service.CreateSandbox(r.Context(), r.command(), wire)
	return response{status: 202, data: op, version: op.Version}, err
}

func (s *Server) listSandboxes(_ http.ResponseWriter, r request) (response, error) {
	fields, err := queryFields(r, "limit")
	if err != nil {
		return response{}, err
	}
	if err := s.checkInput("sandbox_list", fields); err != nil {
		return response{}, err
	}
	limit, err := pageSize(r, "limit", 50)
	if err != nil {
		return response{}, err
	}
	q := r.URL.Query()
	page, err := s.service.ListSandboxes(r.Context(), r.Actor, platform.SandboxFilter{
		ProjectID: q.Get("project_id"), SessionID: q.Get("session_id"), State: q.Get("state"), Cursor: q.Get("cursor"), Limit: limit,
	})
	return response{status: 200, data: page}, err
}

func (s *Server) getSandbox(_ http.ResponseWriter, r request) (response, error) {
	box, err := s.service.GetSandbox(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: 200, data: box, version: box.Version}, err
}

func (s *Server) sandboxReadiness(_ http.ResponseWriter, r request) (response, error) {
	status, err := s.service.GetSandboxReadiness(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: 200, data: status}, err
}

func (s *Server) sandboxEvents(_ http.ResponseWriter, r request) (response, error) {
	fields, err := queryFields(r, "limit")
	if err != nil {
		return response{}, err
	}
	if _, exists := fields["sandbox_id"]; exists {
		return response{}, platform.Invalid("The sandbox ID uses the resource path.")
	}
	id := r.PathValue("id")
	fields["sandbox_id"] = id
	if err := s.checkInput("sandbox_events_list", fields); err != nil {
		return response{}, err
	}
	limit, err := pageSize(r, "limit", 50)
	if err != nil {
		return response{}, err
	}
	page, err := s.service.SandboxEvents(r.Context(), r.Actor, id, r.URL.Query().Get("cursor"), limit)
	return response{status: 200, data: page}, err
}

func (s *Server) sandboxPower(action string) endpoint {
	return func(_ http.ResponseWriter, r request) (response, error) {
		version, err := r.matchVersion(false)
		if err != nil {
			return response{}, err
		}
		save := false
		if r.ContentLength != 0 {
			input, err := body[struct {
				Save bool `json:"save_workspace"`
			}](r)
			if err != nil {
				return response{}, err
			}
			save = input.Save
		}
		op, err := s.service.SandboxPower(r.Context(), r.command(), r.PathValue("id"), action, save, version)
		return response{status: 202, data: op, version: op.Version}, err
	}
}

func (s *Server) sandboxAction(action string) endpoint {
	return func(_ http.ResponseWriter, r request) (response, error) {
		var mode string
		if r.ContentLength != 0 {
			options, err := body[struct {
				Save bool   `json:"save_workspace"`
				Mode string `json:"mode,omitempty"`
			}](r)
			if err != nil {
				return response{}, err
			}
			if options.Save {
				return response{}, platform.Unsupported("A verified Guest checkpoint is unavailable.")
			}
			mode = options.Mode
		}
		version, err := r.matchVersion(false)
		if err != nil {
			return response{}, err
		}
		op, err := s.service.SandboxLifecycle(r.Context(), r.command(), r.PathValue("id"), action, mode, "", version)
		return response{status: 202, data: op, version: op.Version}, err
	}
}

func (s *Server) reclaimSnapshot(_ http.ResponseWriter, r request) (response, error) {
	if r.ContentLength != 0 || r.URL.RawQuery != "" {
		return response{}, platform.Invalid("Specify exactly one snapshot in the request path.")
	}
	value, err := s.service.ReclaimSnapshot(r.Context(), r.command(), r.PathValue("id"), r.PathValue("snapshot_id"))
	return response{status: 200, data: value}, err
}

func (s *Server) listSnapshots(_ http.ResponseWriter, r request) (response, error) {
	fields, err := queryFields(r, "limit")
	if err != nil {
		return response{}, err
	}
	for key := range fields {
		if key != "cursor" && key != "limit" {
			return response{}, platform.Invalid("Unknown snapshot query field.")
		}
	}
	limit, err := pageSize(r, "limit", 50)
	if err != nil {
		return response{}, err
	}
	data, err := s.service.ListSnapshots(r.Context(), r.Actor, r.URL.Query().Get("cursor"), limit)
	return response{status: 200, data: data}, err
}

func (s *Server) listSandboxSnapshots(_ http.ResponseWriter, r request) (response, error) {
	input, err := queryFields(r, "limit")
	if err != nil {
		return response{}, err
	}
	id := r.PathValue("id")
	input["sandbox_id"] = id
	if err := s.checkInput("sandbox_snapshot_list", input); err != nil {
		return response{}, err
	}
	limit, err := pageSize(r, "limit", 50)
	if err != nil {
		return response{}, err
	}
	data, err := s.service.ListSandboxSnapshots(r.Context(), r.Actor, id, r.URL.Query().Get("cursor"), limit)
	return response{status: 200, data: data}, err
}

func (s *Server) restoreSandboxSnapshot(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	if input == nil {
		return response{}, platform.Invalid("Expected a snapshot restore request object.")
	}
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	cmd, id := r.command(), r.PathValue("id")
	input["sandbox_id"], input["idempotency_key"] = id, cmd.Key
	if version != nil {
		input["expected_version"] = *version
	}
	if err := s.checkInput("sandbox_snapshot_restore", input); err != nil {
		return response{}, err
	}
	snapshot, _ := input["snapshot_id"].(string)
	op, err := s.service.SandboxLifecycle(r.Context(), cmd, id, "restore", "", snapshot, version)
	return response{status: 202, data: op, version: op.Version}, err
}

func (s *Server) forkSandbox(w http.ResponseWriter, r request) (response, error) {
	fields, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	if fields == nil {
		return response{}, platform.Invalid("Expected a clone request object.")
	}
	for k := range fields {
		if k != "snapshot_id" && k != "name" {
			return response{}, platform.Invalid("Use the sandbox path, If-Match and Idempotency-Key headers.")
		}
	}
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	cmd, id := r.command(), r.PathValue("id")
	fields["sandbox_id"], fields["idempotency_key"] = id, cmd.Key
	if version != nil {
		fields["expected_version"] = *version
	}
	if err := s.checkInput("sandbox_fork", fields); err != nil {
		return response{}, err
	}
	snapshotID, _ := fields["snapshot_id"].(string)
	name, _ := fields["name"].(string)
	op, err := s.service.ForkSandbox(r.Context(), cmd, id, snapshotID, name, version)
	if err == nil {
		w.Header().Set("RunIsle-Fork-Mode", "cold-disk")
	}
	return response{status: 202, data: op, version: op.Version}, err
}

func (s *Server) createSandboxSnapshot(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	if input == nil {
		return response{}, platform.Invalid("Expected a snapshot creation request object.")
	}
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	cmd, id := r.command(), r.PathValue("id")
	input["sandbox_id"], input["idempotency_key"] = id, cmd.Key
	if version != nil {
		input["expected_version"] = *version
	}
	if err := s.checkInput("sandbox_snapshot_create", input); err != nil {
		return response{}, err
	}
	kind, _ := input["kind"].(string)
	name, _ := input["name"].(string)
	op, err := s.service.CreateSandboxSnapshot(r.Context(), cmd, id, kind, name, version)
	return response{status: 202, data: op, version: op.Version}, err
}

func (s *Server) extendSandboxTTL(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input, err := body[struct {
		Seconds int `json:"extend_seconds"`
	}](r)
	if err != nil {
		return response{}, err
	}
	box, err := s.service.ExtendSandboxTTL(r.Context(), r.command(), r.PathValue("id"), *version, input.Seconds)
	return response{status: 200, data: box, version: box.Version}, err
}

func (s *Server) setLifecyclePolicy(_ http.ResponseWriter, r request) (response, error) {
	fields, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	if _, supplied := fields["expected_version"]; supplied {
		return response{}, platform.Invalid("Set the lifecycle policy version using If-Match.")
	}
	cmd, id := r.command(), r.PathValue("id")
	fields["sandbox_id"], fields["idempotency_key"], fields["expected_version"] = id, cmd.Key, *version
	if err := s.checkInput("sandbox_set_lifecycle_policy", fields); err != nil {
		return response{}, err
	}
	values, _ := fields["policy"].(map[string]any)
	policy, err := platform.DecodeSandboxLifecyclePolicy(values)
	if err != nil {
		return response{}, err
	}
	box, err := s.service.SetSandboxLifecyclePolicy(r.Context(), cmd, id, policy, *version)
	return response{status: 200, data: box, version: box.Version}, err
}

func (s *Server) readGuestFile(_ http.ResponseWriter, r request) (response, error) {
	fields, err := queryFields(r, "offset", "max_bytes")
	if err != nil {
		return response{}, err
	}
	fields["sandbox_id"] = r.PathValue("id")
	if err := s.checkInput("sandbox_read_file", fields); err != nil {
		return response{}, err
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, err := pageSize(r, "max_bytes", 1<<20)
	if err != nil {
		return response{}, err
	}
	file, err := s.service.ReadSandboxFile(r.Context(), r.Actor, r.PathValue("id"), r.URL.Query().Get("path"), offset, limit)
	return response{status: 200, data: file}, err
}

func (s *Server) writeGuestFile(_ http.ResponseWriter, r request) (response, error) {
	fields, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	if fields == nil {
		return response{}, platform.Invalid("Expected a Guest file request object.")
	}
	fields["sandbox_id"], fields["idempotency_key"] = r.PathValue("id"), r.command().Key
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	if _, present := fields["expected_version"]; present {
		return response{}, platform.Invalid("Set the Guest file version using If-Match.")
	}
	if version != nil {
		fields["expected_version"] = *version
	}
	if err := s.checkInput("sandbox_write_file", fields); err != nil {
		return response{}, err
	}
	path, _ := fields["path"].(string)
	content, _ := fields["content"].(string)
	encoding, _ := fields["encoding"].(string)
	var digest *string
	if value, ok := fields["expected_sha256"].(string); ok {
		digest = &value
	}
	file, err := s.service.WriteSandboxFile(r.Context(), r.command(), r.PathValue("id"), platform.SandboxFileInput{
		Path: path, Content: content, Encoding: encoding, ExpectedSHA256: digest, Version: version,
	})
	return response{status: 200, data: file}, err
}

func (s *Server) queueExecution(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	input["sandbox_id"], input["idempotency_key"] = r.PathValue("id"), r.command().Key
	// REST historically uses an absolute workspace directory. MCP accepts only ".".
	cwd, ok := input["working_dir"].(string)
	if !ok || cwd == "" || len(cwd) > 4096 {
		return response{}, platform.Invalid("An absolute workspace directory is required.")
	}
	input["working_dir"] = "."
	if err := s.checkInput("sandbox_exec_start", input); err != nil {
		return response{}, err
	}
	input["working_dir"] = cwd
	command, err := platform.DecodeGuestAction(input)
	if err != nil {
		return response{}, err
	}
	op, err := s.service.QueueExecution(r.Context(), r.command(), r.PathValue("id"), command)
	return response{status: 202, data: op, version: op.Version}, err
}

func (s *Server) getExecution(_ http.ResponseWriter, r request) (response, error) {
	if r.URL.RawQuery != "" {
		values, err := queryFields(r, "max_output_bytes")
		if err != nil {
			return response{}, err
		}
		for key := range values {
			if key != "output_stream" && key != "output_cursor" && key != "max_output_bytes" {
				return response{}, platform.Invalid("Unknown execution query parameter.")
			}
		}
		limit, err := pageSize(r, "max_output_bytes", 262144)
		if err != nil {
			return response{}, err
		}
		result, err := s.service.GetExecutionPage(r.Context(), r.Actor, "", r.PathValue("id"), r.URL.Query().Get("output_stream"), r.URL.Query().Get("output_cursor"), limit)
		return response{status: 200, data: result}, err
	}
	execution, err := s.service.GetExecution(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: 200, data: execution}, err
}

func (s *Server) cancelExecution(_ http.ResponseWriter, r request) (response, error) {
	execution, err := s.service.GetExecution(r.Context(), r.Actor, r.PathValue("id"))
	if err != nil {
		return response{}, err
	}
	op, err := s.service.ChangeOperation(r.Context(), r.command(), execution.OperationID, nil, false)
	return response{status: 200, data: op, version: op.Version}, err
}
