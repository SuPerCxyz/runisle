package platform

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func (s *Service) TestAction(ctx context.Context, cmd Command, name string, fields map[string]any) (any, error) {
	a := environmentArgs(fields)
	project := a.text("project_id")
	if !ValidID(project) || a.num("limit", 50) < 1 || a.num("limit", 50) > 200 {
		return nil, Invalid("A project ID and valid pagination are required.")
	}
	switch name {
	case "project_import":
		return s.ImportProjectSource(ctx, cmd, fields)
	case "test_target_create", "test_target_update", "test_target_archive":
		return s.changeTestTarget(ctx, cmd, name, a)
	case "test_plan_create", "test_plan_update", "test_plan_archive":
		return s.changeTestPlan(ctx, cmd, name, a)
	case "test_matrix_preview":
		return s.previewTestMatrix(ctx, cmd, a)
	case "test_run_start":
		return s.startTestRun(ctx, cmd, a)
	case "test_run_cancel":
		return s.cancelTestRun(ctx, cmd, a)
	}
	var value any
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		var err error
		if err = readEnvironmentProject(ctx, tx, cmd.Actor, project); err == nil {
			value, err = readTestAction(ctx, tx, cmd.Actor, name, a)
		}
		return err
	})
	return value, err
}

// TestRunREST keeps the additional coverage fact outside the fixed MCP tool schema.
func (s *Service) TestRunREST(ctx context.Context, cmd Command, name string, fields map[string]any) (any, error) {
	return s.TestAction(ctx, cmd, name+"_view", fields)
}

func readTestAction(ctx context.Context, query sessionQuery, actor Actor, name string, a environmentArgs) (any, error) {
	project := a.text("project_id")
	switch name {
	case "test_target_get":
		return readTestTarget(ctx, query, actor.TenantID, project, a.text("target_id"))
	case "test_target_list":
		return listTestTargets(ctx, query, actor, a)
	case "test_plan_get":
		return readTestPlan(ctx, query, actor.TenantID, project, a.text("test_plan_id"), a.text("test_plan_revision_id"))
	case "test_plan_list":
		return listTestPlans(ctx, query, actor, a)
	case "test_run_get":
		return readTestRun(ctx, query, actor.TenantID, project, a.text("test_run_id"))
	case "test_run_get_view":
		return readTestRunView(ctx, query, actor, project, a.text("test_run_id"))
	case "test_run_list":
		return listTestRuns(ctx, query, actor, a)
	case "test_run_list_view":
		return listTestRunViews(ctx, query, actor, a)
	case "test_artifact_list":
		return listTestArtifacts(ctx, query, actor, a)
	default:
		return nil, Unsupported("This test operation is unavailable.")
	}
}

func TestResultVersion(value any) int {
	switch data := value.(type) {
	case testTarget:
		return data.Version
	case testPlan:
		return data.Version
	case testPreview:
		return data.PlanVersion
	case testRun:
		return data.Version
	case testRunView:
		return data.Version
	case Operation:
		return data.Version
	default:
		return 0
	}
}

func (s *Service) TestResource(ctx context.Context, actor Actor, kind, id, revision string) (any, error) {
	if !ValidID(id) || (revision != "" && !ValidID(revision)) {
		return nil, NotFound()
	}
	var table, action, key string
	switch kind {
	case "target":
		table, action, key = "test_targets", "test_target_get", "target_id"
	case "plan":
		table, action, key = "test_plans", "test_plan_get", "test_plan_id"
	case "run":
		table, action, key = "test_runs", "test_run_get_view", "test_run_id"
	case "artifacts":
		table, action, key = "test_runs", "test_artifact_list", "test_run_id"
	default:
		return nil, NotFound()
	}
	var value any
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		var project string
		err := tx.QueryRow(ctx, `SELECT r.project_id FROM `+table+` r JOIN projects p ON (r.tenant_id,r.project_id)=(p.tenant_id,p.id)
			WHERE r.tenant_id=$1 AND r.id=$4 AND p.state<>'deleted' AND `+readProjectPermission,
			actor.TenantID, actor.UserID, actor.Role, id).Scan(&project)
		if err != nil {
			return visibleError(err)
		}
		value, err = readTestAction(ctx, tx, actor, action, environmentArgs{"project_id": project, key: id, "test_plan_revision_id": revision})
		return err
	})
	return value, err
}
