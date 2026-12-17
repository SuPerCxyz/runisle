package httpapi

import (
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"

	"runisle/internal/platform"
)

func (s *Server) gitRoutes(mux *http.ServeMux) {
	s.repositoryPushRoutes(mux)
	s.repositoryAliasRoutes(mux)
	for _, route := range []struct {
		path, contract string
		fields         []string
	}{
		{"POST /api/v1/projects/{id}/repository-sync-plans", "repository_sync_plan", []string{"project_id"}},
		{"POST /api/v1/repositories/{binding}/sync-plans", "repository_sync_plan", nil},
	} {
		s.handle(mux, route.path, route.contract, route.contract, 200, false, false, nil,
			s.repositoryReadRequest(route.contract, route.fields))
	}
	s.handle(mux, "POST /api/v1/repositories/probe", "repository_probe", "repository_probe", 200, false, false, nil, s.probeRepository)
	s.handle(mux, "POST /api/v1/projects/{id}/repositories/{repository}/verify", "repository.identity.verify", "", 200, true, false, nil, s.verifyRepositoryIdentity)
	s.handle(mux, "GET /api/v1/sync-plans/{id}", "repository.sync.get", "", 200, false, false, nil, s.getRepositorySync)
	s.handle(mux, "POST /api/v1/sync-plans/{id}/apply", "repository_sync_apply", "repository_sync_apply", 201, true, true, nil, s.applyRepositorySync)
	s.handle(mux, "POST /api/v1/projects/{id}/git-connector-manifests", "repository.connector.stage", "", 201, true, true, nil, s.stageGitConnector)
	s.handle(mux, "GET /api/v1/projects/{id}/revisions/{revision}/repositories/{repository}/archive",
		"repository.archive.get", "", 200, false, false, nil, s.downloadGitArchive)
}

func (s *Server) stageGitConnector(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input, err := body[platform.GitConnectorUpload](r)
	if err != nil {
		return response{}, err
	}
	stage, err := s.service.StageGitConnector(r.Context(), r.command(), r.PathValue("id"), *version, input)
	return response{status: 201, data: stage}, err
}

func (s *Server) downloadGitArchive(w http.ResponseWriter, r request) (response, error) {
	archive, err := s.service.GitRepositoryArchive(r.Context(), r.Actor, r.PathValue("id"), r.PathValue("revision"), r.PathValue("repository"))
	if err != nil {
		return response{}, err
	}
	defer archive.Close()
	digest, err := hex.DecodeString(archive.SHA256)
	if err != nil {
		return response{}, err
	}
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Content-Disposition", `attachment; filename="git-archive.tar"`)
	w.Header().Set("Content-Length", strconv.FormatInt(archive.Size, 10))
	w.Header().Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(digest)+":")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, archive)
	return response{}, nil
}

func (s *Server) probeRepository(_ http.ResponseWriter, r request) (response, error) {
	data, err := body[map[string]any](r)
	if err != nil {
		return response{}, err
	}
	if err := s.checkInput("repository_probe", data); err != nil {
		return response{}, err
	}
	ref := r.URL.Query().Get("ref")
	value, err := s.service.ProbeRepositoryRef(r.Context(), r.Actor, data, ref)
	return response{status: 200, data: value}, err
}

func (s *Server) repositoryReadRequest(contract string, pathFields []string) endpoint {
	return func(_ http.ResponseWriter, r request) (response, error) {
		data, err := body[map[string]any](r)
		if err != nil {
			return response{}, err
		}
		for _, key := range pathFields {
			if _, duplicate := data[key]; duplicate {
				return response{}, platform.Invalid("The resource ID belongs in the request path.")
			}
			data[key] = r.PathValue("id")
		}
		if contract == "repository_sync_plan" && r.PathValue("binding") != "" {
			if _, duplicate := data["repository_id"]; duplicate {
				return response{}, platform.Invalid("The repository ID belongs in the request path.")
			}
			data["repository_id"] = r.PathValue("binding")
		}
		if err := s.checkInput(contract, data); err != nil {
			return response{}, err
		}
		value, err := s.service.RepositoryAction(r.Context(), r.command(), contract, data)
		return response{status: 200, data: value}, err
	}
}

func (s *Server) verifyRepositoryIdentity(_ http.ResponseWriter, r request) (response, error) {
	args, err := body[struct {
		URL        string `json:"repository_url"`
		Connection string `json:"credential_connection_id"`
		Previous   string `json:"previous_alias_id"`
		Expected   string `json:"expected_provider_repo_id"`
	}](r)
	if err != nil {
		return response{}, err
	}
	identity, err := s.service.VerifyRepositoryEvidence(r.Context(), r.command(), r.PathValue("id"), r.PathValue("repository"), args.URL, args.Connection, args.Previous, args.Expected)
	return response{status: 200, data: identity}, err
}

func (s *Server) getRepositorySync(_ http.ResponseWriter, r request) (response, error) {
	plan, err := s.service.GetGitSyncPlan(r.Context(), r.Actor, r.PathValue("id"))
	return response{status: 200, data: plan}, err
}

func (s *Server) applyRepositorySync(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	var arguments struct {
		Uploaded []string `json:"uploaded_artifact_ids,omitempty"`
	}
	if r.ContentLength != 0 {
		arguments, err = body[struct {
			Uploaded []string `json:"uploaded_artifact_ids,omitempty"`
		}](r)
		if err != nil {
			return response{}, err
		}
	}
	if len(arguments.Uploaded) > 10000 {
		return response{}, platform.Invalid("Too many upload references.")
	}
	for _, id := range arguments.Uploaded {
		if !platform.ValidID(id) {
			return response{}, platform.Invalid("Invalid upload reference.")
		}
	}
	value, err := s.service.ApplyGitSyncPlan(r.Context(), r.command(), r.PathValue("id"), *version, arguments.Uploaded)
	return response{status: 201, data: value, version: value.Version}, err
}
