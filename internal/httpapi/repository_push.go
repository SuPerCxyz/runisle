package httpapi

import (
	"bytes"
	"io"
	"net/http"

	"runisle/internal/platform"
)

func pushPlanSchema() schema {
	return closedObject(schema{"project_id": id, "repository_id": id, "workspace_id": id, "source_revision": id,
		"destination_ref": textSchema, "remote_name": textSchema, "workspace_version": positiveInteger,
		"project_version": positiveInteger, "checkpoint_id": id, "target_url": textSchema, "provider_instance_id": textSchema,
		"credential_connection_id": id, "secret_ref": id, "secret_version": positiveInteger, "archive_sha256": digestSchema, "object_format": stringEnum("sha1", "sha256"),
		"new_tip": textSchema, "expected_old_tip": textSchema, "pack_bytes": positiveInteger, "request_digest": digestSchema},
		schema{"provider_repo_id": textSchema})
}

func (s *Server) repositoryPushRoutes(mux *http.ServeMux) {
	s.handle(mux, "POST /api/v1/repositories/{id}/push-plans", "repository.push.plan", "", 200, false, false, nil, s.repositoryPushRequest(true))
	s.handle(mux, "POST /api/v1/repositories/{id}/push-grants", "repository.push.grant", "", 201, true, true, pushPlanSchema(),
		func(w http.ResponseWriter, r request) (response, error) {
			w.Header().Set("Cache-Control", "no-store")
			version, err := r.matchVersion(true)
			if err != nil {
				return response{}, err
			}
			plan, err := body[platform.RepositoryPushPlan](r)
			if err != nil {
				return response{}, err
			}
			if plan.Repository != r.PathValue("id") || r.URL.RawQuery != "" {
				return response{}, platform.Invalid("Approve the reviewed repository only.")
			}
			grant, err := s.service.ApproveRepositoryPush(r.Context(), r.command(), plan, *version)
			return response{status: 201, data: grant}, err
		})
	s.handle(mux, "DELETE /api/v1/projects/{id}/repositories/{repository}/push-grants/{grant}", "repository.push.revoke", "", 200, true, true, nil,
		func(w http.ResponseWriter, r request) (response, error) {
			w.Header().Set("Cache-Control", "no-store")
			version, err := retentionVersion(r)
			if err != nil {
				return response{}, err
			}
			grant, err := s.service.RevokeRepositoryPush(r.Context(), r.command(), r.PathValue("id"), r.PathValue("repository"), r.PathValue("grant"), version)
			return response{status: 200, data: grant}, err
		})
	s.handle(mux, "POST /api/v1/repositories/{id}/pushes", "repository.push", "repository_push", 202, true, false, nil, s.repositoryPushRequest(false))
	s.handle(mux, "GET /api/v1/workspaces/{id}/repositories/{repository}/push-status", "workspace.push.status", "", 200, false, false, nil,
		func(w http.ResponseWriter, r request) (response, error) {
			w.Header().Set("Cache-Control", "no-store")
			result, err := s.service.WorkspacePushStatus(r.Context(), r.Actor, r.PathValue("id"), r.PathValue("repository"))
			return response{status: 200, data: result}, err
		})
	s.handle(mux, "GET /api/v1/repositories/{id}/pushes/{operation}", "repository.push.status", "", 200, false, false, nil,
		func(w http.ResponseWriter, r request) (response, error) {
			w.Header().Set("Cache-Control", "no-store")
			result, err := s.service.RepositoryPushStatus(r.Context(), r.Actor, r.PathValue("id"), r.PathValue("operation"))
			return response{status: 200, data: result}, err
		})
	s.handle(mux, "POST /api/v1/repositories/{id}/pushes/{operation}/reconcile", "repository.push.reconcile", "", 200, true, false, nil,
		func(w http.ResponseWriter, r request) (response, error) {
			w.Header().Set("Cache-Control", "no-store")
			raw, err := io.ReadAll(io.LimitReader(r.Body, 65))
			if err != nil || len(raw) > 64 || r.URL.RawQuery != "" || len(bytes.TrimSpace(raw)) != 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				return response{}, platform.Invalid("Reconciliation only checks the originally approved branch.")
			}
			result, err := s.service.ReconcileRepositoryPush(r.Context(), r.command(), r.PathValue("id"), r.PathValue("operation"))
			return response{status: 200, data: result}, err
		})
}

func (s *Server) repositoryPushRequest(preview bool) endpoint {
	return func(w http.ResponseWriter, r request) (response, error) {
		w.Header().Set("Cache-Control", "no-store")
		version, err := r.matchVersion(false)
		if err != nil {
			return response{}, err
		}
		fields, err := body[map[string]any](r)
		if err != nil {
			return response{}, err
		}
		if r.URL.RawQuery != "" {
			return response{}, platform.Invalid("No query parameters are accepted.")
		}
		for _, key := range []string{"idempotency_key", "expected_version", "repository_id", "approval_token"} {
			if _, present := fields[key]; present {
				return response{}, platform.Invalid("Use the repository path, conditional headers and a server-side grant.")
			}
		}
		fields["repository_id"] = r.PathValue("id")
		if preview {
			fields["idempotency_key"] = r.ID
		} else {
			fields["idempotency_key"] = r.command().Key
		}
		if version != nil {
			fields["expected_version"] = *version
		}
		if err = s.checkInput("repository_push", fields); err != nil {
			return response{}, err
		}
		input, err := cast[platform.RepositoryPushInput](fields)
		if err != nil {
			return response{}, err
		}
		if preview {
			plan, err := s.service.PlanRepositoryPush(r.Context(), r.Actor, input, version)
			return response{200, plan, plan.Version}, err
		}
		op, err := s.service.PushRepository(r.Context(), r.command(), input, version)
		return response{status: 202, data: op}, err
	}
}
