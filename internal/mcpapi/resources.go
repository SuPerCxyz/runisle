package mcpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/platform"
)

func (s *toolsServer) addResourcesAndPrompts(server *mcp.Server) {
	for _, resource := range []*mcp.ResourceTemplate{
		{URITemplate: "microvm://projects/{project_id}", Name: "project", MIMEType: "application/json"},
		{URITemplate: "microvm://projects/{project_id}/revisions/{revision_id}", Name: "project_revision", MIMEType: "application/json"},
		{URITemplate: "microvm://workspaces/{workspace_id}", Name: "workspace", MIMEType: "application/json"},
		{URITemplate: "microvm://workspaces/{workspace_id}/exports/{artifact_id}", Name: "workspace_export"},
		{URITemplate: "microvm://sessions/{session_id}", Name: "session", MIMEType: "application/json"},
		{URITemplate: "microvm://images/{image_id}/revisions/{template_revision_id}", Name: "environment_image", MIMEType: "application/json"},
		{URITemplate: "microvm://environment-profiles/{profile_id}/revisions/{profile_revision_id}", Name: "environment_profile", MIMEType: "application/json"},
		{URITemplate: "microvm://environment-plans/{plan_id}", Name: "environment_plan", MIMEType: "application/json"},
		{URITemplate: "microvm://runtime-providers/{runtime_instance_id}", Name: "runtime_provider", MIMEType: "application/json"},
		{URITemplate: "microvm://browser-providers/{provider_id}", Name: "browser_provider", MIMEType: "application/json"},
		{URITemplate: "microvm://projects/{project_id}/environment-history", Name: "environment_history", MIMEType: "application/json"},
		{URITemplate: "microvm://test-targets/{target_id}", Name: "test_target", MIMEType: "application/json"},
		{URITemplate: "microvm://test-plans/{test_plan_id}/revisions/{test_plan_revision_id}", Name: "test_plan", MIMEType: "application/json"},
		{URITemplate: "microvm://test-runs/{test_run_id}", Name: "test_run", MIMEType: "application/json"},
		{URITemplate: "microvm://test-runs/{test_run_id}/preview", Name: "test_run_preview", MIMEType: "application/json"},
		{URITemplate: "microvm://test-runs/{test_run_id}/artifacts", Name: "test_run_artifacts", MIMEType: "application/json"},
		{URITemplate: "microvm://test-runs/{test_run_id}/artifacts/{artifact_id}", Name: "test_artifact"},
		{URITemplate: "microvm://operations/{operation_id}", Name: "operation", MIMEType: "application/json"},
		{URITemplate: "microvm://sandbox/{sandbox_id}/exports/{artifact_id}", Name: "guest_file_export", MIMEType: "application/octet-stream"},
		{URITemplate: "microvm://sandbox/{sandbox_id}", Name: "sandbox", MIMEType: "application/json"},
	} {
		server.AddResourceTemplate(resource, s.readResource)
	}
	server.AddPrompt(&mcp.Prompt{Name: "review_workspace_changes", Description: "Review a visible workspace against its immutable project revision.",
		Arguments: []*mcp.PromptArgument{{Name: "workspace_id", Required: true}}}, s.reviewWorkspace)
	s.addWorkflowPrompts(server)
}

func (s *toolsServer) listResources(ctx context.Context, req *mcp.ListResourcesRequest) (*mcp.ListResourcesResult, error) {
	call := actorFrom(ctx)
	var cursor string
	if req.Params != nil {
		cursor = req.Params.Cursor
	}
	page, err := s.service.ListProjects(ctx, call.Actor, platform.ProjectFilter{Cursor: cursor, Limit: 50})
	if err != nil {
		return nil, s.lookupError(ctx, "resources/list", err)
	}
	result := &mcp.ListResourcesResult{Resources: make([]*mcp.Resource, 0, len(page.Items))}
	for _, project := range page.Items {
		result.Resources = append(result.Resources, &mcp.Resource{URI: "microvm://projects/" + url.PathEscape(project.ID),
			Name: project.ID, Title: project.Name, MIMEType: "application/json"})
	}
	if page.NextCursor != nil {
		result.NextCursor = *page.NextCursor
	}
	return result, nil
}

func (s *toolsServer) readResource(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	call := actorFrom(ctx)
	raw := req.Params.URI
	uri, err := url.Parse(raw)
	if err != nil || uri.Scheme != "microvm" || uri.User != nil || uri.RawQuery != "" || uri.Fragment != "" || uri.ForceQuery {
		return nil, s.lookupError(ctx, "resources/read", platform.NotFound())
	}
	parts := strings.Split(strings.TrimPrefix(uri.Path, "/"), "/")
	var value any
	switch {
	case uri.Host == "projects" && len(parts) == 1:
		value, err = s.service.GetProject(ctx, call.Actor, parts[0])
	case uri.Host == "projects" && len(parts) == 3 && parts[1] == "revisions":
		value, err = s.service.GetRevision(ctx, call.Actor, parts[0], parts[2])
	case uri.Host == "workspaces" && len(parts) == 1:
		value, err = s.service.GetWorkspace(ctx, call.Actor, parts[0])
	case uri.Host == "workspaces" && len(parts) == 3 && parts[1] == "exports":
		return s.readWorkspaceExport(ctx, call, raw, parts[0], parts[2])
	case uri.Host == "sandbox" && len(parts) == 3 && parts[1] == "exports":
		data, err := s.service.OpenSandboxFile(ctx, platform.Command{Actor: call.Actor, RequestID: call.requestID}, parts[0], parts[2], maxMessageBytes/2)
		if err != nil {
			var domain *platform.Error
			if errors.As(err, &domain) && domain.Code == "UNSUPPORTED_CAPABILITY" {
				return nil, &jsonrpc.Error{Code: -32003, Message: domain.Message}
			}
			return nil, s.lookupError(ctx, "resources/read", err)
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: raw, MIMEType: "application/octet-stream", Blob: data}}}, nil
	case uri.Host == "sessions" && len(parts) == 1:
		value, err = s.service.GetSession(ctx, call.Actor, parts[0])
	case uri.Host == "images" && len(parts) == 3 && parts[1] == "revisions":
		value, err = s.service.EnvironmentResource(ctx, call.Actor, "image", parts[0], parts[2])
	case uri.Host == "environment-profiles" && len(parts) == 3 && parts[1] == "revisions":
		value, err = s.service.EnvironmentResource(ctx, call.Actor, "profile", parts[0], parts[2])
	case uri.Host == "environment-plans" && len(parts) == 1:
		value, err = s.service.EnvironmentResource(ctx, call.Actor, "plan", parts[0], "")
	case uri.Host == "runtime-providers" && len(parts) == 1:
		value, err = s.service.EnvironmentResource(ctx, call.Actor, "runtime", parts[0], "")
	case uri.Host == "browser-providers" && len(parts) == 1:
		value, err = s.service.ReadBrowserProvider(ctx, call.Actor, parts[0])
	case uri.Host == "projects" && len(parts) == 2 && parts[1] == "environment-history":
		value, err = s.service.EnvironmentResource(ctx, call.Actor, "history", parts[0], "")
	case uri.Host == "test-targets" && len(parts) == 1:
		value, err = s.service.TestResource(ctx, call.Actor, "target", parts[0], "")
	case uri.Host == "test-plans" && len(parts) == 3 && parts[1] == "revisions":
		value, err = s.service.TestResource(ctx, call.Actor, "plan", parts[0], parts[2])
	case uri.Host == "test-runs" && len(parts) == 1:
		value, err = s.service.TestResource(ctx, call.Actor, "run", parts[0], "")
	case uri.Host == "test-runs" && len(parts) == 2 && parts[1] == "preview":
		value, err = s.service.ReadTestRunPreview(ctx, call.Actor, parts[0])
	case uri.Host == "test-runs" && len(parts) == 2 && parts[1] == "artifacts":
		value, err = s.service.TestResource(ctx, call.Actor, "artifacts", parts[0], "")
	case uri.Host == "test-runs" && len(parts) == 3 && parts[1] == "artifacts":
		media, body, err := s.service.ReadTestArtifact(ctx, call.Actor, parts[0], parts[2])
		if err != nil {
			return nil, s.lookupError(ctx, "resources/read", err)
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: raw, MIMEType: media, Blob: body}}}, nil
	case uri.Host == "operations" && len(parts) == 1:
		value, err = s.service.GetOperation(ctx, call.Actor, parts[0])
	case uri.Host == "sandbox" && len(parts) == 1:
		value, err = s.service.GetSandbox(ctx, call.Actor, parts[0])
	default:
		err = platform.NotFound()
	}
	if err != nil {
		return nil, s.lookupError(ctx, "resources/read", err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, s.lookupError(ctx, "resources/read", err)
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: raw, MIMEType: "application/json", Text: string(encoded)}}}, nil
}

func (s *toolsServer) reviewWorkspace(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	call := actorFrom(ctx)
	id := req.Params.Arguments["workspace_id"]
	if !platform.ValidID(id) || len(req.Params.Arguments) != 1 {
		return nil, s.lookupError(ctx, "prompts/get", platform.Invalid("Specify one workspace ID."))
	}
	w, err := s.service.GetWorkspace(ctx, call.Actor, id)
	if err != nil {
		return nil, s.lookupError(ctx, "prompts/get", err)
	}
	return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{
		Text: "Review workspace " + w.ID + " against its recorded base revision " + w.BaseRevisionID +
			". Read workspace_status and workspace_diff. Cite the revision and the changed or deleted paths in the review.",
	}}}}, nil
}

func (s *toolsServer) lookupError(ctx context.Context, action string, err error) error {
	var domain *platform.Error
	if errors.As(err, &domain) {
		if domain.Status == 403 || domain.Status == 404 {
			call := actorFrom(ctx)
			s.service.LoseAuthorization(ctx, call.Actor, call.requestID, action)
			return &jsonrpc.Error{Code: -32002, Message: "The resource is unavailable"}
		}
		if domain.Status == 400 {
			return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: domain.Message}
		}
	}
	return &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "The application could not complete the request"}
}

func (s *toolsServer) readWorkspaceExport(ctx context.Context, call caller, uri, workspaceID, artifactID string) (*mcp.ReadResourceResult, error) {
	const resourceBudget = maxMessageBytes / 2
	input, archive, err := s.service.OpenWorkspaceExport(ctx, call.Actor, workspaceID, artifactID, resourceBudget)
	if err != nil {
		var domain *platform.Error
		if errors.As(err, &domain) && domain.Code == "UNSUPPORTED_CAPABILITY" {
			return nil, &jsonrpc.Error{Code: -32003, Message: domain.Message}
		}
		return nil, s.lookupError(ctx, "resources/read", err)
	}
	defer archive.Close()
	body, err := io.ReadAll(io.LimitReader(archive, resourceBudget+1))
	if err != nil || int64(len(body)) != archive.Size {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "The workspace export could not be read."}
	}
	media, _ := input.DownloadType()
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, MIMEType: media, Blob: body}}}, nil
}
