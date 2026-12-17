package platform

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const maxSessionProjects = 32

type Session struct {
	ID                 string          `json:"session_id"`
	State              string          `json:"state"`
	ProjectIDs         []string        `json:"project_ids"`
	WorkspaceIDs       []string        `json:"workspace_ids"`
	SandboxID          *string         `json:"sandbox_id"`
	BindingVersion     int             `json:"binding_version"`
	Version            int             `json:"version"`
	LastActivityAt     time.Time       `json:"last_activity_at"`
	EnvironmentContext json.RawMessage `json:"environment_context,omitempty"`
	EnvironmentPlanIDs []string        `json:"environment_plan_ids,omitempty"`
	environmentRequest json.RawMessage
}

type SessionPage struct {
	Items      []Session `json:"items"`
	NextCursor *string   `json:"next_cursor"`
}

type SessionBinding struct {
	ID        string     `json:"binding_id"`
	ProjectID string     `json:"project_id"`
	Role      string     `json:"role"`
	CreatedAt time.Time  `json:"created_at"`
	EndedAt   *time.Time `json:"ended_at"`
}

const visibleSessionProjects = `FROM session_project_bindings b JOIN projects p ON (p.tenant_id,p.id)=(b.tenant_id,b.project_id)
	WHERE b.tenant_id=s.tenant_id AND b.session_id=s.id AND b.ended_at IS NULL AND p.state<>'deleted' AND ` + readProjectPermission

const sessionFields = `s.id,s.state,s.binding_version,s.version,s.last_activity_at,s.environment_context,s.environment_request,
	ARRAY(SELECT b.project_id ` + visibleSessionProjects + ` ORDER BY b.role DESC,b.project_id),
	ARRAY(SELECT sw.workspace_id FROM session_workspaces sw
		JOIN projects p ON (p.tenant_id,p.id)=(sw.tenant_id,sw.project_id)
		WHERE sw.tenant_id=s.tenant_id AND sw.session_id=s.id AND p.state<>'deleted'
		AND ` + readProjectPermission + ` ORDER BY sw.opened_at DESC,sw.workspace_id LIMIT 32),
	ARRAY(SELECT ep.plan_id FROM session_environment_plans ep JOIN projects p ON (p.tenant_id,p.id)=(ep.tenant_id,ep.project_id)
		WHERE ep.tenant_id=s.tenant_id AND ep.session_id=s.id AND p.state<>'deleted'
		AND ` + readProjectPermission + ` ORDER BY ep.created_at DESC,ep.plan_id LIMIT 32),
	(SELECT b.id FROM runtime_sandboxes b JOIN projects p ON (p.tenant_id,p.id)=(b.tenant_id,b.project_id)
		JOIN workspaces w ON (w.tenant_id,w.id)=(b.tenant_id,b.workspace_id)
		WHERE (b.tenant_id,b.session_id,b.id)=(s.tenant_id,s.id,s.sandbox_id)
		AND b.state NOT IN ('FAILED','STOPPED','KILLED','DELETED') AND p.state<>'deleted'
		AND EXISTS(SELECT 1 FROM session_project_bindings sb WHERE (sb.tenant_id,sb.session_id,sb.project_id)=(s.tenant_id,s.id,b.project_id)
			AND sb.ended_at IS NULL)
		AND ` + readProjectPermission + ` AND ` + readPrivateWorkspace + `)`

const sessionOwner = `s.tenant_id=$1 AND s.principal_id=$2 AND $3::text IN ('admin','member','viewer')`

func scanSession(row pgx.Row) (Session, error) {
	var s Session
	err := row.Scan(&s.ID, &s.State, &s.BindingVersion, &s.Version, &s.LastActivityAt, &s.EnvironmentContext,
		&s.environmentRequest, &s.ProjectIDs, &s.WorkspaceIDs, &s.EnvironmentPlanIDs, &s.SandboxID)
	return s, visibleError(err)
}

func readSession(ctx context.Context, query queryRow, actor Actor, id string, lock bool) (Session, error) {
	if !ValidID(id) {
		return Session{}, Invalid("Invalid session ID.")
	}
	statement := `SELECT ` + sessionFields + ` FROM business_sessions s WHERE ` + sessionOwner + ` AND s.id=$4`
	if lock {
		statement += ` FOR UPDATE OF s`
	}
	return scanSession(query.QueryRow(ctx, statement, actor.TenantID, actor.UserID, actor.Role, id))
}

func (s *Service) GetSession(ctx context.Context, actor Actor, id string) (Session, error) {
	return readSession(ctx, s.pool, actor, id, false)
}

func (s *Service) ListSessions(ctx context.Context, actor Actor, project, cursor string, limit int) (SessionPage, error) {
	if (project != "" && !ValidID(project)) || (cursor != "" && !ValidID(cursor)) || limit < 1 || limit > 200 {
		return SessionPage{}, Invalid("Invalid session filters.")
	}
	rows, err := s.pool.Query(ctx, `SELECT `+sessionFields+` FROM business_sessions s WHERE `+sessionOwner+
		` AND s.id>$4 AND ($5='' OR EXISTS(SELECT 1 `+visibleSessionProjects+` AND p.id=$5))
		ORDER BY s.id LIMIT $6`, actor.TenantID, actor.UserID, actor.Role, cursor, project, limit+1)
	if err != nil {
		return SessionPage{}, err
	}
	defer rows.Close()
	page := SessionPage{Items: make([]Session, 0, limit)}
	for rows.Next() {
		if len(page.Items) == limit {
			page.NextCursor = &page.Items[len(page.Items)-1].ID
			break
		}
		session, err := scanSession(rows)
		if err != nil {
			return SessionPage{}, err
		}
		page.Items = append(page.Items, session)
	}
	return page, rows.Err()
}

func (s *Service) RegisterSessionClient(ctx context.Context, cmd Command, namespace string) (string, error) {
	if !validName(namespace, 256) {
		return "", Invalid("A valid client namespace is required.")
	}
	return mutate(ctx, s, cmd, "session.client.register", namespace, sessionWriter, func(tx pgx.Tx, actor Actor) (string, error) {
		if _, err := tx.Exec(ctx, `INSERT INTO session_clients(tenant_id,principal_id,namespace) VALUES($1,$2,$3)
			ON CONFLICT DO NOTHING`, actor.TenantID, actor.UserID, namespace); err != nil {
			return "", err
		}
		return namespace, record(ctx, tx, cmd, nil, nil, "session.client.register", "", "registered")
	})
}

func sessionWriter(_ pgx.Tx, actor Actor) error {
	if actor.Role == "viewer" {
		return Forbidden()
	}
	return nil
}

func (s *Service) SessionBindings(ctx context.Context, actor Actor, id string) ([]SessionBinding, error) {
	if _, err := s.GetSession(ctx, actor, id); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT b.id,b.project_id,b.role,b.created_at,b.ended_at
		FROM session_project_bindings b JOIN projects p ON (p.tenant_id,p.id)=(b.tenant_id,b.project_id)
		WHERE b.tenant_id=$1 AND b.session_id=$4 AND b.ended_at IS NULL AND p.state<>'deleted' AND `+readProjectPermission+
		` ORDER BY b.role DESC,b.project_id`, actor.TenantID, actor.UserID, actor.Role, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]SessionBinding, 0)
	for rows.Next() {
		var binding SessionBinding
		if err := rows.Scan(&binding.ID, &binding.ProjectID, &binding.Role, &binding.CreatedAt, &binding.EndedAt); err != nil {
			return nil, err
		}
		items = append(items, binding)
	}
	return items, rows.Err()
}

type SessionBindingChange struct {
	ProjectID              string `json:"project_id"`
	Role                   string `json:"role,omitempty"`
	ExpectedBindingVersion int    `json:"expected_binding_version"`
	ExpectedVersion        *int   `json:"expected_version,omitempty"`
	ResolutionID           string `json:"resolution_id,omitempty"`
}

func (s *Service) UnbindSessionByID(ctx context.Context, cmd Command, sessionID, bindingID string, version int, expectedVersion *int) (Session, error) {
	if !ValidID(bindingID) {
		return Session{}, Invalid("Invalid session binding ID.")
	}
	if _, err := s.GetSession(ctx, cmd.Actor, sessionID); err != nil {
		return Session{}, err
	}
	var project string
	if err := s.pool.QueryRow(ctx, `SELECT project_id FROM session_project_bindings WHERE tenant_id=$1 AND session_id=$2 AND id=$3`,
		cmd.Actor.TenantID, sessionID, bindingID).Scan(&project); err != nil {
		return Session{}, visibleError(err)
	}
	return s.changeSessionBinding(ctx, cmd, sessionID, bindingID, SessionBindingChange{ProjectID: project,
		ExpectedBindingVersion: version, ExpectedVersion: expectedVersion}, true)
}

func (s *Service) ChangeSessionBinding(ctx context.Context, cmd Command, sessionID string, input SessionBindingChange, unbind bool) (Session, error) {
	return s.changeSessionBinding(ctx, cmd, sessionID, "", input, unbind)
}

func (s *Service) changeSessionBinding(ctx context.Context, cmd Command, id, bindingID string, input SessionBindingChange, unbind bool) (Session, error) {
	if !ValidID(id) || !ValidID(input.ProjectID) || input.ExpectedBindingVersion < 0 ||
		(input.Role != "" && input.Role != "primary" && input.Role != "auxiliary") {
		return Session{}, Invalid("A session, project and binding version are required.")
	}
	action := "session.project.bind"
	if unbind {
		action = "session.project.unbind"
	} else if input.Role == "" {
		input.Role = "primary"
	}
	var targetBinding string
	if unbind {
		var err error
		targetBinding, err = s.unbindTarget(ctx, cmd.Actor, id, bindingID, input)
		if err != nil {
			return Session{}, err
		}
	}
	result, err := mutate(ctx, s, cmd, action, []any{id, targetBinding, input}, sessionWriter, func(tx pgx.Tx, actor Actor) (Session, error) {
		session, err := readSession(ctx, tx, actor, id, true)
		if err != nil {
			return Session{}, err
		}
		if session.State == "closed" {
			return Session{}, conflicts("SESSION_CLOSED", "The business session is closed.")
		}
		if session.BindingVersion != input.ExpectedBindingVersion || input.ExpectedVersion != nil && session.Version != *input.ExpectedVersion {
			return Session{}, StaleVersion()
		}
		if unbind {
			tag, err := tx.Exec(ctx, `UPDATE session_project_bindings SET ended_at=now(),ended_binding_version=$6
				WHERE tenant_id=$1 AND session_id=$2 AND project_id=$3 AND ended_at IS NULL
				AND ($4='' OR role=$4) AND id=$5`, actor.TenantID, id, input.ProjectID, input.Role, targetBinding, session.BindingVersion+1)
			if err != nil {
				return Session{}, err
			}
			if tag.RowsAffected() != 1 {
				return Session{}, NotFound()
			}
		} else {
			if err := lockProjectRead(ctx, tx, actor, input.ProjectID); err != nil {
				return Session{}, err
			}
			if _, err := activeSessionProject(ctx, tx, actor, input.ProjectID); err != nil {
				return Session{}, err
			}
			// 同一项目换角色时保留原绑定记录。主项目切换仅结束原关联。
			var ended []string
			err := tx.QueryRow(ctx, `WITH ended AS (UPDATE session_project_bindings SET ended_at=now(),ended_binding_version=$5
				WHERE tenant_id=$1 AND session_id=$2 AND ended_at IS NULL AND (project_id=$3 OR ($4='primary' AND role='primary'))
				RETURNING project_id) SELECT ARRAY(SELECT project_id FROM ended)`, actor.TenantID, id, input.ProjectID, input.Role, session.BindingVersion+1).Scan(&ended)
			if err != nil {
				return Session{}, err
			}
			for _, project := range ended {
				if err := record(ctx, tx, cmd, &project, nil, "session.project.unbind", id, "replaced"); err != nil {
					return Session{}, err
				}
			}
			var count int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM session_project_bindings WHERE tenant_id=$1 AND session_id=$2 AND ended_at IS NULL`,
				actor.TenantID, id).Scan(&count); err != nil {
				return Session{}, err
			}
			if count >= maxSessionProjects {
				return Session{}, conflicts("BINDING_LIMIT_EXCEEDED", "This session has reached its project binding limit.")
			}
			if err := insertSessionBinding(ctx, tx, actor, id, input.ProjectID, input.Role, session.BindingVersion+1); err != nil {
				return Session{}, err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE business_sessions SET stage='resolving',
			binding_version=binding_version+1,version=version+1,last_activity_at=now() WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id); err != nil {
			return Session{}, err
		}
		if err := record(ctx, tx, cmd, &input.ProjectID, nil, action, id, "applied"); err != nil {
			return Session{}, err
		}
		return readSession(ctx, tx, actor, id, false)
	})
	if err != nil {
		return Session{}, err
	}
	return s.limitSessionReplay(ctx, cmd.Actor, result)
}

func (s *Service) unbindTarget(ctx context.Context, actor Actor, id, bindingID string, input SessionBindingChange) (string, error) {
	if bindingID != "" {
		return bindingID, nil
	}
	if _, err := s.GetSession(ctx, actor, id); err != nil {
		return "", err
	}
	var target string
	err := s.pool.QueryRow(ctx, `SELECT b.id FROM session_project_bindings b
		WHERE b.tenant_id=$1 AND b.session_id=$2 AND b.project_id=$3 AND ($4='' OR b.role=$4)
		AND b.created_binding_version<=$5 AND (b.ended_binding_version IS NULL OR b.ended_binding_version>$5)`,
		actor.TenantID, id, input.ProjectID, input.Role, input.ExpectedBindingVersion).Scan(&target)
	return target, visibleError(err)
}

func insertSessionBinding(ctx context.Context, tx pgx.Tx, actor Actor, session, project, role string, version int) error {
	_, err := tx.Exec(ctx, `INSERT INTO session_project_bindings(tenant_id,session_id,id,project_id,role,created_binding_version)
		VALUES($1,$2,$3,$4,$5,$6)`, actor.TenantID, session, NewID("sbind"), project, role, version)
	return err
}

func (s *Service) limitSessionReplay(ctx context.Context, actor Actor, result Session) (Session, error) {
	current, err := s.GetSession(ctx, actor, result.ID)
	if err != nil {
		return Session{}, err
	}
	if valueOrEmpty(current.SandboxID) != valueOrEmpty(result.SandboxID) {
		result.SandboxID = nil
	}
	projectIDs := make([]string, 0, len(result.ProjectIDs))
	for _, project := range result.ProjectIDs {
		_, err := s.GetProject(ctx, actor, project)
		if sessionNotFound(err) {
			continue
		}
		if err != nil {
			return Session{}, err
		}
		projectIDs = append(projectIDs, project)
	}
	workspaceIDs := make([]string, 0, len(result.WorkspaceIDs))
	for _, workspace := range result.WorkspaceIDs {
		w, err := s.GetWorkspace(ctx, actor, workspace)
		if sessionNotFound(err) {
			continue
		}
		if err != nil {
			return Session{}, err
		}
		workspaceIDs = append(workspaceIDs, w.ID)
	}
	result.ProjectIDs, result.WorkspaceIDs = projectIDs, workspaceIDs
	plans := make([]string, 0, len(result.EnvironmentPlanIDs))
	for _, id := range result.EnvironmentPlanIDs {
		if _, err := readEnvironmentPlan(ctx, s.pool, actor, id); err == nil {
			plans = append(plans, id)
		} else if !sessionNotFound(err) {
			return Session{}, err
		}
	}
	result.EnvironmentPlanIDs = plans
	return result, nil
}

func (s *Service) CloseSession(ctx context.Context, cmd Command, id string, version int) (Session, error) {
	result, err := mutate(ctx, s, cmd, "session.close", []any{id, version}, sessionWriter, func(tx pgx.Tx, actor Actor) (Session, error) {
		session, err := readSession(ctx, tx, actor, id, true)
		if err != nil {
			return Session{}, err
		}
		if session.Version != version {
			return Session{}, StaleVersion()
		}
		if session.State == "closed" {
			return session, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE business_sessions SET state='closed',version=version+1,last_activity_at=now()
			WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id); err != nil {
			return Session{}, err
		}
		if err := record(ctx, tx, cmd, nil, nil, "session.close", id, "closed"); err != nil {
			return Session{}, err
		}
		return readSession(ctx, tx, actor, id, false)
	})
	if err != nil {
		return Session{}, err
	}
	return s.limitSessionReplay(ctx, cmd.Actor, result)
}

func sessionNotFound(err error) bool {
	var problem *Error
	return errors.As(err, &problem) && problem.Code == "NOT_FOUND"
}
