package platform

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Reauthorize references before looking up the idempotency receipt. A replay
// returns the accepted operation, never a new placement or a renewed lifetime.
func authorizeSandboxSelection(ctx context.Context, tx pgx.Tx, a Actor, in CreateSandbox) error {
	if in.Context != nil && !in.Context.valid() {
		return Invalid("The task scope is invalid.")
	}
	plan := in.PlanID
	if in.Request != nil {
		if !validWorkspaceEnvironmentRequest(*in.Request) || in.TemplateID != "" || plan != "" {
			return Invalid("Select one environment, template, or plan.")
		}
		plan = in.Request.PlanID
	}
	if plan != "" {
		fixed, err := readEnvironmentPlan(ctx, tx, a, plan)
		if err != nil {
			return err
		}
		if fixed.ProjectID != in.ProjectID {
			return NotFound()
		}
		if in.Context != nil && *in.Context != fixed.Context {
			return conflicts("PLAN_STALE", "The selected context differs from the fixed environment plan.")
		}
	}
	if len(in.WorkspaceIDs) == 1 {
		var visible bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workspaces w WHERE w.tenant_id=$1 AND w.project_id=$3 AND w.id=$4 AND `+readPrivateWorkspace+`)`,
			a.TenantID, a.UserID, in.ProjectID, in.WorkspaceIDs[0]).Scan(&visible)
		if err != nil {
			return err
		}
		if !visible {
			return NotFound()
		}
	}
	return nil
}

func (s *Service) pinSandboxSelection(ctx context.Context, tx pgx.Tx, a Actor, in *CreateSandbox) error {
	// A direct plan_id stays fixed, including its source and provider owner.
	if in.PlanID != "" {
		return nil
	}
	choice := environmentResolveInput{Project: in.ProjectID, Context: defaultEnvironmentContext(), Template: in.TemplateID,
		Request: EnvironmentRequest{Mode: "auto"}, CPUCount: in.CPUCount, MemoryMB: in.MemoryMB, BindLockedWorkspace: true}
	if in.Context != nil {
		choice.Context = *in.Context
	}
	if in.Request != nil {
		choice.Request = *in.Request
	}
	if choice.Request.Mode == "locked_plan" {
		fixed, err := readEnvironmentPlan(ctx, tx, a, choice.Request.PlanID)
		if err != nil {
			return err
		}
		choice.Context, choice.Revision = fixed.Context, fixed.RevisionID
		if len(in.WorkspaceIDs) == 0 && fixed.WorkspaceID != nil {
			in.WorkspaceIDs = []string{*fixed.WorkspaceID}
		}
	}
	if choice.Context.TargetID != "" {
		return conflicts("TEST_RUN_MANAGED", "Use an authorized TestRun for a target-bound environment.")
	}
	if len(in.WorkspaceIDs) == 1 {
		workspace, err := readWorkspace(ctx, tx, a, in.WorkspaceIDs[0], true)
		if err != nil {
			return err
		}
		if workspace.ProjectID != in.ProjectID {
			return NotFound()
		}
		choice.Revision, choice.Workspace = workspace.BaseRevisionID, &workspace
	} else if choice.Revision == "" {
		if err := tx.QueryRow(ctx, `SELECT COALESCE(current_revision_id,'') FROM projects WHERE tenant_id=$1 AND id=$2`, a.TenantID, in.ProjectID).Scan(&choice.Revision); err != nil {
			return visibleError(err)
		}
	}
	if choice.Revision == "" {
		return conflicts("REVISION_MISSING", "The project has no confirmed revision for environment resolution.")
	}
	resolved, err := s.resolveEnvironment(ctx, tx, a, choice)
	if err != nil {
		return err
	}
	if resolved.Plan == nil {
		code := "NEEDS_SELECTION"
		switch resolved.Resolution.Status {
		case "needs_revalidation":
			code = "PLAN_STALE"
		case "blocked":
			code = "ENVIRONMENT_BLOCKED"
		case "incompatible":
			code = "ENVIRONMENT_INCOMPATIBLE"
		}
		reason := "Resolve a compatible environment or choose a fixed template."
		if len(resolved.Resolution.Reasons) > 0 {
			reason = resolved.Resolution.Reasons[0]
		}
		return conflicts(code, reason)
	}
	in.PlanID = resolved.Plan.ID
	return nil
}
