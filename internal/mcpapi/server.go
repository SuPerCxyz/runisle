package mcpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/contracts"
	"runisle/internal/platform"
)

const maxMessageBytes = 1 << 20

const ModernProtocol = "2026-07-28"
const LegacyProtocol = "2025-11-25"

type caller struct {
	platform.Actor
	requestID string
}

type callerKey struct{}

func actorFrom(ctx context.Context) caller { return ctx.Value(callerKey{}).(caller) }

type toolsServer struct {
	service  *platform.Service
	registry *contracts.Registry
	logger   *slog.Logger
	tools    map[string]registeredTool
}

type registeredTool struct {
	invoke         func(context.Context, caller, arguments) (string, any, error)
	write          bool
	admin          bool
	runtime        bool
	files          bool
	transfers      bool
	directories    bool
	volumes        bool
	deleteFile     bool
	inspection     bool
	network        bool
	pty            bool
	debug          bool
	controlledStop bool
	attachments    bool
	resident       bool
	projectPolicy  bool
	push           bool
	snapshot       bool
	diskFork       bool
	resume         bool
	memory         bool
	e2b            bool
}

func mcpRequestTimeout(method string, req mcp.Request) time.Duration {
	if method == "tools/call" {
		if r, ok := req.(*mcp.CallToolRequest); ok && r.Params != nil {
			switch r.Params.Name {
			case "sandbox_snapshot_reclaim":
				return 3 * time.Minute
			case "sandbox_artifact_save":
				return 6 * time.Hour
			}
		}
	}
	return 35 * time.Second
}

func HTTP(service *platform.Service, registry *contracts.Registry, logger *slog.Logger, origins string) (http.Handler, error) {
	allowed, err := originsSet(origins)
	if err != nil {
		return nil, err
	}
	server, err := newServer(context.Background(), service, registry, logger, "")
	if err != nil {
		return nil, err
	}
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless: true, PropagateRequestCancellation: true, MaxRequestBodyBytes: maxMessageBytes, Logger: logger,
		// The public proxy terminates TLS on loopback and forwards the public
		// Host header. Origin checks above and bearer authentication still apply.
		DisableLocalhostProtection: true,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if origin := req.Header.Values("Origin"); len(origin) > 1 || len(origin) == 1 && !allowed[origin[0]] {
			http.Error(w, "Origin is not allowed", http.StatusForbidden)
			return
		}
		verify, cancel := context.WithTimeout(req.Context(), 5*time.Second)
		actor, err := service.Authenticate(verify, bearer(req.Header))
		cancel()
		if err != nil {
			writeAuthError(w, err)
			return
		}
		ctx := req.Context()
		if req.Method == http.MethodPost && req.Header.Get("Mcp-Method") == "subscriptions/listen" &&
			req.Header.Get("Mcp-Protocol-Version") == ModernProtocol {
			w = subscriptionWriter{w}
		}
		transport.ServeHTTP(w, req.WithContext(context.WithValue(ctx, callerKey{}, caller{actor, platform.NewID("req")})))
	}), nil
}

func Stdio(ctx context.Context, service *platform.Service, registry *contracts.Registry, logger *slog.Logger, token string) error {
	verify, cancel := context.WithTimeout(ctx, 5*time.Second)
	_, err := service.Authenticate(verify, token)
	cancel()
	if err != nil {
		return err
	}
	lifetime, stop := context.WithCancel(ctx)
	defer stop()
	server, err := newServer(lifetime, service, registry, logger, token)
	if err != nil {
		return err
	}
	return server.Run(ctx, &mcp.StdioTransport{MaxLineLength: maxMessageBytes})
}

func originsSet(values string) (map[string]bool, error) {
	allowed := make(map[string]bool)
	if strings.TrimSpace(values) == "" {
		return allowed, nil
	}
	for item := range strings.SplitSeq(values, ",") {
		origin := strings.TrimSpace(item)
		u, err := url.Parse(origin)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") ||
			u.Path != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
			return nil, errors.New("RUNISLE_MCP_ALLOWED_ORIGINS requires comma-separated exact HTTP origins")
		}
		allowed[origin] = true
	}
	return allowed, nil
}

func bearer(headers http.Header) string {
	if len(headers.Values("Authorization")) != 1 {
		return ""
	}
	scheme, token, found := strings.Cut(headers.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || strings.ContainsAny(token, " \t") {
		return ""
	}
	return token
}

func writeAuthError(w http.ResponseWriter, err error) {
	var denied *platform.Error
	if errors.As(err, &denied) && denied.Status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "Valid credentials are required", http.StatusUnauthorized)
		return
	}
	http.Error(w, "Authentication unavailable", http.StatusServiceUnavailable)
}

func loadTools(service *platform.Service, registry *contracts.Registry, logger *slog.Logger) (*toolsServer, error) {
	api := &toolsServer{service: service, registry: registry, logger: logger}
	api.tools = api.handlers()
	for name, entry := range api.tools {
		definition, found := registry.Definition(name)
		if !found || len(definition.Policy.Scopes) == 0 {
			return nil, fmt.Errorf("tool registration lacks an authorization contract: %s", name)
		}
		if definition.Policy.Approval != "ordinary_rbac" &&
			(definition.Policy.Approval != "policy_grant_or_bound_approval_token" || (!entry.admin && !entry.projectPolicy)) {
			return nil, fmt.Errorf("tool registration lacks a matching approval policy: %s", name)
		}
		for _, scope := range definition.Policy.Scopes {
			kind := scope[strings.LastIndexByte(scope, ':')+1:]
			switch kind {
			case "push":
				if scope != "repository:push" || name != "repository_push" || !entry.admin || !entry.push {
					return nil, fmt.Errorf("tool authorization has no push policy for %s", scope)
				}
				entry.write = true
			case "delete":
				if !entry.admin || !(scope == "volume:delete" && name == "volume_delete" || scope == "project:delete" && name == "project_delete") {
					return nil, fmt.Errorf("tool authorization has no delete policy for %s", scope)
				}
				entry.write = true
			case "write", "build", "exec", "execute", "merge", "debug", "commit":
				entry.write = true
			case "read":
			default:
				return nil, fmt.Errorf("tool authorization has no role mapping for %s", scope)
			}
		}
		api.tools[name] = entry
	}
	return api, nil
}

func newServer(lifetime context.Context, service *platform.Service, registry *contracts.Registry, logger *slog.Logger, stdioToken string) (*mcp.Server, error) {
	api, err := loadTools(service, registry, logger)
	if err != nil {
		return nil, err
	}
	watches := newResourceWatches(lifetime, api)
	server := mcp.NewServer(&mcp.Implementation{Name: "runisle", Version: "4.0.0"}, &mcp.ServerOptions{
		SupportedProtocolVersions: []string{ModernProtocol, LegacyProtocol}, PageSize: 200, Logger: logger,
		SubscribeHandler: watches.subscribe, UnsubscribeHandler: watches.unsubscribe,
		Capabilities: &mcp.ServerCapabilities{
			Tools: &mcp.ToolCapabilities{}, Resources: &mcp.ResourceCapabilities{}, Prompts: &mcp.PromptCapabilities{},
		},
	})
	if stdioToken != "" {
		// Each stdio server owns exactly one authenticated connection.
		watches.stdioNotify = server.ResourceUpdated
	}
	for name, entry := range api.tools {
		definition, _ := registry.Definition(name)
		var annotations mcp.ToolAnnotations
		if err := json.Unmarshal(definition.Annotations, &annotations); err != nil {
			return nil, fmt.Errorf("decode tool annotations: %w", err)
		}
		server.AddTool(&mcp.Tool{Name: name, Description: definition.Description, InputSchema: definition.Input,
			OutputSchema: definition.Output, Annotations: &annotations}, api.call(name, entry))
	}
	api.addResourcesAndPrompts(server)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := ctx.Value(callerKey{}).(caller)
			if stdioToken != "" {
				bounded, cancel := context.WithTimeout(ctx, 35*time.Second)
				actor, err := service.Authenticate(bounded, stdioToken)
				cancel()
				ok = err == nil
				call = caller{actor, platform.NewID("req")}
			}
			if !ok {
				return nil, &jsonrpc.Error{Code: -32001, Message: "Valid credentials are required"}
			}
			if method != "subscriptions/listen" {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, mcpRequestTimeout(method, req))
				defer stop()
			}
			ctx = context.WithValue(ctx, callerKey{}, call)
			if method == "tools/call" {
				if r, ok := req.(*mcp.CallToolRequest); ok && r.Params != nil {
					name := r.Params.Name
					switch name {
					case "sandbox_port_expose", "sandbox_port_list", "sandbox_port_revoke":
						return unavailableTool(call, platform.GuestIngressDisabled())
					case "image_catalog_register":
						return unavailableTool(call, platform.RetiredImageOperation())
					}
					if _, available := api.tools[name]; !available {
						if _, specified := registry.Definition(name); specified {
							return unavailableTool(call, platform.Unsupported("This capability is unavailable in this deployment."))
						}
					}
				}
			}
			if method == "subscriptions/listen" {
				return watches.listen(ctx, next, req.(*mcp.SubscriptionsListenRequest))
			}
			if stdioToken == "" && (method == "resources/subscribe" || method == "resources/unsubscribe") {
				return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "Legacy stateless HTTP has no notification stream."}
			}
			if method == "resources/list" {
				return api.listResources(ctx, req.(*mcp.ListResourcesRequest))
			}
			result, err := next(ctx, method, req)
			if init, ok := result.(*mcp.InitializeResult); ok && err == nil && stdioToken == "" {
				init.Capabilities.Resources.Subscribe = false
			}
			if list, ok := result.(*mcp.ListToolsResult); ok && err == nil {
				filtered := make([]*mcp.Tool, 0, len(list.Tools))
				for _, tool := range list.Tools {
					if api.permitted(call.Actor, api.tools[tool.Name]) == nil {
						filtered = append(filtered, tool)
					}
				}
				list.Tools = filtered
			}
			return result, err
		}
	})
	return server, nil
}

// Authentication has already completed. Never add compatibility stubs to
// tools/list, and never replay an old success receipt for a retired action.
func unavailableTool(c caller, problem *platform.Error) (*mcp.CallToolResult, error) {
	payload, err := json.Marshal(contracts.Result{Status: "error", RequestID: c.requestID, Error: map[string]any{"code": problem.Code, "message": problem.Message, "retryable": false}})
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}}, StructuredContent: json.RawMessage(payload), IsError: true}, nil
}
func (s *toolsServer) permitted(actor platform.Actor, tool registeredTool) error {
	if tool.admin && actor.Role != "admin" || tool.write && actor.Role == "viewer" {
		return platform.Forbidden()
	}
	if tool.push && !s.service.HasRepositoryPush(actor) {
		return platform.Unsupported("An authorized Git HTTPS connection and object storage are required.")
	}
	if tool.runtime {
		if _, err := s.service.RuntimeInfo(actor); err != nil {
			return platform.Unsupported("No runtime is configured for this tenant.")
		}
	}
	if tool.network && !s.service.HasNetwork(actor, false) {
		return platform.Unsupported("Guest network observations are unavailable for this deployment.")
	}
	if tool.inspection && !s.service.HasGuestInspection(actor) {
		return platform.Unsupported("This runtime cannot inspect live Guest metrics or processes.")
	}
	if tool.volumes && !s.service.HasVolumes(actor) {
		return platform.Unsupported("A configured Native Host with local volumes is required.")
	}
	if tool.directories && !s.service.HasDirectories(actor, tool.deleteFile) {
		return platform.Unsupported("Workspace directory operations are unavailable for this runtime.")
	}
	if tool.transfers && !s.service.HasGuestTransfers(actor) {
		return platform.Unsupported("Protected file transfers require private object storage and a Guest workspace helper.")
	}
	if tool.files && !s.service.HasGuestFiles(actor) {
		return platform.Unsupported("Guest files are unavailable for this runtime instance.")
	}
	if tool.pty && !s.service.HasPTYRuntime(actor) {
		return platform.Unsupported("Guest terminals are unavailable for this runtime instance.")
	}
	if tool.debug && !s.service.HasGuestDebug(actor) {
		return platform.Unsupported("Guest debugging is unavailable for this runtime instance.")
	}
	if tool.attachments && !s.service.HasWorkspaceAttachments(actor) {
		return platform.Unsupported("Controlled workspace attachment is unavailable on this runtime.")
	}
	if tool.controlledStop && !s.service.HasSandboxStop(actor) {
		return platform.Unsupported("Controlled stop is unavailable on this runtime instance.")
	}
	if tool.resident && !s.service.HasResidentLifecycle(actor) && !s.service.HasE2BLifecycle(actor) {
		return platform.Unsupported("Pause is unavailable for this runtime instance.")
	}
	if tool.diskFork && !s.service.HasDiskFork(actor) {
		return platform.Unsupported("Independent disk clones are unavailable for this runtime instance.")
	}
	if tool.snapshot && !s.service.HasNativeSnapshots(actor) {
		return platform.Unsupported("Snapshot lifecycle is unavailable for this runtime instance.")
	}
	if tool.memory && !s.service.HasNativeSnapshots(actor) && !s.service.HasE2BLifecycle(actor) ||
		tool.resume && !s.service.HasResidentLifecycle(actor) && !s.service.HasNativeSnapshots(actor) && !s.service.HasE2BLifecycle(actor) ||
		tool.e2b && !s.service.HasE2BLifecycle(actor) {
		return platform.Unsupported("The lifecycle operation is unavailable for this runtime instance.")
	}
	return nil
}

func (s *toolsServer) call(name string, tool registeredTool) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		call := actorFrom(ctx)
		status, data := "ok", any(nil)
		err := s.permitted(call.Actor, tool)
		if err == nil {
			input := req.Params.Arguments
			if len(input) == 0 {
				input = json.RawMessage(`{}`)
			}
			value, decodeErr := contracts.Decode(bytes.NewReader(input))
			fields, object := value.(map[string]any)
			if decodeErr == nil && platform.ClientPathSubmitted(name, fields) {
				err = platform.LocalSourceUnavailable()
			} else if _, stdin := fields["stdin"]; (name == "sandbox_exec" || name == "sandbox_exec_start") && stdin {
				err = platform.Unsupported("Native execution does not accept stdin.")
			} else if decodeErr != nil || !object || s.registry.ValidateInput(name, value) != nil {
				err = platform.Invalid("Arguments do not match the tool schema.")
			} else {
				status, data, err = tool.invoke(ctx, call, fields)
			}
		}
		result := struct {
			contracts.Result
			Warnings []string `json:"warnings,omitempty"`
		}{Result: contracts.Result{Status: status, RequestID: call.requestID, Data: data}}
		if notice, ok := data.(workspaceNotice); ok && err == nil {
			result.Data = notice.data
			result.Warnings = []string{notice.warning}
		}
		if err == nil && tool.diskFork {
			result.Warnings = []string{"cold-disk: The child boots a private copy of the frozen work disk with a new identity. Memory and running processes are not inherited."}
		}
		if err != nil {
			var problem *platform.Error
			if !errors.As(err, &problem) {
				s.logger.Error("tool operation failed", "tool", name, "request_id", call.requestID, "error_type", fmt.Sprintf("%T", err))
				problem = &platform.Error{Code: "PERSISTENCE_FAILED", Message: "The tool operation could not be completed.", Retryable: true}
			}
			if problem.Status == 403 || problem.Status == 404 {
				s.service.LoseAuthorization(ctx, call.Actor, call.requestID, name)
			}
			result.Status, result.Data, result.Error = "error", nil, map[string]any{
				"code": problem.Code, "message": problem.Message, "retryable": problem.Retryable,
			}
		}
		payload, marshalErr := json.Marshal(result)
		if marshalErr == nil {
			var normalized any
			normalized, marshalErr = contracts.Decode(bytes.NewReader(payload))
			if marshalErr == nil {
				marshalErr = s.registry.ValidateOutput(name, normalized)
			}
		}
		if marshalErr != nil {
			s.logger.Error("tool output does not match contract", "tool", name, "request_id", call.requestID)
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "Invalid tool result"}
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}}, StructuredContent: json.RawMessage(payload),
			IsError: err != nil}, nil
	}
}
