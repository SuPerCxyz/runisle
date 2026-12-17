package platform

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type environmentBindingPolicy struct {
	Selection                    string `json:"selection"`
	Fallback                     string `json:"fallback"`
	RevalidateOnDependencyChange bool   `json:"revalidate_on_dependency_change"`
}

type environmentBinding struct {
	ID                string                   `json:"binding_id"`
	ProjectID         string                   `json:"project_id"`
	Scope             EnvironmentScope         `json:"scope"`
	TaskKind          string                   `json:"task_kind"`
	Role              string                   `json:"role"`
	TargetID          *string                  `json:"target_id"`
	ProfileID         string                   `json:"profile_id"`
	ProfileRevisionID string                   `json:"profile_revision_id"`
	Policy            environmentBindingPolicy `json:"policy"`
	State             string                   `json:"state"`
	Version           int                      `json:"version"`
	CreatedAt         time.Time                `json:"created_at"`
	fingerprint       *string
}

const environmentBindingFields = `b.id,b.project_id,b.scope,b.task_kind,b.role,NULLIF(b.target_id,''),b.profile_id,
	b.profile_revision_id,b.policy,b.state,b.version,b.created_at,b.dependency_fingerprint`

func scanEnvironmentBinding(row pgx.Row, additional ...any) (environmentBinding, error) {
	var binding environmentBinding
	fields := []any{&binding.ID, &binding.ProjectID, &binding.Scope, &binding.TaskKind, &binding.Role, &binding.TargetID,
		&binding.ProfileID, &binding.ProfileRevisionID, &binding.Policy, &binding.State, &binding.Version, &binding.CreatedAt, &binding.fingerprint}
	return binding, visibleError(row.Scan(append(fields, additional...)...))
}

type environmentBindingPage struct {
	environmentPage[environmentBinding]
	Version int `json:"bindings_version"`
}

func listEnvironmentBindings(ctx context.Context, query sessionQuery, actor Actor, a environmentArgs) (environmentBindingPage, error) {
	project := a.text("project_id")
	var version int
	if err := query.QueryRow(ctx, `SELECT p.bindings_version FROM projects p WHERE p.tenant_id=$1 AND p.state<>'deleted' AND p.id=$4 AND `+
		readProjectPermission, actor.TenantID, actor.UserID, actor.Role, project).Scan(&version); err != nil {
		return environmentBindingPage{}, visibleError(err)
	}
	limit := a.num("limit", 50)
	rows, err := query.Query(ctx, `SELECT `+environmentBindingFields+` FROM project_environment_bindings b
		WHERE b.tenant_id=$1 AND b.project_id=$2 AND b.id>$3 AND b.state='active'
		AND ($4::jsonb IS NULL OR b.scope=$4) AND ($5='' OR b.task_kind=$5) AND ($6='' OR b.role=$6) AND ($7='' OR b.target_id=$7)
		ORDER BY b.id LIMIT $8`, actor.TenantID, project, a.text("cursor"), a.raw("scope"), a.text("task_kind"), a.text("role"), a.text("target_id"), limit+1)
	if err != nil {
		return environmentBindingPage{}, err
	}
	defer rows.Close()
	items := make([]environmentBinding, 0, limit)
	for rows.Next() {
		binding, err := scanEnvironmentBinding(rows)
		if err != nil {
			return environmentBindingPage{}, err
		}
		items = append(items, binding)
	}
	return environmentBindingPage{environmentPageOf(items, limit, func(b environmentBinding) string { return b.ID }), version}, rows.Err()
}

func environmentBindingRank(binding environmentBinding, desired EnvironmentContext) int {
	if binding.TaskKind != desired.TaskKind || binding.Role != desired.Role || (binding.TargetID != nil && *binding.TargetID != desired.TargetID) {
		return -1
	}
	rank := 0
	switch binding.Scope.Kind {
	case "project":
		if desired.Scope.Kind != "project" && binding.Policy.Fallback != "project_default" {
			return -1
		}
	case "source":
		if binding.Scope.SourceID != desired.Scope.SourceID {
			return -1
		}
		rank = 2
	case "path":
		if binding.Scope.SourceID != desired.Scope.SourceID || desired.Scope.Kind != "path" ||
			(desired.Scope.Path != binding.Scope.Path && !strings.HasPrefix(desired.Scope.Path, binding.Scope.Path+"/")) {
			return -1
		}
		rank = 4 + 2*strings.Count(binding.Scope.Path, "/")
	}
	if binding.TargetID != nil {
		rank++
	}
	return rank
}

func (s *Service) changeEnvironmentBinding(ctx context.Context, cmd Command, a environmentArgs, unbind bool) (environmentBinding, error) {
	project := a.text("project_id")
	action := "project.environment.bind"
	if unbind {
		action = "project.environment.unbind"
	}
	digestArgs := a.businessFields()
	return mutate(ctx, s, cmd, action, digestArgs, func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (environmentBinding, error) {
		var version int
		var state string
		var revision *string
		if err := tx.QueryRow(ctx, `SELECT bindings_version,state,current_revision_id FROM projects WHERE tenant_id=$1 AND id=$2`,
			actor.TenantID, project).Scan(&version, &state, &revision); err != nil {
			return environmentBinding{}, err
		}
		id := a.text("binding_id")
		if unbind {
			tag, err := tx.Exec(ctx, `UPDATE project_environment_bindings SET state='unbound',version=version+1
				WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND version=$4 AND state='active'`,
				actor.TenantID, project, id, a.num("expected_version", -1))
			if err != nil {
				return environmentBinding{}, err
			}
			if tag.RowsAffected() != 1 {
				if _, err := scanEnvironmentBinding(tx.QueryRow(ctx, `SELECT `+environmentBindingFields+
					` FROM project_environment_bindings b WHERE b.tenant_id=$1 AND b.project_id=$2 AND b.id=$3`, actor.TenantID, project, id)); err != nil {
					return environmentBinding{}, err
				}
				return environmentBinding{}, StaleVersion()
			}
		} else {
			if state != "active" || version != a.num("expected_version", -1) {
				return environmentBinding{}, StaleVersion()
			}
			scope, err := environmentDecode[EnvironmentScope](a, "scope")
			if err != nil {
				return environmentBinding{}, err
			}
			intent := EnvironmentContext{Scope: scope, TaskKind: a.text("task_kind"), Role: a.text("role"), TargetID: a.text("target_id")}
			if !intent.valid() {
				return environmentBinding{}, Invalid("Invalid project environment scope or task role.")
			}
			if intent.TargetID != "" {
				target, err := readTestTarget(ctx, tx, actor.TenantID, project, intent.TargetID)
				if err != nil {
					return environmentBinding{}, err
				}
				if target.State != "active" {
					return environmentBinding{}, conflicts("INVALID_STATE", "An archived test target cannot receive new bindings.")
				}
			}
			profile, err := readEnvironmentProfile(ctx, tx, actor, a.text("profile_id"), a.text("profile_revision_id"), " FOR SHARE OF p")
			if err != nil {
				return environmentBinding{}, err
			}
			if err = lockProfileVM(ctx, tx, actor, profile); err != nil {
				return environmentBinding{}, err
			}
			if profile.State != "active" {
				return environmentBinding{}, conflicts("PROFILE_ARCHIVED", "The environment profile is archived.")
			}
			var fingerprint *string
			if revision != nil {
				analysis, err := s.computeEnvironmentAnalysis(ctx, tx, actor, project, *revision, intent, nil)
				if err != nil {
					return environmentBinding{}, err
				}
				fingerprint = &analysis.Fingerprint
			} else if scope.Kind != "project" {
				return environmentBinding{}, NotFound()
			}
			policy, err := environmentDecode[environmentBindingPolicy](a, "policy")
			if err != nil {
				return environmentBinding{}, err
			}
			err = tx.QueryRow(ctx, `INSERT INTO project_environment_bindings AS b(tenant_id,project_id,id,scope,task_kind,role,target_id,
				profile_id,profile_revision_id,policy,dependency_fingerprint) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
				ON CONFLICT(tenant_id,project_id,scope,task_kind,role,target_id,profile_id) WHERE state='active'
				DO UPDATE SET profile_revision_id=EXCLUDED.profile_revision_id,policy=EXCLUDED.policy,
					dependency_fingerprint=EXCLUDED.dependency_fingerprint,version=b.version+1 RETURNING b.id`,
				actor.TenantID, project, NewID("env-bind"), scope, intent.TaskKind, intent.Role, intent.TargetID,
				profile.ID, profile.RevisionID, policy, fingerprint).Scan(&id)
			if err != nil {
				return environmentBinding{}, err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE projects SET bindings_version=bindings_version+1 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, project); err != nil {
			return environmentBinding{}, err
		}
		row, err := scanEnvironmentBinding(tx.QueryRow(ctx, `SELECT `+environmentBindingFields+
			` FROM project_environment_bindings b WHERE b.tenant_id=$1 AND b.project_id=$2 AND b.id=$3`, actor.TenantID, project, id))
		if err != nil {
			return environmentBinding{}, err
		}
		return row, record(ctx, tx, cmd, &project, nil, action, id, row.State)
	})
}
