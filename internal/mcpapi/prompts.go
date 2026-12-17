package mcpapi

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"runisle/internal/platform"
)

type workflowPrompt struct {
	name         string
	argument     string
	description  string
	instructions string
}

func (s *toolsServer) addWorkflowPrompts(server *mcp.Server) {
	for _, prompt := range []workflowPrompt{
		{"coding_task", "project_id", "Develop a change in an isolated project workspace.",
			"Resolve the task environment. Use agent_task_create with an immutable base revision and its own workspace. Verify the change in the Guest and retain the operation and test evidence."},
		{"debug_task", "sandbox_id", "Investigate a problem in the selected Guest.",
			"Use sandbox_get to verify Guest readiness and identify its workspace. Reproduce the application error with bounded Guest execution. Use the registered debug tools when the runtime provides them. Record the exit status and workspace version."},
		{"python_analysis", "project_id", "Analyze project data with a pinned Python environment.",
			"Resolve a plan with the required Python version and approved input revision. Verify the interpreter in the Guest before running the analysis. Record source revisions and result files."},
		{"go_test_and_fix", "project_id", "Run Go tests in a pinned project environment.",
			"Use the project's resolved Go plan and isolated workspace. Reproduce the relevant test failure, make the scoped change and rerun the affected tests. Report the test exit status and workspace diff."},
		{"sandbox_cleanup", "sandbox_id", "Review a sandbox before releasing compute.",
			"Read the sandbox state and its workspace checkpoint status. Verify that the recorded checkpoint meets the requested durability. Use an authorized lifecycle action and check the final provider observation."},
		{"continue_project", "project_id", "Continue a saved project with its recorded workspace.",
			"Use session_open with the explicit project and the appropriate resume mode. Follow authorization or synchronization requests and wait for confirmed Guest and workspace readiness before executing commands."},
		{"parallel_agent_task", "project_id", "Coordinate independent tasks from a shared immutable revision.",
			"Create each task against the chosen revision with an independent writable workspace. Compare the resulting checkpoints using workspace_merge_plan and inspect conflicts before an authorized merge."},
		{"resolve_task_environment", "project_id", "Resolve the project's environment for the current task.",
			"Use environment_analyze and environment_resolve with the task kind, scope, role and target. Check the selected image's verified capabilities and the fixed plan. Resolve any ambiguity or revalidation request before starting compute."},
		{"run_project_test_matrix", "test_plan_id", "Preview an authorized test plan and inspect actual results.",
			"Read the plan revision and generate test_matrix_preview. Verify the required cells, fixed inputs and supported capabilities. Submit test_run_start with the preview digest and check the run status, coverage and authorized artifacts."},
	} {
		server.AddPrompt(&mcp.Prompt{Name: prompt.name, Description: prompt.description,
			Arguments: []*mcp.PromptArgument{{Name: prompt.argument, Required: true}}},
			func(ctx context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
				return s.readWorkflowPrompt(ctx, req, prompt)
			})
	}
}

func (s *toolsServer) readWorkflowPrompt(ctx context.Context, req *mcp.GetPromptRequest, prompt workflowPrompt) (*mcp.GetPromptResult, error) {
	actor := actorFrom(ctx).Actor
	id := req.Params.Arguments[prompt.argument]
	if !platform.ValidID(id) || len(req.Params.Arguments) != 1 {
		return nil, s.lookupError(ctx, "prompts/get", platform.Invalid("Specify one "+prompt.argument+"."))
	}
	var err error
	switch prompt.argument {
	case "project_id":
		_, err = s.service.GetProject(ctx, actor, id)
	case "sandbox_id":
		_, err = s.service.GetSandbox(ctx, actor, id)
	case "test_plan_id":
		_, err = s.service.TestResource(ctx, actor, "plan", id, "")
	default:
		err = platform.NotFound()
	}
	if err != nil {
		return nil, s.lookupError(ctx, "prompts/get", err)
	}
	return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{
		Text: prompt.argument + " = " + id + "\n\n" + prompt.instructions,
	}}}}, nil
}
