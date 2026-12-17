package platform

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type AgentTask struct {
	ID          string    `json:"task_id"`
	SessionID   string    `json:"session_id"`
	ProjectID   string    `json:"project_id"`
	State       string    `json:"state"`
	Version     int       `json:"version"`
	Workspaces  []string  `json:"workspace_ids"`
	Runs        []string  `json:"agent_run_ids"`
	Checkpoints []string  `json:"checkpoint_ids"`
	Plans       []string  `json:"environment_plan_ids"`
	CreatedAt   time.Time `json:"created_at"`
}

type agentTask struct {
	AgentTask
	Owner           string
	BaseRevision    string
	Goal            string
	Context         EnvironmentContext
	Request         EnvironmentRequest
	CancelOperation *string
}

type AgentTaskPage struct {
	Items []AgentTask `json:"items"`
	Next  *string     `json:"next_cursor"`
}

type AgentRun struct {
	ID           string   `json:"agent_run_id"`
	TaskID       string   `json:"task_id"`
	WorkspaceID  string   `json:"workspace_id"`
	State        string   `json:"state"`
	OperationIDs []string `json:"operation_ids"`
	Checkpoint   *string  `json:"checkpoint_id"`
	Summary      string   `json:"result_summary"`
}

type agentRun struct {
	AgentRun
	Project  string
	PlanID   *string
	Position int
	Attempt  int
}

const latestAgentRun = `NOT EXISTS (SELECT 1 FROM agent_runs nr WHERE nr.tenant_id=r.tenant_id AND nr.task_id=r.task_id
	AND nr.position=r.position AND nr.attempt>r.attempt)`

const agentTaskFields = `t.id,t.session_id,t.project_id,t.state,t.version,t.created_at,t.owner_id,t.base_revision_id,t.goal,t.environment_context,t.environment_request,t.cancellation_operation_id,
	ARRAY(SELECT r.id FROM agent_runs r WHERE r.tenant_id=t.tenant_id AND r.task_id=t.id ORDER BY r.position,r.attempt),
	ARRAY(SELECT r.workspace_id FROM agent_runs r WHERE r.tenant_id=t.tenant_id AND r.task_id=t.id AND ` + latestAgentRun + ` ORDER BY r.position),
	ARRAY(SELECT COALESCE(r.result_checkpoint_id,w.last_checkpoint_id) FROM agent_runs r JOIN workspaces w ON (w.tenant_id,w.id)=(r.tenant_id,r.workspace_id)
		WHERE r.tenant_id=t.tenant_id AND r.task_id=t.id AND COALESCE(r.result_checkpoint_id,w.last_checkpoint_id) IS NOT NULL
		AND ` + latestAgentRun + ` ORDER BY r.position),
	ARRAY(SELECT r.plan_id FROM agent_runs r WHERE r.tenant_id=t.tenant_id AND r.task_id=t.id AND r.plan_id IS NOT NULL
		AND ` + latestAgentRun + ` ORDER BY r.position)`

const agentTaskJoin = ` FROM agent_tasks t JOIN projects p ON (p.tenant_id,p.id)=(t.tenant_id,t.project_id)`
const agentTaskVisibility = ` WHERE t.tenant_id=$1 AND t.owner_id=$2 AND p.state<>'deleted' AND ` + readProjectPermission

func scanAgentTask(row pgx.Row) (agentTask, error) {
	var t agentTask
	err := row.Scan(&t.ID, &t.SessionID, &t.ProjectID, &t.State, &t.Version, &t.CreatedAt, &t.Owner,
		&t.BaseRevision, &t.Goal, &t.Context, &t.Request, &t.CancelOperation, &t.Runs, &t.Workspaces, &t.Checkpoints, &t.Plans)
	return t, visibleError(err)
}

func readAgentTask(ctx context.Context, query queryRow, actor Actor, id string, lock bool) (agentTask, error) {
	sql := `SELECT ` + agentTaskFields + agentTaskJoin + agentTaskVisibility + ` AND t.id=$4`
	if lock {
		sql += ` FOR NO KEY UPDATE OF t`
	}
	return scanAgentTask(query.QueryRow(ctx, sql, actor.TenantID, actor.UserID, actor.Role, id))
}

const runFields = `r.id,r.task_id,r.workspace_id,r.state,r.result_summary,COALESCE(r.result_checkpoint_id,w.last_checkpoint_id),
	r.project_id,r.plan_id,r.position,r.attempt,
	ARRAY(SELECT o.id FROM operations o JOIN runtime_sandboxes b ON b.tenant_id=o.tenant_id AND b.id=o.payload->>'sandbox_id'
		WHERE b.tenant_id=r.tenant_id AND b.workspace_id=r.workspace_id AND o.user_id=$2 AND o.kind LIKE 'sandbox.%'
		ORDER BY o.created_at DESC,o.id LIMIT 100)`

func readAgentRun(ctx context.Context, query queryRow, actor Actor, id string) (agentRun, error) {
	var run agentRun
	err := query.QueryRow(ctx, `SELECT `+runFields+agentTaskJoin+`
		JOIN agent_runs r ON (r.tenant_id,r.task_id)=(t.tenant_id,t.id)
		JOIN workspaces w ON (r.tenant_id,r.workspace_id)=(w.tenant_id,w.id)`+agentTaskVisibility+` AND r.id=$4`,
		actor.TenantID, actor.UserID, actor.Role, id).Scan(&run.ID, &run.TaskID, &run.WorkspaceID, &run.State, &run.Summary, &run.Checkpoint,
		&run.Project, &run.PlanID, &run.Position, &run.Attempt, &run.OperationIDs)
	return run, visibleError(err)
}

func (s *Service) AgentAction(ctx context.Context, cmd Command, name string, fields map[string]any) (any, error) {
	a := environmentArgs(fields)
	switch name {
	case "agent_task_create":
		return s.createAgentTask(ctx, cmd, a)
	case "agent_task_get":
		if !ValidID(a.text("task_id")) {
			return nil, Invalid("An agent task ID is required.")
		}
		value, err := readAgentTask(ctx, s.pool, cmd.Actor, a.text("task_id"), false)
		return value.AgentTask, err
	case "agent_task_list":
		return s.listAgentTasks(ctx, cmd.Actor, a)
	case "agent_task_cancel":
		return s.cancelAgentTask(ctx, cmd, a)
	case "agent_run_get":
		if !ValidID(a.text("agent_run_id")) {
			return nil, Invalid("An agent run ID is required.")
		}
		value, err := readAgentRun(ctx, s.pool, cmd.Actor, a.text("agent_run_id"))
		return value.AgentRun, err
	default:
		return nil, Unsupported("The requested agent task action is unavailable.")
	}
}

func (s *Service) listAgentTasks(ctx context.Context, actor Actor, a environmentArgs) (AgentTaskPage, error) {
	limit := a.num("limit", 50)
	items := AgentTaskPage{Items: []AgentTask{}}
	if limit < 1 || limit > 200 {
		return items, Invalid("Invalid task pagination.")
	}
	rows, err := s.pool.Query(ctx, `SELECT `+agentTaskFields+agentTaskJoin+agentTaskVisibility+`
		AND ($4='' OR t.project_id=$4) AND ($5='' OR t.session_id=$5) AND ($6='' OR t.state=$6)
		AND t.id>$7 ORDER BY t.id LIMIT $8`, actor.TenantID, actor.UserID, actor.Role,
		a.text("project_id"), a.text("session_id"), a.text("state"), a.text("cursor"), limit+1)
	if err != nil {
		return items, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(items.Items) == limit {
			items.Next = &items.Items[len(items.Items)-1].ID
			break
		}
		task, err := scanAgentTask(rows)
		if err != nil {
			return items, err
		}
		items.Items = append(items.Items, task.AgentTask)
	}
	return items, rows.Err()
}

func AgentResultVersion(value any) int {
	switch result := value.(type) {
	case AgentTask:
		return result.Version
	case Operation:
		return result.Version
	default:
		return 0
	}
}
