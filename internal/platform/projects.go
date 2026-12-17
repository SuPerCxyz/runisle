package platform

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type Project struct {
	ID              string            `json:"project_id"`
	Name            string            `json:"name"`
	Kind            string            `json:"project_kind"`
	State           string            `json:"state"`
	Version         int               `json:"version"`
	BindingsVersion int               `json:"bindings_version"`
	RevisionID      *string           `json:"project_revision_manifest_id"`
	Identities      []json.RawMessage `json:"identities"`
}

type CreateProject struct {
	Name                   string            `json:"name"`
	Description            string            `json:"description,omitempty"`
	Kind                   string            `json:"project_kind,omitempty"`
	IdentityHints          []json.RawMessage `json:"identity_hints,omitempty"`
	EmptyProjectManifestID string            `json:"empty_project_manifest_id,omitempty"`
}

type ProjectPage struct {
	Items      []Project `json:"items"`
	NextCursor *string   `json:"next_cursor"`
}

type ProjectFilter struct {
	Name   string `json:"name,omitempty"`
	Kind   string `json:"project_kind,omitempty"`
	State  string `json:"state,omitempty"`
	Cursor string `json:"cursor,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

const projectFields = `p.id,p.name,p.kind,p.state,p.version,p.bindings_version,p.current_revision_id,
	COALESCE((SELECT jsonb_agg(` + projectIdentityJSON + ` ORDER BY i.id)
		FROM project_identities i WHERE i.tenant_id=p.tenant_id AND i.project_id=p.id), '[]'::jsonb)`

const readProjectPermission = `(p.state IN ('active','archived') AND (p.owner_id=$2 OR $3::text='admin' OR EXISTS (
	SELECT 1 FROM project_members pm WHERE pm.tenant_id=p.tenant_id AND pm.project_id=p.id AND pm.user_id=$2)))`

const writeProjectPermission = `($3::text='admin' OR ($3::text='member' AND (p.owner_id=$2 OR EXISTS (
	SELECT 1 FROM project_members pm WHERE pm.tenant_id=p.tenant_id AND pm.project_id=p.id AND pm.user_id=$2 AND pm.role='editor'))))`

func scanProject(row pgx.Row) (Project, error) {
	var project Project
	err := row.Scan(&project.ID, &project.Name, &project.Kind, &project.State, &project.Version, &project.BindingsVersion, &project.RevisionID, &project.Identities)
	if project.State == "deleting" {
		project.RevisionID = nil
		project.Identities = []json.RawMessage{}
	}
	return project, visibleError(err)
}

func validKind(kind string) bool {
	switch kind {
	case "git", "directory", "archive", "artifact", "target_only", "empty", "mixed":
		return true
	default:
		return false
	}
}

func lockProjectRead(ctx context.Context, tx pgx.Tx, actor Actor, id string) error {
	return lockProjectAuthorization(ctx, tx, actor, id, " FOR SHARE OF p", false)
}

func authorizeProjectWrite(ctx context.Context, tx pgx.Tx, actor Actor, id string) error {
	return authorizeProject(ctx, tx, actor, id, ` FOR NO KEY UPDATE OF p`)
}

func authorizeProject(ctx context.Context, tx pgx.Tx, actor Actor, id, lock string) error {
	return lockProjectAuthorization(ctx, tx, actor, id, lock, true)
}

// After waiting for an ACL writer, the lock statement can still see the old
// project_members snapshot. Read permissions again under the project lock.
func lockProjectAuthorization(ctx context.Context, tx pgx.Tx, actor Actor, id, lock string, write bool) error {
	args := []any{actor.TenantID, actor.UserID, actor.Role, id}
	const from = ` FROM projects p WHERE p.tenant_id=$1 AND p.id=$4 AND ` + readProjectPermission
	var permitted bool
	if lock != "" {
		if err := tx.QueryRow(ctx, "SELECT true"+from+lock, args...).Scan(&permitted); err != nil {
			return visibleError(err)
		}
	}
	if err := tx.QueryRow(ctx, "SELECT "+writeProjectPermission+from, args...).Scan(&permitted); err != nil {
		return visibleError(err)
	}
	if write && !permitted {
		return Forbidden()
	}
	return nil
}

func (s *Service) GetProject(ctx context.Context, actor Actor, id string) (Project, error) {
	if !ValidID(id) {
		return Project{}, Invalid("Invalid project ID.")
	}
	return scanProject(s.pool.QueryRow(ctx, `SELECT `+projectFields+` FROM projects p
		WHERE p.tenant_id=$1 AND p.id=$4 AND `+readProjectPermission, actor.TenantID, actor.UserID, actor.Role, id))
}

func (s *Service) ListProjects(ctx context.Context, actor Actor, filter ProjectFilter) (ProjectPage, error) {
	if filter.Limit == 0 {
		filter.Limit = 50
	}
	if filter.Limit < 1 || filter.Limit > 200 || (filter.Kind != "" && !validKind(filter.Kind)) ||
		(filter.State != "" && filter.State != "active" && filter.State != "archived") || utf8.RuneCountInString(filter.Name) > 256 {
		return ProjectPage{}, Invalid("Invalid project filters.")
	}
	after := ""
	if filter.Cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(filter.Cursor)
		if err != nil || !ValidID(string(decoded)) {
			return ProjectPage{}, Invalid("Invalid project cursor.")
		}
		after = string(decoded)
	}
	rows, err := s.pool.Query(ctx, `SELECT `+projectFields+` FROM projects p WHERE p.tenant_id=$1 AND (`+readProjectPermission+` OR (p.state='deleting' AND $3='admin')) AND p.id>$4 AND ($5='' OR strpos(lower(p.name),lower($5))>0)
		AND ($6='' OR p.kind=$6) AND ($7='' OR p.state=$7) ORDER BY p.id LIMIT $8`,
		actor.TenantID, actor.UserID, actor.Role, after, filter.Name, filter.Kind, filter.State, filter.Limit+1)
	if err != nil {
		return ProjectPage{}, err
	}
	defer rows.Close()
	page := ProjectPage{Items: make([]Project, 0, filter.Limit)}
	for rows.Next() {
		if len(page.Items) == filter.Limit {
			next := base64.RawURLEncoding.EncodeToString([]byte(page.Items[len(page.Items)-1].ID))
			page.NextCursor = &next
			break
		}
		project, err := scanProject(rows)
		if err != nil {
			return ProjectPage{}, err
		}
		page.Items = append(page.Items, project)
	}
	return page, rows.Err()
}

func (s *Service) CreateProject(ctx context.Context, cmd Command, input CreateProject) (Project, error) {
	input.Name = strings.TrimSpace(input.Name)
	if input.Kind == "" {
		input.Kind = "empty"
	}
	if !validName(input.Name, 256) || !validKind(input.Kind) || utf8.RuneCountInString(input.Description) > 16384 || strings.ContainsRune(input.Description, 0) {
		return Project{}, Invalid("A valid project name, kind and description are required.")
	}
	return mutate(ctx, s, cmd, "project.create", input, func(_ pgx.Tx, actor Actor) error {
		if actor.Role == "viewer" {
			return Forbidden()
		}
		if len(input.IdentityHints) != 0 || input.EmptyProjectManifestID != "" {
			return Unsupported("Register imported identity evidence through a trusted source.")
		}
		return nil
	}, func(tx pgx.Tx, actor Actor) (Project, error) {
		var quota, used int
		if err := tx.QueryRow(ctx, `SELECT project_limit FROM tenants WHERE id=$1 FOR NO KEY UPDATE`, actor.TenantID).Scan(&quota); err != nil {
			return Project{}, err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM projects WHERE tenant_id=$1 AND state<>'deleted'`, actor.TenantID).Scan(&used); err != nil {
			return Project{}, err
		}
		if used >= quota {
			return Project{}, &Error{"QUOTA_EXCEEDED", "The tenant project quota has been reached.", http.StatusTooManyRequests, false}
		}
		id := NewID("prj")
		if _, err := tx.Exec(ctx, `INSERT INTO projects(tenant_id,id,owner_id,name,description,kind)
			VALUES ($1,$2,$3,$4,$5,$6)`, actor.TenantID, id, actor.UserID, input.Name, input.Description, input.Kind); err != nil {
			return Project{}, err
		}
		if input.Kind == "empty" || input.Kind == "target_only" {
			manifestID := NewID("rev")
			manifestDigest := sha256.Sum256([]byte("[]"))
			if _, err := tx.Exec(ctx, `INSERT INTO project_revision_manifests(tenant_id,project_id,id,items,manifest_digest)
				VALUES ($1,$2,$3,'[]',$4)`, actor.TenantID, id, manifestID, hex.EncodeToString(manifestDigest[:])); err != nil {
				return Project{}, err
			}
			if _, err := tx.Exec(ctx, `UPDATE projects SET current_revision_id=$3 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id, manifestID); err != nil {
				return Project{}, err
			}
			identityHash := sha256.Sum256([]byte(manifestID))
			if _, err := tx.Exec(ctx, `INSERT INTO project_identities(tenant_id,project_id,id,kind,issuer_namespace,issuer_instance,identity_key_hash,evidence_ref)
				VALUES ($1,$2,$3,'platform_manifest','runisle','registry',$4,$5)`, actor.TenantID, id, NewID("identity"), identityHash[:], manifestID); err != nil {
				return Project{}, err
			}
		}
		if err := record(ctx, tx, cmd, &id, nil, "project.create", id, "active"); err != nil {
			return Project{}, err
		}
		return scanProject(tx.QueryRow(ctx, `SELECT `+projectFields+` FROM projects p WHERE p.tenant_id=$1 AND p.id=$2`, actor.TenantID, id))
	})
}

func (s *Service) UpdateProject(ctx context.Context, cmd Command, id string, version int, name, description *string) (Project, error) {
	if !ValidID(id) || (name == nil && description == nil) || (name != nil && !validName(*name, 256)) ||
		(description != nil && (utf8.RuneCountInString(*description) > 16384 || strings.ContainsRune(*description, 0))) {
		return Project{}, Invalid("Invalid project update.")
	}
	return mutate(ctx, s, cmd, "project.update", []any{id, version, name, description}, func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, id)
	}, func(tx pgx.Tx, actor Actor) (Project, error) {
		project, err := scanProject(tx.QueryRow(ctx, `UPDATE projects p SET name=COALESCE($4,p.name),description=COALESCE($5,p.description),
			version=version+1,updated_at=now() WHERE p.tenant_id=$1 AND p.id=$2 AND p.version=$3 RETURNING `+projectFields,
			actor.TenantID, id, version, name, description))
		if err != nil {
			var domainError *Error
			if errors.As(err, &domainError) && domainError.Code == "NOT_FOUND" {
				return Project{}, StaleVersion()
			}
			return Project{}, err
		}
		return project, record(ctx, tx, cmd, &id, nil, "project.update", id, project.State)
	})
}

func (s *Service) RevokeProjectIdentity(ctx context.Context, cmd Command, projectID, identityID string, version int) (Project, error) {
	if !ValidID(projectID) || !ValidID(identityID) {
		return Project{}, Invalid("Invalid project or identity ID.")
	}
	return mutate(ctx, s, cmd, "project.identity.revoke", []any{projectID, identityID, version}, func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, projectID)
	}, func(tx pgx.Tx, actor Actor) (Project, error) {
		var matches bool
		if err := tx.QueryRow(ctx, `SELECT version=$3 FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, projectID, version).Scan(&matches); err != nil {
			return Project{}, err
		}
		if !matches {
			return Project{}, StaleVersion()
		}
		tag, err := tx.Exec(ctx, `UPDATE project_identities SET revoked_at=now(),version=version+1
			WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND revoked_at IS NULL`, actor.TenantID, projectID, identityID)
		if err != nil {
			return Project{}, err
		}
		if tag.RowsAffected() == 0 {
			return Project{}, NotFound()
		}
		project, err := scanProject(tx.QueryRow(ctx, `UPDATE projects p SET version=version+1,updated_at=now() WHERE tenant_id=$1 AND id=$2 RETURNING `+projectFields,
			actor.TenantID, projectID))
		if err != nil {
			return Project{}, err
		}
		return project, record(ctx, tx, cmd, &projectID, nil, "project.identity.revoke", identityID, "revoked")
	})
}
