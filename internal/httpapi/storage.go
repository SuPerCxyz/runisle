package httpapi

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"runisle/internal/platform"
)

func (s *Server) storageRoutes(mux *http.ServeMux) {
	s.handle(mux, "POST /api/v1/uploads", "storage.upload", "", 201, true, false, nil, s.beginUpload)
	s.handle(mux, "GET /api/v1/uploads/{id}", "storage.upload.get", "", 200, false, false, nil, s.getUpload)
	s.handleSized(mux, "PUT /api/v1/uploads/{id}/chunks/{index}", "storage.upload.chunk", "", 204, false, false, nil, platform.MaxObjectSize+1, s.putChunk)
	s.handle(mux, "POST /api/v1/projects/{id}/sync", "project.sync", "", 201, true, true, nil, s.syncProject)
	s.handle(mux, "GET /api/v1/projects/{id}/revisions", "project.revisions", "", 200, false, false, nil, s.revisions)
	s.handle(mux, "GET /api/v1/projects/{id}/revisions/{revision}", "project.revision.get", "", 200, false, false, nil, s.revision)
	s.handle(mux, "GET /api/v1/projects/{id}/revisions/{revision}/sources/{source}", "project.source.get", "", 200, false, false, nil, s.source)
	s.handle(mux, "POST /api/v1/workspaces/prepare", "workspace.prepare", "workspace_prepare", 201, true, false, nil, s.prepareWorkspace)
	s.handle(mux, "POST /api/v1/workspaces", "workspace.create", "", 201, true, false, nil, s.createWorkspace)
	s.handle(mux, "GET /api/v1/workspaces", "workspace.list", "", 200, false, false, nil, s.listWorkspaces)
	s.handle(mux, "GET /api/v1/workspaces/{id}", "workspace.get", "", 200, false, false, nil, s.getWorkspace)
	s.handle(mux, "GET /api/v1/workspaces/{id}/status", "workspace.status", "", 200, false, false, nil, s.getWorkspace)
	s.handle(mux, "GET /api/v1/workspaces/{id}/storage", "workspace.storage", "", 200, false, false, nil, s.workspaceStorage)
	s.handle(mux, "POST /api/v1/workspaces/{id}/attachments", "workspace.attach", "workspace_attach", 202, true, false, jsonObject(schema{"sandbox_id": id}, "sandbox_id"), s.workspaceAttachment)
	s.handle(mux, "DELETE /api/v1/workspaces/{id}/attachments/{sandbox}", "workspace.detach", "workspace_detach", 200, true, false, nil, s.workspaceAttachment)
	s.handle(mux, "POST /api/v1/workspaces/{id}/lease", "workspace.lease", "", 200, true, false, nil, s.acquireWorkspace)
	s.handle(mux, "DELETE /api/v1/workspaces/{id}/lease", "workspace.lease.release", "", 200, true, false, nil, s.releaseWorkspace)
	s.handle(mux, "GET /api/v1/workspaces/{id}/files", "workspace.files", "", 200, false, false, nil, s.workspaceFiles)
	s.handle(mux, "PATCH /api/v1/workspaces/{id}/files", "workspace.edit", "", 200, true, false, nil, s.editWorkspace)
	s.handle(mux, "GET /api/v1/workspaces/{id}/diff", "workspace.diff", "", 200, false, false, nil, s.diffWorkspace)
	s.handle(mux, "GET /api/v1/workspaces/{id}/checkpoints", "workspace.checkpoint.list", "", 200, false, false, nil, s.listCheckpoints)
	s.handle(mux, "POST /api/v1/workspaces/{id}/checkpoints", "workspace.checkpoint", "", 201, true, true, jsonObject(map[string]any{
		"target_durability": map[string]any{"type": "string", "enum": []string{"host_local", "replicated", "object_backup_verified"}},
		"include_untracked": map[string]any{"type": "boolean", "default": true},
		"writer":            jsonObject(map[string]any{"lease_id": id, "fencing_epoch": map[string]any{"type": "integer", "minimum": 1}}, "lease_id", "fencing_epoch"),
	}, "target_durability"), s.checkpointWorkspace)
	s.handle(mux, "POST /api/v1/workspaces/{id}/restore", "workspace.restore", "", 201, true, true, nil, s.restoreWorkspace)
	s.handle(mux, "POST /api/v1/workspaces/{id}/commits", "workspace.commit", "workspace_commit", 202, true, false, nil,
		s.contractEndpoint("workspace_commit", []string{"workspace_id"}, 202, false, s.service.WorkspaceCommitAction, func(any) int { return 0 }))
	s.handle(mux, "POST /api/v1/workspaces/{id}/exports", "workspace.export", "", 200, false, false, nil, s.exportWorkspace)
	s.handle(mux, "GET /api/v1/workspaces/{id}/exports/{artifact}", "workspace.export.read", "", 200, false, false, nil, s.downloadWorkspaceExport)
}

func (s *Server) workspaceAttachment(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	sandbox, status := r.PathValue("sandbox"), http.StatusOK
	attach := r.Method == http.MethodPost
	if attach {
		input, err := body[struct {
			Sandbox string `json:"sandbox_id"`
		}](r)
		if err != nil {
			return response{}, err
		}
		sandbox, status = input.Sandbox, http.StatusAccepted
	} else if r.ContentLength != 0 {
		if _, err := body[struct{}](r); err != nil {
			return response{}, err
		}
	}
	op, err := s.service.ChangeWorkspaceAttachment(r.Context(), r.command(), r.PathValue("id"), sandbox, attach, version)
	return response{status: status, data: op, version: op.Version}, err
}

func (s *Server) beginUpload(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[struct {
		ProjectID string               `json:"project_id"`
		Chunks    []platform.ObjectRef `json:"chunks"`
	}](r)
	if err != nil {
		return response{}, err
	}
	result, err := s.service.BeginUpload(r.Context(), r.command(), input.ProjectID, input.Chunks)
	return response{status: 201, data: result}, err
}

func (s *Server) getUpload(_ http.ResponseWriter, r request) (response, error) {
	result, err := s.service.GetUpload(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: 200, data: result}, err
}

func (s *Server) putChunk(w http.ResponseWriter, r request) (response, error) {
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil {
		return response{}, platform.Invalid("Invalid chunk position.")
	}
	if err := s.service.PutChunk(r.Context(), r.command(), r.PathValue("id"), index, r.Body); err != nil {
		return response{}, err
	}
	w.WriteHeader(http.StatusNoContent)
	return response{}, nil
}

func (s *Server) syncProject(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input, err := body[platform.SyncSource](r)
	if err != nil {
		return response{}, err
	}
	result, err := s.service.SyncProjectSource(r.Context(), r.command(), r.PathValue("id"), *version, input)
	return response{status: 201, data: result, version: result.ProjectVersion}, err
}

func pageSize(r request, key string, fallback int) (int, error) {
	value := r.URL.Query().Get(key)
	if value == "" {
		return fallback, nil
	}
	limit, err := strconv.Atoi(value)
	if err != nil || limit < 1 {
		return 0, platform.Invalid("Invalid numeric query field.")
	}
	return limit, nil
}

func (s *Server) revisions(_ http.ResponseWriter, r request) (response, error) {
	limit, err := pageSize(r, "limit", 50)
	if err != nil {
		return response{}, err
	}
	items, err := s.service.Revisions(r.Context(), r.Actor, r.PathValue("id"), limit, r.URL.Query().Get("cursor"))
	var cursor *string
	if len(items) == limit {
		cursor = &items[len(items)-1].ID
	}
	return response{status: 200, data: map[string]any{"items": items, "next_cursor": cursor}}, err
}

func (s *Server) revision(_ http.ResponseWriter, r request) (response, error) {
	result, err := s.service.GetRevision(r.Context(), r.Actor, r.PathValue("id"), r.PathValue("revision"))
	return response{status: 200, data: result}, err
}

func (s *Server) source(_ http.ResponseWriter, r request) (response, error) {
	result, err := s.service.GetSourceManifest(r.Context(), r.Actor, r.PathValue("id"), r.PathValue("revision"), r.PathValue("source"))
	return response{status: 200, data: result}, err
}

func workspaceResponse(status int, value platform.Workspace) response {
	return response{status: status, data: value, version: value.Version}
}

func (s *Server) createWorkspace(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[struct {
		ProjectID string `json:"project_id"`
		Revision  string `json:"base_revision"`
		Name      string `json:"name"`
	}](r)
	if err != nil {
		return response{}, err
	}
	result, err := s.service.CreateWorkspace(r.Context(), r.command(), input.ProjectID, input.Revision, input.Name)
	return workspaceResponse(201, result), err
}

func (s *Server) prepareWorkspace(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[platform.WorkspacePrepareInput](r)
	if err != nil {
		return response{}, err
	}
	if version, err := r.matchVersion(false); err != nil {
		return response{}, err
	} else if version != nil {
		if input.Version != nil && *input.Version != *version {
			return response{}, platform.Invalid("Expected version fields do not agree.")
		}
		input.Version = version
	}
	operation, err := s.service.PrepareWorkspace(r.Context(), r.command(), input)
	return response{status: 201, data: operation, version: operation.Version}, err
}

func (s *Server) listWorkspaces(_ http.ResponseWriter, r request) (response, error) {
	limit, err := pageSize(r, "limit", 50)
	if err != nil {
		return response{}, err
	}
	q := r.URL.Query()
	if session := q.Get("session_id"); session != "" {
		result, err := s.service.ListSessionWorkspaces(r.Context(), r.Actor, q.Get("project_id"), session, q.Get("cursor"), limit)
		return response{status: 200, data: result}, err
	}
	result, err := s.service.ListWorkspaces(r.Context(), r.Actor, q.Get("project_id"), q.Get("cursor"), limit)
	return response{status: 200, data: result}, err
}

func (s *Server) getWorkspace(_ http.ResponseWriter, r request) (response, error) {
	result, err := s.service.GetWorkspace(r.Context(), r.Actor, r.PathValue("id"))
	return workspaceResponse(200, result), err
}

func (s *Server) workspaceStorage(_ http.ResponseWriter, r request) (response, error) {
	q := r.URL.Query()
	if len(q) != 0 && (len(q) != 1 || len(q["checkpoint_id"]) != 1 || q.Get("checkpoint_id") == "") {
		return response{}, platform.Invalid("Select one checkpoint to verify.")
	}
	_, info, err := s.service.WorkspaceStorageStatus(r.Context(), r.Actor, r.PathValue("id"), q.Get("checkpoint_id"), false)
	return response{status: 200, data: info}, err
}

func (s *Server) acquireWorkspace(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[struct {
		TTL   int                  `json:"ttl_seconds"`
		Renew *platform.WriteFence `json:"renew,omitempty"`
	}](r)
	if err != nil {
		return response{}, err
	}
	result, err := s.service.AcquireWorkspaceLease(r.Context(), r.command(), r.PathValue("id"), input.TTL, input.Renew)
	return response{status: 200, data: result, version: result.Version}, err
}

func (s *Server) releaseWorkspace(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[platform.WriteFence](r)
	if err != nil {
		return response{}, err
	}
	result, err := s.service.ReleaseWorkspaceLease(r.Context(), r.command(), r.PathValue("id"), input)
	return workspaceResponse(200, result), err
}

func (s *Server) workspaceFiles(_ http.ResponseWriter, r request) (response, error) {
	files, err := s.service.WorkspaceManifest(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: 200, data: map[string]any{"files": files}}, err
}

func (s *Server) editWorkspace(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[struct {
		platform.WriteFence
		ExpectedGeneration *int                  `json:"expected_generation"`
		Changes            []platform.FileChange `json:"changes"`
	}](r)
	if err != nil {
		return response{}, err
	}
	if input.ExpectedGeneration == nil || *input.ExpectedGeneration < 0 {
		return response{}, platform.Invalid("The expected workspace generation is required.")
	}
	edit := platform.WorkspaceEdit{WriteFence: input.WriteFence, ExpectedGeneration: *input.ExpectedGeneration, Changes: input.Changes}
	result, err := s.service.EditWorkspace(r.Context(), r.command(), r.PathValue("id"), edit)
	return workspaceResponse(200, result), err
}

func (s *Server) diffWorkspace(_ http.ResponseWriter, r request) (response, error) {
	limit, err := pageSize(r, "max_bytes", 1<<20)
	if err != nil {
		return response{}, err
	}
	result, err := s.service.DiffWorkspace(r.Context(), r.Actor, r.PathValue("id"), r.URL.Query().Get("base_revision"), limit)
	return response{status: 200, data: result}, err
}

func (s *Server) checkpointWorkspace(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input, err := body[struct {
		Target     string               `json:"target_durability"`
		Writer     *platform.WriteFence `json:"writer,omitempty"`
		IncludeNew *bool                `json:"include_untracked,omitempty"`
	}](r)
	if err != nil {
		return response{}, err
	}
	includeNew := input.IncludeNew == nil || *input.IncludeNew
	result, err := s.service.RequestWorkspaceCheckpoint(r.Context(), r.command(), r.PathValue("id"), input.Target, *version, input.Writer, includeNew, false)
	if result.Operation != nil {
		return response{status: 202, data: result.Operation, version: result.Operation.Version}, err
	}
	return response{status: 201, data: result.Checkpoint, version: result.WorkspaceVersion}, err
}

func (s *Server) listCheckpoints(_ http.ResponseWriter, r request) (response, error) {
	limit, err := pageSize(r, "limit", 50)
	if err != nil {
		return response{}, err
	}
	result, err := s.service.ListWorkspaceCheckpoints(r.Context(), r.Actor, r.PathValue("id"), r.URL.Query().Get("cursor"), limit)
	return response{status: 200, data: result}, err
}

func (s *Server) restoreWorkspace(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input, err := body[struct {
		Checkpoint string `json:"checkpoint_id"`
		Name       string `json:"name"`
		Mode       string `json:"mode,omitempty"`
	}](r)
	if err != nil {
		return response{}, err
	}
	if input.Mode != "" {
		if input.Name != "" {
			return response{}, platform.Invalid("Use the existing name-based restore or select a restore mode.")
		}
		operation, err := s.service.RestoreWorkspaceAction(r.Context(), r.command(), r.PathValue("id"), input.Checkpoint, input.Mode, *version)
		return response{status: 200, data: operation, version: operation.Version}, err
	}
	result, err := s.service.RestoreWorkspace(r.Context(), r.command(), r.PathValue("id"), input.Checkpoint, input.Name, *version)
	return workspaceResponse(201, result), err
}

func (s *Server) exportWorkspace(w http.ResponseWriter, r request) (response, error) {
	input, err := body[platform.WorkspaceExportRequest](r)
	if err != nil {
		return response{}, err
	}
	if input.Format == "tar" && input.Checkpoint != "" && input.Revision == "" && input.Repository == "" {
		archive, err := s.service.WorkspaceArchive(r.Context(), r.Actor, r.PathValue("id"), input.Checkpoint)
		if err != nil {
			return response{}, err
		}
		return s.streamWorkspaceExport(w, r, input, archive)
	}
	result, err := s.service.CreateWorkspaceExport(r.Context(), r.command(), r.PathValue("id"), input)
	return response{status: 200, data: result}, err
}

func (s *Server) downloadWorkspaceExport(w http.ResponseWriter, r request) (response, error) {
	input, archive, err := s.service.OpenWorkspaceExport(r.Context(), r.Actor, r.PathValue("id"), r.PathValue("artifact"), 0)
	if err != nil {
		return response{}, err
	}
	return s.streamWorkspaceExport(w, r, input, archive)
}

func (s *Server) streamWorkspaceExport(w http.ResponseWriter, r request, input platform.WorkspaceExportRequest,
	archive *platform.PreparedWorkspaceArchive) (response, error) {
	defer archive.Close()
	digest, err := hex.DecodeString(archive.SHA256)
	if err != nil {
		return response{}, err
	}
	media, filename := input.DownloadType()
	w.Header().Set("Content-Type", media)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Content-Length", strconv.FormatInt(archive.Size, 10))
	w.Header().Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(digest)+":")
	w.Header().Set("X-Workspace-Manifest-Digest", archive.ManifestDigest)
	if _, err := io.CopyN(w, archive, archive.Size); err != nil {
		s.log.Error("workspace export interrupted", "request_id", r.ID, "error_type", fmt.Sprintf("%T", err))
	}
	return response{}, nil
}
