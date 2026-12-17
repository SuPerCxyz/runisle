package httpapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"runisle/internal/platform"
)

func (s *Server) sandboxTransferRoutes(mux *http.ServeMux) {
	s.handle(mux, "POST /api/v1/sandboxes/{id}/artifacts", "sandbox.artifact.save", "sandbox_artifact_save", 201, true, false, nil, func(_ http.ResponseWriter, r request) (response, error) {
		fields, err := body[struct {
			Path string `json:"path"`
		}](r)
		if err != nil {
			return response{}, err
		}
		item, err := s.service.SaveSandboxArtifact(r.Context(), r.command(), r.PathValue("id"), fields.Path)
		return response{status: 201, data: item}, err
	})
	s.handle(mux, "GET /api/v1/sandbox-artifacts", "sandbox.artifact.list", "sandbox_artifact_list", 200, false, false, nil, func(_ http.ResponseWriter, r request) (response, error) {
		limit, err := pageSize(r, "limit", 50)
		if err != nil {
			return response{}, err
		}
		q := r.URL.Query()
		items, err := s.service.SandboxArtifacts(r.Context(), r.Actor, q.Get("project_id"), q.Get("sandbox_id"), q.Get("cursor"), limit)
		return response{status: 200, data: items}, err
	})
	s.handle(mux, "GET /api/v1/sandbox-artifacts/usage", "sandbox.artifact.usage", "", 200, false, false, nil, func(_ http.ResponseWriter, r request) (response, error) {
		usage, err := s.service.SandboxArtifactUsage(r.Context(), r.Actor)
		return response{status: 200, data: usage}, err
	})
	s.handle(mux, "GET /api/v1/sandbox-artifacts/{id}/download", "sandbox.artifact.download", "", 200, false, false, nil, s.downloadSandboxArtifact)
	s.handle(mux, "DELETE /api/v1/sandbox-artifacts/{id}", "sandbox.artifact.delete", "sandbox_artifact_delete", 200, true, false, nil, func(_ http.ResponseWriter, r request) (response, error) {
		deleted, err := s.service.DeleteSandboxArtifact(r.Context(), r.command(), r.PathValue("id"))
		return response{status: 200, data: deleted}, err
	})
	s.handle(mux, "POST /api/v1/uploads/{id}/complete", "storage.upload.complete", "", 200, true, false, nil, s.completeFileUpload)
	s.handle(mux, "POST /api/v1/sandboxes/{id}/files/upload", "sandbox.file.upload", "sandbox_upload_file", 200, true, false, nil, s.uploadGuestFile)
	s.handle(mux, "POST /api/v1/sandboxes/{id}/files/download", "sandbox.file.download", "sandbox_download_file", 200, false, false, nil, s.downloadGuestFile)
	s.handle(mux, "GET /api/v1/sandboxes/{id}/files/downloads/{artifact}", "sandbox.file.download.read", "", 200, false, false, nil, s.readGuestAttachment)
}

func writeSandboxArtifactHeaders(w http.ResponseWriter, item platform.SandboxArtifact) error {
	digest, err := hex.DecodeString(item.SHA256)
	if err != nil || len(digest) != sha256.Size {
		return &platform.Error{Code: "ARTIFACT_UNVERIFIED", Message: "The artifact could not be verified.", Status: http.StatusConflict}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, item.Filename))
	w.Header().Set("Content-Length", strconv.FormatInt(item.Size, 10))
	w.Header().Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(digest)+":")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, no-store")
	return nil
}

type artifactResponseWriter struct {
	w       http.ResponseWriter
	started *bool
}

func (w artifactResponseWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		*w.started = true
	}
	return w.w.Write(p)
}

func (s *Server) downloadSandboxArtifact(w http.ResponseWriter, r request) (response, error) {
	started := false
	err := s.service.StreamSandboxArtifact(r.Context(), r.command(), r.PathValue("id"), func(item platform.SandboxArtifact, data io.Reader) error {
		if err := writeSandboxArtifactHeaders(w, item); err != nil {
			return err
		}
		_, err := io.Copy(artifactResponseWriter{w: w, started: &started}, data)
		if err != nil {
			s.log.Error("sandbox artifact download interrupted", "request_id", r.ID, "error_type", fmt.Sprintf("%T", err))
		}
		return err
	})
	if err != nil {
		if started {
			// Headers and partial bytes already left the server. Abort the
			// connection instead of terminating an unverified response cleanly.
			panic(http.ErrAbortHandler)
		}
		for _, header := range []string{"Content-Length", "Content-Digest", "Content-Disposition", "Content-Type"} {
			w.Header().Del(header)
		}
		return response{}, err
	}
	return response{}, nil
}

func (s *Server) completeFileUpload(_ http.ResponseWriter, r request) (response, error) {
	if r.ContentLength != 0 {
		if _, err := body[struct{}](r); err != nil {
			return response{}, err
		}
	}
	result, err := s.service.CompleteFileUpload(r.Context(), r.command(), r.PathValue("id"))
	return response{status: 200, data: result}, err
}

func (s *Server) uploadGuestFile(_ http.ResponseWriter, r request) (response, error) {
	fields, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	for _, name := range []string{"sandbox_id", "idempotency_key", "approval_token", "expected_version"} {
		if _, exists := fields[name]; exists {
			return response{}, platform.Invalid("Put the target and request controls in the URL and headers.")
		}
	}
	version, err := r.matchVersion(false)
	if err != nil {
		return response{}, err
	}
	if version != nil {
		fields["expected_version"] = *version
	}
	fields["sandbox_id"], fields["idempotency_key"] = r.PathValue("id"), r.command().Key
	if err := s.checkInput("sandbox_upload_file", fields); err != nil {
		return response{}, err
	}
	input, err := cast[platform.GuestUpload](fields)
	if err != nil {
		return response{}, platform.Invalid("Invalid file upload request.")
	}
	op, err := s.service.UploadSandboxFile(r.Context(), r.command(), r.PathValue("id"), input)
	return response{status: 200, data: op, version: op.Version}, err
}

func (s *Server) downloadGuestFile(_ http.ResponseWriter, r request) (response, error) {
	fields, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	if _, exists := fields["sandbox_id"]; exists {
		return response{}, platform.Invalid("Put the sandbox ID in the URL.")
	}
	fields["sandbox_id"] = r.PathValue("id")
	if err := s.checkInput("sandbox_download_file", fields); err != nil {
		return response{}, err
	}
	name, _ := fields["path"].(string)
	limit := int64(platform.MaxObjectSize)
	if size, ok := fields["max_bytes"].(float64); ok {
		limit = int64(size)
	}
	result, err := s.service.DownloadSandboxFile(r.Context(), r.command(), r.PathValue("id"), name, limit)
	return response{status: 200, data: result}, err
}

func (s *Server) readGuestAttachment(w http.ResponseWriter, r request) (response, error) {
	data, err := s.service.OpenSandboxFile(r.Context(), r.command(), r.PathValue("id"), r.PathValue("artifact"), 0)
	if err != nil {
		return response{}, err
	}
	return s.writeGuestAttachment(w, r, "guest-file.bin", data)
}
func (s *Server) writeGuestAttachment(w http.ResponseWriter, r request, name string, data []byte) (response, error) {
	digest := sha256.Sum256(data)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(digest[:])+":")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, no-store")
	if _, err := w.Write(data); err != nil {
		s.log.Error("guest attachment interrupted", "request_id", r.ID, "error_type", fmt.Sprintf("%T", err))
	}
	return response{}, nil
}
