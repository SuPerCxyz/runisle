package platform

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

type taskPrepare struct {
	project, session, revision, workspace, goal string
	parallelism                                 int
	version                                     *int
	intent                                      EnvironmentContext
	request                                     EnvironmentRequest
}

func decodeTaskPrepare(a environmentArgs) (taskPrepare, error) {
	t := taskPrepare{project: a.text("project_id"), session: a.text("session_id"), revision: a.text("base_revision"),
		workspace: a.text("workspace_id"), goal: strings.TrimSpace(a.text("goal")),
		parallelism: a.num("max_parallel_agents", 1), version: a.int("expected_version"), intent: defaultEnvironmentContext()}
	if !ValidID(t.project) || !ValidID(t.session) || !validName(t.goal, 16384) || t.parallelism < 1 || t.parallelism > 32 ||
		(t.workspace != "" && !ValidID(t.workspace)) || (t.revision != "" && !ValidID(t.revision)) {
		return t, Invalid("A session, project, goal and bounded parallelism are required.")
	}
	var err error
	if a.raw("environment_context") != nil {
		t.intent, err = environmentDecode[EnvironmentContext](a, "environment_context")
		if err != nil || !t.intent.valid() {
			return t, Invalid("Invalid task environment context.")
		}
	}
	t.request, err = environmentDecode[EnvironmentRequest](a, "environment_request")
	if err != nil {
		return t, err
	}
	if plan := a.text("plan_id"); plan != "" {
		if t.request.Mode != "" || !ValidID(plan) {
			return t, Invalid("Use either a fixed plan or an environment request.")
		}
		t.request = EnvironmentRequest{Mode: "locked_plan", PlanID: plan}
	}
	return t, nil
}

func (s *Service) createAgentTask(ctx context.Context, cmd Command, fields environmentArgs) (AgentTask, error) {
	input, err := decodeTaskPrepare(fields)
	if err != nil {
		return AgentTask{}, err
	}
	return mutate(ctx, s, cmd, "agent_task.create", fields.businessFields(), func(tx pgx.Tx, actor Actor) error {
		session, err := readSession(ctx, tx, actor, input.session, true)
		if err != nil {
			return err
		}
		if session.State != "active" || !slices.Contains(session.ProjectIDs, input.project) {
			return conflicts("BINDING_CONFLICT", "An active session must be bound to the task project.")
		}
		return authorizeProjectWrite(ctx, tx, actor, input.project)
	}, func(tx pgx.Tx, actor Actor) (AgentTask, error) {
		snapshot, err := s.agentTaskBaseline(ctx, tx, actor, input)
		if err != nil {
			return AgentTask{}, err
		}
		task := agentTask{AgentTask: AgentTask{ID: NewID("task"), SessionID: input.session, ProjectID: input.project},
			BaseRevision: snapshot.BaseRevisionID, Goal: input.goal, Context: input.intent, Request: input.request}
		if task.Request.Mode == "locked_plan" && fields.raw("environment_context") == nil {
			source, err := readEnvironmentPlan(ctx, tx, actor, task.Request.PlanID)
			if err != nil {
				return AgentTask{}, err
			}
			task.Context = source.Context
		}
		if _, err := tx.Exec(ctx, `INSERT INTO agent_tasks(tenant_id,project_id,id,owner_id,session_id,base_revision_id,goal,parallelism,
			environment_context,environment_request,state) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,'pending')`,
			actor.TenantID, input.project, task.ID, actor.UserID, task.SessionID, task.BaseRevision, task.Goal, input.parallelism, task.Context, task.Request); err != nil {
			return AgentTask{}, err
		}
		for position := 1; position <= input.parallelism; position++ {
			if _, err := s.prepareAgentRun(ctx, tx, actor, task, snapshot, position, 1); err != nil {
				return AgentTask{}, err
			}
		}
		if err := refreshAgentTaskState(ctx, tx, actor.TenantID, task.ID, false); err != nil {
			return AgentTask{}, err
		}
		result, err := readAgentTask(ctx, tx, actor, task.ID, false)
		if err != nil {
			return AgentTask{}, err
		}
		return result.AgentTask, record(ctx, tx, cmd, &input.project, nil, "agent_task.create", task.ID, result.State)
	})
}

func (s *Service) agentTaskBaseline(ctx context.Context, tx pgx.Tx, actor Actor, input taskPrepare) (workspaceRecord, error) {
	var state string
	var latest *string
	var version int
	if err := tx.QueryRow(ctx, `SELECT state,version,current_revision_id FROM projects WHERE tenant_id=$1 AND id=$2`,
		actor.TenantID, input.project).Scan(&state, &version, &latest); err != nil {
		return workspaceRecord{}, err
	}
	if state != "active" {
		return workspaceRecord{}, conflicts("INVALID_STATE", "Only an active project can prepare a task.")
	}
	if input.version != nil && *input.version != version {
		return workspaceRecord{}, StaleVersion()
	}
	if input.workspace != "" {
		w, err := readWorkspace(ctx, tx, actor, input.workspace, true)
		if err != nil {
			return workspaceRecord{}, err
		}
		if w.ProjectID != input.project {
			return workspaceRecord{}, NotFound()
		}
		if input.revision != "" && input.revision != w.BaseRevisionID {
			return workspaceRecord{}, conflicts("SYNC_CONFLICT", "The workspace uses a different fixed project revision.")
		}
		if w.WriterID != nil {
			return workspaceRecord{}, conflicts("WORKSPACE_BUSY", "Release the source writer before preparing task workspaces.")
		}
		return w, s.verifyManifest(ctx, tx, actor.TenantID, input.project, w.Files)
	}
	if input.revision == "" {
		input.revision = valueOrEmpty(latest)
	}
	if input.revision == "" {
		return workspaceRecord{}, conflicts("NEEDS_SYNC", "Publish a fixed project revision first.")
	}
	base, err := readRevision(ctx, tx, actor.TenantID, input.project, input.revision)
	if err != nil {
		return workspaceRecord{}, err
	}
	files, err := projectFiles(ctx, tx, actor.TenantID, base)
	if err != nil {
		return workspaceRecord{}, err
	}
	if err := s.verifyManifest(ctx, tx, actor.TenantID, input.project, files); err != nil {
		return workspaceRecord{}, err
	}
	digest, err := contentDigest(files)
	return workspaceRecord{Workspace: Workspace{ProjectID: input.project, BaseRevisionID: base.ID},
		Files: files, FileDigest: digest, BaseDigest: digest}, err
}

func (s *Service) prepareAgentRun(ctx context.Context, tx pgx.Tx, actor Actor, task agentTask, snapshot workspaceRecord, position, attempt int) (agentRun, error) {
	name := fmt.Sprintf("Agent task %s / %d.%d", task.ID, position, attempt)
	workspace, err := insertOwnedWorkspace(ctx, tx, actor, task.ProjectID, task.BaseRevision, name, snapshot.Files, snapshot.FileDigest,
		snapshot.BaseDigest, &actor.UserID)
	if err != nil {
		return agentRun{}, err
	}
	if err := assignRestoredGit(ctx, tx, actor, &workspace, snapshot.Git); err != nil {
		return agentRun{}, err
	}
	saved, err := saveCheckpoint(ctx, tx, actor, workspace, nil)
	if err != nil {
		return agentRun{}, err
	}
	resolved, err := s.resolveAgentRunEnvironment(ctx, tx, actor, task, workspace)
	if err != nil {
		return agentRun{}, err
	}
	state, reason := "pending", ""
	var plan *string
	if resolved.Plan == nil {
		state = "blocked"
		if len(resolved.Resolution.Reasons) > 0 {
			reason = resolved.Resolution.Reasons[0]
		}
	} else {
		plan = &resolved.Plan.ID
	}
	run := agentRun{AgentRun: AgentRun{ID: NewID("agent-run"), TaskID: task.ID, WorkspaceID: workspace.ID, State: state,
		OperationIDs: []string{}, Checkpoint: &saved.ID, Summary: reason}, Project: task.ProjectID,
		PlanID: plan, Position: position, Attempt: attempt}
	if _, err := tx.Exec(ctx, `INSERT INTO agent_runs(tenant_id,project_id,task_id,id,position,attempt,workspace_id,plan_id,state,result_summary)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, actor.TenantID, task.ProjectID, task.ID, run.ID, position, attempt, workspace.ID, plan, state, reason); err != nil {
		return agentRun{}, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO session_workspaces(tenant_id,session_id,project_id,workspace_id) VALUES($1,$2,$3,$4)`,
		actor.TenantID, task.SessionID, task.ProjectID, workspace.ID)
	return run, err
}

func (s *Service) resolveAgentRunEnvironment(ctx context.Context, tx pgx.Tx, actor Actor, task agentTask, ws workspaceRecord) (EnvironmentResolutionResult, error) {
	if task.Request.Mode != "locked_plan" {
		return s.resolveEnvironment(ctx, tx, actor, environmentResolveInput{Project: task.ProjectID, Revision: task.BaseRevision,
			Context: task.Context, Request: task.Request, Workspace: &ws})
	}
	record, err := readEnvironmentPlan(ctx, tx, actor, task.Request.PlanID)
	if err != nil {
		return EnvironmentResolutionResult{}, err
	}
	if record.ProjectID != task.ProjectID || record.RevisionID != task.BaseRevision || record.Context != task.Context {
		return EnvironmentResolutionResult{}, conflicts("PLAN_STALE", "The selected environment plan does not match the task baseline.")
	}
	if _, err := s.validateExecutablePlan(ctx, tx, actor, record, true); err != nil {
		return EnvironmentResolutionResult{}, err
	}
	analysis, err := s.computeEnvironmentAnalysis(ctx, tx, actor, task.ProjectID, task.BaseRevision, record.Context, &ws)
	if err != nil {
		return EnvironmentResolutionResult{}, err
	}
	if analysis.Fingerprint != record.DependencyFingerprint {
		return EnvironmentResolutionResult{}, conflicts("PLAN_STALE", "The cloned workspace has a different dependency fingerprint.")
	}
	return deriveLockedEnvironmentPlan(ctx, tx, actor, record, &ws, "Cloned the fixed plan for the isolated run.")
}

func refreshAgentTaskState(ctx context.Context, tx pgx.Tx, tenant, task string, advance bool) error {
	_, err := tx.Exec(ctx, `UPDATE agent_tasks t SET state=(SELECT CASE
		WHEN bool_or(r.state='running') THEN 'running'
		WHEN bool_or(r.state='pending') THEN 'pending'
		WHEN bool_or(r.state='blocked') THEN 'blocked'
		WHEN bool_or(r.state='failed') THEN 'failed'
		WHEN bool_and(r.state='cancelled') THEN 'cancelled'
		WHEN bool_or(r.state='cancelled') THEN 'failed'
		ELSE 'succeeded' END
		FROM agent_runs r WHERE r.tenant_id=t.tenant_id AND r.task_id=t.id AND `+latestAgentRun+`),
		version=version+CASE WHEN $3 THEN 1 ELSE 0 END
		WHERE t.tenant_id=$1 AND t.id=$2 AND t.state<>'cancel_requested'`, tenant, task, advance)
	return err
}

func taskWorkspaceWritable(ctx context.Context, query queryRow, tenant, workspace string) error {
	var allowed bool
	err := query.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM agent_runs r JOIN agent_tasks t
		ON (r.tenant_id,r.task_id)=(t.tenant_id,t.id) WHERE r.tenant_id=$1 AND r.workspace_id=$2
		AND (r.state IN ('succeeded','failed','cancelled','cancel_requested') OR t.state IN ('cancel_requested','cancelled')))`,
		tenant, workspace).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return conflicts("INVALID_STATE", "This AgentRun is no longer accepting execution or workspace writes.")
	}
	return nil
}

func startTaskWorkspace(ctx context.Context, tx pgx.Tx, tenant, workspace, plan string, managedTest bool) error {
	var configured *string
	var task string
	err := tx.QueryRow(ctx, `SELECT plan_id,task_id FROM agent_runs WHERE tenant_id=$1 AND workspace_id=$2`, tenant, workspace).Scan(&configured, &task)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if managedTest {
		return conflicts("TEST_RUN_MANAGED", "Use a separate workspace for a TestRun child.")
	}
	if err := taskWorkspaceWritable(ctx, tx, tenant, workspace); err != nil {
		return err
	}
	if configured == nil || *configured != plan {
		return conflicts("PLAN_STALE", "Bootstrap this AgentRun with its fixed environment plan.")
	}
	if _, err := tx.Exec(ctx, `UPDATE agent_runs SET state='running' WHERE tenant_id=$1 AND workspace_id=$2`, tenant, workspace); err != nil {
		return err
	}
	return refreshAgentTaskState(ctx, tx, tenant, task, true)
}
