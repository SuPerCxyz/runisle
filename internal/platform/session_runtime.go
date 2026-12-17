package platform

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

type sessionSandboxStart struct {
	ID                      string
	OperationID             string
	PlanID                  string
	HardExpires             time.Time
	MaxRuntime, IdleTimeout *int64
	IdleAction              *string
	DeleteAt                *time.Time
	WarningBefore           int
}

const sessionSandboxDeadline = `least(b.hard_expires_at,b.delete_at,b.runtime_limit_at,b.provider_end_at)`

func activeSessionSandbox(ctx context.Context, tx pgx.Tx, actor Actor, session string, workspace workspaceRecord) (*sessionSandboxStart, error) {
	if valueOrEmpty(workspace.WriterID) != actor.UserID {
		return nil, nil
	}
	var start sessionSandboxStart
	err := tx.QueryRow(ctx, `SELECT b.id,b.session_open_operation_id,b.environment_plan_id,b.hard_expires_at,
			b.max_runtime_seconds,b.idle_timeout_seconds,b.idle_action,b.delete_at,b.warning_before_seconds
		FROM runtime_sandboxes b JOIN operations o ON (o.tenant_id,o.id)=(b.tenant_id,b.session_open_operation_id)
		WHERE b.tenant_id=$1 AND b.session_id=$2 AND b.workspace_id=$3 AND b.workspace_lease_id=$4
		AND b.workspace_lease_epoch=$5 AND b.workspace_generation=$6
		AND `+sessionSandboxDeadline+`>clock_timestamp() AND b.desired_state='RUNNING'
		AND (o.status IN ('pending','running') OR (o.status='succeeded' AND b.state='RUNNING'))`,
		actor.TenantID, session, workspace.ID, workspace.WriterLease, workspace.WriterEpoch, workspace.CurrentGeneration).
		Scan(&start.ID, &start.OperationID, &start.PlanID, &start.HardExpires,
			&start.MaxRuntime, &start.IdleTimeout, &start.IdleAction, &start.DeleteAt, &start.WarningBefore)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &start, err
}

func (s *Service) startSessionWorkspace(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, session Session, workspace Workspace,
	active *sessionSandboxStart, input SessionOpen, out *SessionOpening) error {
	intent := defaultEnvironmentContext()
	contextInput := session.EnvironmentContext
	if len(input.EnvironmentContext) > 0 {
		contextInput = input.EnvironmentContext
	}
	if len(contextInput) > 0 {
		if err := json.Unmarshal(contextInput, &intent); err != nil || !intent.valid() {
			return Invalid("The environment context is invalid.")
		}
	}
	var err error
	out.EnvironmentContext, err = json.Marshal(intent)
	if err != nil {
		return err
	}
	var request EnvironmentRequest
	requestJSON := input.EnvironmentRequest
	if active == nil && input.Mode == "continue_workspace" && len(input.EnvironmentContext) == 0 && len(requestJSON) == 0 && input.TemplateID == "" {
		requestJSON = session.environmentRequest
	}
	if len(requestJSON) > 0 && json.Unmarshal(requestJSON, &request) != nil {
		return Invalid("The environment request is invalid.")
	}
	launch := CreateSandbox{ProjectID: workspace.ProjectID, WorkspaceIDs: []string{workspace.ID},
		CPUCount: input.RequestedVCPU, MemoryMB: input.RequestedMemoryMB, TemplateID: input.TemplateID}
	var policy map[string]any
	if len(input.LifecyclePolicy) > 0 {
		if err := json.Unmarshal(input.LifecyclePolicy, &policy); err != nil {
			return Invalid("Invalid session lifecycle policy.")
		}
		if err := decodeSandboxSchedule(policy, &launch); err != nil {
			return err
		}
	}
	w, err := readWorkspace(ctx, tx, actor, workspace.ID, false)
	if err != nil {
		return err
	}
	var target *testTarget
	if input.Mode == "continue_workspace" && len(input.EnvironmentContext) == 0 && len(requestJSON) == 0 &&
		input.TemplateID == "" && w.PreparedPlanID != nil {
		pinned, err := readEnvironmentPlan(ctx, tx, actor, *w.PreparedPlanID)
		if err != nil {
			return err
		}
		intent, request = pinned.Context, EnvironmentRequest{Mode: "locked_plan", PlanID: pinned.ID}
		out.EnvironmentContext, err = json.Marshal(intent)
		if err != nil {
			return err
		}
		if intent.TargetID != "" {
			if pinned.Constraints.TargetSession != session.ID {
				out.setEnvironment(environmentUnresolved("blocked", "provide_source", "Start target-bound test plans through their authorized TestRun."))
				return nil
			}
			selected, err := readTestTarget(ctx, tx, actor.TenantID, workspace.ProjectID, intent.TargetID)
			if err != nil {
				return err
			}
			target = &selected
			if _, err := s.validateExecutablePlan(ctx, tx, actor, pinned, true); err != nil {
				var problem *Error
				if errors.As(err, &problem) && problem.Code == "PLAN_STALE" {
					out.setEnvironment(environmentUnresolved("needs_revalidation", "revalidate", problem.Message))
					return nil
				}
				return err
			}
		}
	}
	targetSessionID := ""
	if intent.TargetID != "" {
		if input.Mode != "new_from_saved_revision" && input.Mode != "continue_workspace" || valueOrEmpty(w.PrivateOwner) != actor.UserID || input.TemplateID != "" {
			out.setEnvironment(environmentUnresolved("blocked", "provide_source", "Open a private workspace from an approved saved revision for the target."))
			return nil
		}
		target, err = sessionTarget(ctx, tx, actor, workspace.ProjectID, intent)
		if err != nil {
			return err
		}
		if target == nil {
			out.setEnvironment(environmentUnresolved("blocked", "provide_source", "An authorized TestTarget is required."))
			return nil
		}
		if input.Mode == "continue_workspace" {
			var previous bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM session_environment_plans ep
                JOIN resolved_environment_plans p ON (ep.tenant_id,ep.project_id,ep.plan_id)=(p.tenant_id,p.project_id,p.id)
                WHERE ep.tenant_id=$1 AND ep.project_id=$2 AND ep.session_id=$3 AND p.workspace_id=$4 AND p.constraints->>'TargetSession'=$3
                AND p.result->'environment_context'=$5::jsonb)`, actor.TenantID, workspace.ProjectID, session.ID, workspace.ID, intent).Scan(&previous); err != nil {
				return err
			}
			if !previous {
				out.setEnvironment(environmentUnresolved("blocked", "provide_source", "Continue a target workspace within its original session."))
				return nil
			}
		}
		targetSessionID = session.ID
	}
	if active != nil {
		return s.reuseSessionSandbox(ctx, tx, actor, *active, intent, request, launch, policy, out)
	}
	resolved, err := s.resolveEnvironment(ctx, tx, actor, environmentResolveInput{Project: workspace.ProjectID, Revision: workspace.BaseRevisionID,
		Context: intent, Request: request, Template: input.TemplateID, Workspace: &w, Target: target, CPUCount: launch.CPUCount, MemoryMB: launch.MemoryMB,
		BindLockedWorkspace: true, TargetSession: targetSessionID})
	if err != nil {
		return err
	}
	out.setEnvironment(resolved)
	if resolved.Plan == nil {
		return nil
	}
	plan := resolved.Plan
	if err := bindSessionEnvironmentPlan(ctx, tx, actor, session.ID, workspace.ProjectID, plan.ID); err != nil {
		return err
	}
	config := s.configuredRuntime(actor.TenantID, plan.RuntimeInstanceID, plan.TemplateRevisionID)
	var importer runtime.WorkspaceImporter
	if config != nil {
		importer, _ = config.Provider.(runtime.WorkspaceImporter)
	}
	if importer == nil || !runtime.GuestWorkspaceAvailable(config.Provider) {
		out.Stage, out.RequiredAction = "needs_revalidation", "configure_provider"
		out.EnvironmentResolution.Reasons = append(out.EnvironmentResolution.Reasons, "The selected runtime cannot materialize a workspace checkpoint.")
		return nil
	}
	launch.PlanID = plan.ID
	op, err := s.createSandbox(ctx, tx, actor, cmd, launch, session.ID)
	if err != nil {
		return err
	}
	out.Stage, out.RequiredAction = "starting_sandbox", "none"
	out.SandboxID, out.OperationID = op.ResourceID, &op.ID
	return nil
}

func bindSessionEnvironmentPlan(ctx context.Context, tx pgx.Tx, actor Actor, session, project, plan string) error {
	_, err := tx.Exec(ctx, `INSERT INTO session_environment_plans(tenant_id,session_id,project_id,plan_id)
		VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, actor.TenantID, session, project, plan)
	return err
}

func (o *SessionOpening) setEnvironment(resolved EnvironmentResolutionResult) {
	o.EnvironmentResolution = &resolved.Resolution
	o.Stage, o.RequiredAction = "needs_environment_selection", "select_environment"
	if resolved.Resolution.Action == "configure_provider" {
		o.RequiredAction = "configure_provider"
	}
	if resolved.Resolution.Status == "needs_revalidation" {
		o.Stage, o.RequiredAction = "needs_revalidation", "revalidate_environment"
	}
	if plan := resolved.Plan; plan != nil {
		o.PlanID, o.TemplateRevisionID, o.RuntimeInstanceID = &plan.ID, &plan.TemplateRevisionID, &plan.RuntimeInstanceID
	}
}

func (s *Service) reuseSessionSandbox(ctx context.Context, tx pgx.Tx, actor Actor, active sessionSandboxStart, intent EnvironmentContext,
	request EnvironmentRequest, launch CreateSandbox, policy map[string]any, out *SessionOpening) error {
	plan, err := readEnvironmentPlan(ctx, tx, actor, active.PlanID)
	if err != nil {
		return err
	}
	resources := plan.Constraints.Resources
	if plan.Context != intent || launch.TemplateID != "" && launch.TemplateID != plan.TemplateRevisionID ||
		request.Mode == "profile" && (request.ProfileID != valueOrEmpty(plan.ProfileID) ||
			request.ProfileRevisionID != "" && request.ProfileRevisionID != valueOrEmpty(plan.ProfileRevisionID)) ||
		request.Mode == "locked_plan" && request.PlanID != plan.ID && request.PlanID != plan.Constraints.SourcePlanID ||
		request.Mode == "auto" && (plan.Origin == "legacy_template_override" || plan.Origin == "profile") ||
		launch.CPUCount != 0 && launch.CPUCount != resources["vcpu"] ||
		launch.MemoryMB != 0 && launch.MemoryMB != resources["memory_mb"] ||
		!active.matchesPolicy(launch, policy) {
		return conflicts("WORKSPACE_BUSY", "The current workspace writer uses a different environment or lifecycle configuration.")
	}
	if _, err := s.validateExecutablePlan(ctx, tx, actor, plan, true); err != nil {
		var domain *Error
		if !errors.As(err, &domain) || domain.Code != "PLAN_STALE" {
			return err
		}
		out.setEnvironment(environmentUnresolved("needs_revalidation", "revalidate", domain.Message))
		return nil
	}
	out.setEnvironment(resolvedEnvironmentResult(plan.ResolvedEnvironmentPlan, "Reused the current workspace runtime."))
	out.Stage, out.RequiredAction = "starting_sandbox", "none"
	out.SandboxID, out.OperationID = &active.ID, &active.OperationID
	return nil
}

func (active sessionSandboxStart) matchesPolicy(launch CreateSandbox, requested map[string]any) bool {
	if launch.HardExpiresAt != nil && !launch.HardExpiresAt.Truncate(time.Microsecond).Equal(active.HardExpires) {
		return false
	}
	if _, set := requested["max_runtime_seconds"]; set && !sameOptional(launch.MaxRuntimeSeconds, active.MaxRuntime) {
		return false
	}
	if _, set := requested["idle_timeout_seconds"]; set && !sameOptional(launch.IdleTimeoutSeconds, active.IdleTimeout) {
		return false
	}
	if _, set := requested["idle_action"]; set && !sameOptional(launch.IdleAction, active.IdleAction) {
		return false
	}
	if _, set := requested["delete_at"]; set {
		if (launch.DeleteAt == nil) != (active.DeleteAt == nil) || launch.DeleteAt != nil && !launch.DeleteAt.Equal(*active.DeleteAt) {
			return false
		}
	}
	if _, set := requested["warning_before_seconds"]; set && launch.WarningBeforeSeconds != active.WarningBefore {
		return false
	}
	return true
}

func (s *Service) readSessionLaunch(ctx context.Context, actor Actor, out SessionOpening) (SessionOpening, error) {
	var opStatus, errorCode, probeID string
	var desiredRunning, running, currentGeneration bool
	var currentPlan ResolvedEnvironmentPlan
	err := s.pool.QueryRow(ctx, `SELECT o.status,COALESCE(o.error_code,''),e.probe_id,e.result,
		COALESCE(e.result->>'workspace_generation'=w.generation::text,false),
		b.desired_state='RUNNING' AND `+sessionSandboxDeadline+`>clock_timestamp(),`+sandboxVisibleState+`='RUNNING',
		b.guest_agent_ready,b.build_verified,b.environment_tools_ready,`+sandboxWorkspaceReady+`
		FROM business_sessions s JOIN runtime_sandboxes b ON (b.tenant_id,b.session_id)=(s.tenant_id,s.id)
		JOIN operations o ON (o.tenant_id,o.id)=(b.tenant_id,b.session_open_operation_id)
		JOIN projects p ON (p.tenant_id,p.id)=(b.tenant_id,b.project_id)
		JOIN workspaces w ON (w.tenant_id,w.id)=(b.tenant_id,b.workspace_id)
		JOIN resolved_environment_plans e ON (e.tenant_id,e.id)=(b.tenant_id,b.environment_plan_id)
		WHERE `+sessionOwner+` AND s.id=$4 AND b.id=$5 AND o.id=$6 AND p.state<>'deleted'
		AND `+readProjectPermission+` AND `+readPrivateWorkspace,
		actor.TenantID, actor.UserID, actor.Role, out.ID, *out.SandboxID, *out.OperationID).
		Scan(&opStatus, &errorCode, &probeID, &currentPlan, &currentGeneration, &desiredRunning, &running,
			&out.GuestAgentReady, &out.ImageReady, &out.ToolsReady, &out.WorkspaceReady)
	if err != nil {
		return SessionOpening{}, visibleError(err)
	}
	if currentPlan.Context.TargetID != "" && desiredRunning {
		out, err = s.checkTargetReplay(ctx, actor, out, currentPlan.ID)
		if err != nil || out.SandboxID == nil {
			return out, err
		}
	}
	if !desiredRunning || !running {
		out.GuestAgentReady, out.ImageReady, out.ToolsReady, out.WorkspaceReady = false, false, false, false
	}
	if opStatus != "succeeded" {
		out.WorkspaceReady = false
	}
	switch {
	case desiredRunning && (opStatus == "pending" || opStatus == "running"):
		out.Stage = "starting_sandbox"
	case opStatus == "succeeded" && desiredRunning && running && !currentGeneration:
		out.setEnvironment(environmentUnresolved("needs_revalidation", "revalidate", "The saved workspace generation requires environment revalidation."))
	case opStatus == "succeeded" && out.GuestAgentReady && out.ImageReady && out.ToolsReady && out.WorkspaceReady:
		if valueOrEmpty(out.PlanID) != currentPlan.ID {
			out.setEnvironment(resolvedEnvironmentResult(currentPlan, "Continued the same runtime after a verified workspace save."))
		}
		out.Stage = "ready"
		out.VerificationArtifacts = []string{probeID}
	case errorCode == "PLAN_STALE":
		out.setEnvironment(environmentUnresolved("needs_revalidation", "revalidate", "The fixed environment plan became stale before launch."))
	default:
		out.Stage = "failed"
	}
	return out, nil
}

// Validate access without disclosing whether another user's plan exists.
// The regular path checks project write access again under its publication lock.
func blockedSessionPlan(ctx context.Context, tx pgx.Tx, actor Actor, input SessionOpen, id string) (bool, error) {
	plan, err := readEnvironmentPlan(ctx, tx, actor, id)
	if err == nil {
		if wanted := input.Hints.ExplicitProjectID; wanted != "" && wanted != plan.ProjectID {
			return true, nil
		}
		err = authorizeProject(ctx, tx, actor, plan.ProjectID, "")
	}
	var problem *Error
	if errors.As(err, &problem) && (problem.Code == "NOT_FOUND" || problem.Code == "FORBIDDEN") {
		return true, nil
	}
	return false, err
}

func unavailableSessionPlan(id string) SessionOpening {
	out := SessionOpening{ID: id, WorkspaceIDs: []string{}, Resolution: &ProjectResolution{ID: "resolve-" + id, Status: "not_found", Candidates: []ProjectCandidate{}, RequiredAction: "provide_more_context"}}
	out.setEnvironment(environmentUnresolved("blocked", "provide_source", "The requested plan is unavailable. Choose an authorized project and plan."))
	return out
}
