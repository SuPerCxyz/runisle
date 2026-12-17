package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"runisle/contracts"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
)

const maxJSON = 1 << 20

type Server struct {
	web        webConfig
	service    *platform.Service
	schemas    *contracts.Registry
	log        *slog.Logger
	api        map[string]map[string]any
	apiSchemas map[string]any
	apiErr     error
}

type request struct {
	*http.Request
	Actor platform.Actor
	ID    string
}

type response struct {
	status  int
	data    any
	version int
}

type endpoint func(http.ResponseWriter, request) (response, error)

func New(service *platform.Service, schemas *contracts.Registry, log *slog.Logger) http.Handler {
	return newAPI(service, schemas, log, webConfig{})
}
func newAPI(service *platform.Service, schemas *contracts.Registry, log *slog.Logger, web webConfig) http.Handler {
	s, mux := registerAPI(service, schemas, log)
	s.web = web
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func registerAPI(service *platform.Service, schemas *contracts.Registry, log *slog.Logger) (*Server, *http.ServeMux) {
	s := &Server{service: service, schemas: schemas, log: log, api: make(map[string]map[string]any), apiSchemas: apiComponents()}
	mux := http.NewServeMux()
	s.documentOperationComponent()
	s.webRoutes(mux)
	s.documentPublic("GET /healthz", "health", 204, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }, mux)
	s.documentPublic("GET /readyz", "readiness", 204, s.ready, mux)
	s.documentPublic("GET /api/v1/openapi.json", "openapi.get", 200, s.openAPI, mux)
	s.handle(mux, "GET /api/v1/me", "identity.current", "", 200, false, false, nil, s.me)
	s.handle(mux, "GET /api/v1/tenants/{id}", "tenant.get", "", 200, false, false, nil, s.tenant)
	s.handle(mux, "PATCH /api/v1/tenants/{id}", "tenant.quota", "", 200, true, true, quotaSchema, s.quota)
	s.registerMatrixQuota(mux)
	s.registerRepositorySecrets(mux)
	s.handle(mux, "GET /api/v1/users", "user.list", "", 200, false, false, nil, s.listUsers)
	s.handle(mux, "GET /api/v1/users/{id}", "user.get", "", 200, false, false, nil, s.getUser)
	s.handle(mux, "GET /api/v1/api-keys", "key.list", "", 200, false, false, nil, s.listAPIKeys)
	s.handle(mux, "POST /api/v1/users", "user.create", "", 201, true, false, userSchema, s.createUser)
	s.handle(mux, "PATCH /api/v1/users/{id}/membership", "user.role", "", 200, true, true, membershipSchema, s.userRole)
	s.handle(mux, "POST /api/v1/api-keys", "key.issue", "", 201, true, false, issueKeySchema, s.issueKey)
	s.handle(mux, "DELETE /api/v1/api-keys/{id}", "key.revoke", "", 200, true, false, nil, s.revokeKey)
	s.handle(mux, "POST /api/v1/projects", "project.create", "project_create", 201, true, false, nil, s.createProject)
	s.handle(mux, "GET /api/v1/projects", "project.list", "project_list", 200, false, false, nil, s.listProjects)
	s.handle(mux, "GET /api/v1/projects/{id}", "project.get", "project_get", 200, false, false, nil, s.getProject)
	s.handle(mux, "GET /api/v1/projects/{id}/access", "project.access", "", 200, false, false, nil, s.getProjectAccess)
	s.handle(mux, "PATCH /api/v1/projects/{id}/members/{user}", "project.member.set", "", 200, true, true, jsonObject(schema{"role": stringEnum("editor", "viewer")}, "role"), s.changeProjectMember)
	s.handle(mux, "DELETE /api/v1/projects/{id}/members/{user}", "project.member.revoke", "", 200, true, true, nil, s.changeProjectMember)
	s.handle(mux, "PATCH /api/v1/projects/{id}", "project.update", "", 200, true, true, projectUpdateSchema, s.updateProject)
	s.projectRetentionRoutes(mux)
	s.connectorRoutes(mux)
	s.applicationRoutes(mux)
	s.handle(mux, "POST /api/v1/projects/{id}/archive", "project.archive", "project_archive", 202, true, true, nil, s.archiveProject)
	s.handle(mux, "POST /api/v1/projects/{id}/identities", "project.identity.bind", "project_identity_bind", 201, true, true, nil,
		s.contractEndpoint("project_identity_bind", []string{"project_id"}, 201, true, s.service.ProjectIdentityAction, func(any) int { return 0 }))
	s.withAPIRequest("POST /api/v1/projects/{id}/identities", "project_identity_bind", []string{"project_id"}, false)
	s.handle(mux, "DELETE /api/v1/projects/{id}/identities/{identity}", "project.identity.revoke", "", 200, true, true, nil, s.revokeIdentity)
	s.handle(mux, "GET /api/v1/operations/{id}", "operation.get", "operation_get", 200, false, false, nil, s.getOperation)
	s.handle(mux, "POST /api/v1/operations/{id}/cancel", "operation.cancel", "operation_cancel", 200, true, false, nil, s.cancelOperation)
	s.handle(mux, "POST /api/v1/operations/{id}/retry", "operation.retry", "", 202, true, true, nil, s.retryOperation)
	s.handle(mux, "GET /api/v1/events", "events.list", "", 200, false, false, nil, s.events)
	s.handle(mux, "GET /api/v1/audit-logs", "audit.list", "", 200, false, false, nil, s.audit)
	s.handle(mux, "GET /api/v1/mcp/tools", "mcp.catalogue", "", 200, false, false, nil, func(_ http.ResponseWriter, r request) (response, error) {
		value, err := mcpapi.ReadToolCatalogue(s.service, s.schemas, s.log, r.Actor)
		return response{status: http.StatusOK, data: value}, err
	})
	s.handle(mux, "GET /api/v1/mcp/tools/{name}", "mcp.schema", "", 200, false, false, nil, func(_ http.ResponseWriter, r request) (response, error) {
		value, err := mcpapi.ReadToolSchemas(s.service, s.schemas, s.log, r.Actor, r.PathValue("name"))
		return response{status: http.StatusOK, data: value}, err
	})
	s.handle(mux, "GET /metrics", "metrics.read", "", 200, false, false, nil, s.metrics)
	s.storageRoutes(mux)
	s.volumeRoutes(mux)
	s.gitRoutes(mux)
	s.sessionRoutes(mux)
	s.environmentRoutes(mux)
	s.testRoutes(mux)
	s.browserProviderRoutes(mux)
	s.agentRoutes(mux)
	s.workspaceMergeRoutes(mux)
	s.knowledgeRoutes(mux)
	s.runtimeRoutes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.writeError(w, platform.NewID("req"), platform.NotFound())
	})
	return s, mux
}

func (s *Server) handle(mux *http.ServeMux, pattern, action, contract string, success int,
	requiresKey, requiresVersion bool, body map[string]any, handler endpoint) {
	s.handleSized(mux, pattern, action, contract, success, requiresKey, requiresVersion, body, maxJSON, handler)
}

func requestTimeout(action string) time.Duration {
	switch action {
	case "sandbox.snapshot.reclaim":
		return 3 * time.Minute
	case "sandbox.artifact.save", "sandbox.artifact.download":
		return 6 * time.Hour
	}
	return 35 * time.Second
}

func (s *Server) handleSized(mux *http.ServeMux, pattern, action, contract string, success int,
	requiresKey, requiresVersion bool, body map[string]any, maxBody int64, handler endpoint) {
	s.document(pattern, action, contract, success, requiresKey, requiresVersion, body)
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), requestTimeout(action))
		defer cancel()
		r = r.WithContext(ctx)
		id := platform.NewID("req")
		w.Header().Set("X-Request-ID", id)
		actor, err := s.principal(r, action)
		if err != nil {
			s.writeError(w, id, err)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		result, err := handler(w, request{Request: r, Actor: actor, ID: id})
		if err != nil {
			var problem *platform.Error
			if errors.As(err, &problem) && (problem.Status == 403 || problem.Status == 404) {
				s.service.LoseAuthorization(r.Context(), actor, id, action)
			}
			s.writeError(w, id, err)
			return
		}
		if result.status == 0 {
			return
		}
		if contract != "" {
			status := "ok"
			if result.status == http.StatusAccepted {
				status = "accepted"
			}
			wire := result.data
			switch operation := wire.(type) {
			case platform.Operation:
				wire = operation.OperationView
			case platform.SessionOpening:
				status = operation.Status()
			case interface{ ContractData() any }:
				wire = operation.ContractData()
			}
			v := contracts.Result{Status: status, RequestID: id, Data: wire}
			data, err := json.Marshal(v)
			if err == nil {
				var normalized any
				normalized, err = contracts.Decode(bytes.NewReader(data))
				if err == nil {
					err = s.schemas.ValidateOutput(contract, normalized)
				}
			}
			if err != nil {
				s.log.Error("output schema rejected response", "request_id", id, "tool", contract, "error_type", fmt.Sprintf("%T", err))
				s.writeError(w, id, err)
				return
			}
		}
		if result.version != 0 {
			w.Header().Set("ETag", strconv.Quote(strconv.Itoa(result.version)))
		}
		if op, ok := result.data.(platform.Operation); ok && result.status == http.StatusAccepted {
			w.Header().Set("Location", "/api/v1/operations/"+op.ID)
		}
		if b, ok := result.data.(platform.ImageBuild); ok && result.status == http.StatusAccepted {
			w.Header().Set("Location", "/api/v1/operations/"+b.Operation)
		}
		if r.Method == "GET" && len(r.CookiesNamed(webCookie)) > 0 {
			live, err := s.service.RevalidateActor(r.Context(), actor)
			if err != nil {
				s.writeError(w, id, err)
				return
			}
			if live.Role != actor.Role {
				s.writeError(w, id, platform.Forbidden())
				return
			}
		}
		if exactHeader(r, "X-RunIsle-Console", "1") {
			op, isOperation := result.data.(platform.Operation)
			result.data, err = consoleResult(action, result.data)
			if err != nil {
				s.writeError(w, id, err)
				return
			}
			if action == "operation.get" && isOperation {
				canCancel, canRetry, err := s.service.ConsoleControls(r.Context(), actor, op)
				if err != nil {
					s.writeError(w, id, err)
					return
				}
				fields := result.data.(schema)
				fields["can_cancel"], fields["can_retry"] = canCancel, canRetry
			}
		}
		writeJSON(w, result.status, result.data)
	})
}

func (s *Server) writeError(w http.ResponseWriter, id string, err error) {
	var problem *platform.Error
	if !errors.As(err, &problem) {
		s.log.Error("application request failed", "request_id", id, "error_type", fmt.Sprintf("%T", err))
		problem = &platform.Error{Code: "PERSISTENCE_FAILED", Message: "The request could not be completed.", Status: 500, Retryable: true}
	}
	if problem.Status == 401 {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	writeJSON(w, problem.Status, map[string]any{"code": problem.Code, "message": problem.Message, "request_id": id,
		"retryable": problem.Retryable, "details": map[string]any{}})
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	if err := s.service.Ping(r.Context()); err != nil {
		s.writeError(w, platform.NewID("req"), &platform.Error{Code: "DATABASE_UNAVAILABLE", Message: "Database is unavailable.", Status: 503, Retryable: true})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (r request) command() platform.Command {
	return platform.Command{Console: exactHeader(r.Request, "X-RunIsle-Console", "1"), Actor: r.Actor, Key: r.Header.Get("Idempotency-Key"), RequestID: r.ID}
}

func (r request) matchVersion(required bool) (*int, error) {
	raw := r.Header.Get("If-Match")
	if raw == "" && !required {
		return nil, nil
	}
	value, err := strconv.Unquote(raw)
	version, parseErr := strconv.ParseInt(value, 10, 32)
	if err != nil || parseErr != nil || version < 0 {
		return nil, platform.Invalid("If-Match must contain the quoted resource version.")
	}
	parsed := int(version)
	return &parsed, nil
}

func body[T any](r request) (T, error) {
	var dst *T
	var zero T
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&dst); err != nil || dst == nil {
		return zero, platform.Invalid("Invalid JSON request body.")
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return zero, platform.Invalid("The request must contain one JSON value.")
	}
	return *dst, nil
}

func cast[T any](data any) (T, error) {
	var dst T
	b, err := json.Marshal(data)
	if err == nil {
		err = json.Unmarshal(b, &dst)
	}
	return dst, err
}

func (s *Server) checkInput(contract string, data any) error {
	if err := s.schemas.ValidateInput(contract, data); err != nil {
		if platform.ClientPathSubmitted(contract, data) {
			return platform.LocalSourceUnavailable()
		}
		return platform.Invalid("The request does not match the operation schema.")
	}
	return nil
}

func (s *Server) me(_ http.ResponseWriter, r request) (response, error) {
	return response{status: 200, data: r.Actor}, nil
}

func (s *Server) tenant(_ http.ResponseWriter, r request) (response, error) {
	if r.PathValue("id") != r.Actor.TenantID {
		return response{}, platform.NotFound()
	}
	tenant, err := s.service.GetTenant(r.Context(), r.Actor)
	return response{200, tenant, tenant.Version}, err
}

func (s *Server) quota(_ http.ResponseWriter, r request) (response, error) {
	if r.PathValue("id") != r.Actor.TenantID {
		return response{}, platform.NotFound()
	}
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input, err := body[platform.TenantQuota](r)
	if err != nil {
		return response{}, err
	}
	tenant, err := s.service.SetQuota(r.Context(), r.command(), *version, input)
	return response{200, tenant, tenant.Version}, err
}

func (s *Server) createUser(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[struct {
		Name string `json:"name"`
		Role string `json:"role"`
	}](r)
	if err != nil {
		return response{}, err
	}
	user, err := s.service.CreateUser(r.Context(), r.command(), input.Name, input.Role)
	return response{201, user, user.Version}, err
}

func (s *Server) userRole(_ http.ResponseWriter, r request) (response, error) {
	version, err := r.matchVersion(true)
	if err != nil {
		return response{}, err
	}
	input, err := body[struct {
		Role               string `json:"role"`
		Revoked            *bool  `json:"revoked"`
		ArtifactQuotaBytes *int64 `json:"artifact_quota_bytes"`
	}](r)
	if err != nil {
		return response{}, err
	}
	user, err := s.service.SetMembership(r.Context(), r.command(), r.PathValue("id"), *version, platform.MembershipUpdate{
		Role: input.Role, Revoked: input.Revoked, ArtifactQuotaBytes: input.ArtifactQuotaBytes})
	return response{200, user, user.Version}, err
}

func (s *Server) issueKey(_ http.ResponseWriter, r request) (response, error) {
	input, err := body[struct {
		UserID    string    `json:"user_id"`
		Name      string    `json:"name"`
		ExpiresAt time.Time `json:"expires_at"`
	}](r)
	if err != nil {
		return response{}, err
	}
	key, token, err := s.service.IssueKey(r.Context(), r.command(), input.UserID, input.Name, input.ExpiresAt)
	status := http.StatusCreated
	if token == "" {
		status = http.StatusOK
	}
	return response{status: status, data: struct {
		platform.APIKey
		Token    string `json:"token,omitempty"`
		Replayed bool   `json:"replayed"`
	}{key, token, token == ""}}, err
}

func (s *Server) revokeKey(_ http.ResponseWriter, r request) (response, error) {
	key, err := s.service.RevokeKey(r.Context(), r.command(), r.PathValue("id"))
	return response{status: 200, data: key}, err
}
