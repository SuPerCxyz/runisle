package platform

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Explicit grants do not supersede tenant-wide restrictions or grant
// access to private workspaces, secrets, or administrator-only runtimes.
type ProjectMember struct {
	UserID     string `json:"user_id"`
	Role       string `json:"role"`
	TenantRole string `json:"tenant_role"`
	Disabled   bool   `json:"disabled"`
}

type ProjectAccess struct {
	ProjectID string          `json:"project_id"`
	Version   int             `json:"version"`
	State     string          `json:"state"`
	Role      string          `json:"role"`
	CanWrite  bool            `json:"can_write"`
	CanManage bool            `json:"can_manage"`
	OwnerID   string          `json:"owner_id,omitempty"`
	Items     []ProjectMember `json:"items"`
	Next      *string         `json:"next_cursor"`
}

type ProjectGrantReceipt struct {
	ProjectID string `json:"project_id"`
	UserID    string `json:"user_id"`
	Version   int    `json:"version"`
	Role      string `json:"role"`
}

func readProjectAccess(ctx context.Context, tx pgx.Tx, actor Actor, id string) (ProjectAccess, error) {
	var owner string
	view := ProjectAccess{ProjectID: id, Items: []ProjectMember{}, Role: "viewer"}
	err := tx.QueryRow(ctx, `SELECT p.owner_id,p.version,p.state,`+writeProjectPermission+`
 FROM projects p WHERE p.tenant_id=$1 AND p.id=$4 AND `+readProjectPermission,
		actor.TenantID, actor.UserID, actor.Role, id).Scan(&owner, &view.Version, &view.State, &view.CanWrite)
	if err != nil {
		return ProjectAccess{}, visibleError(err)
	}
	switch {
	case actor.Role == "admin":
		view.Role = "admin"
	case actor.Role == "member" && owner == actor.UserID:
		view.Role = "owner"
	case view.CanWrite:
		view.Role = "editor"
	}
	view.CanManage = view.Role == "admin" || view.Role == "owner"
	view.CanWrite = view.CanWrite && view.State == "active"
	if view.CanManage {
		view.OwnerID = owner
	}
	return view, nil
}

func (s *Service) GetProjectAccess(ctx context.Context, caller Actor, id, cursor string, limit int) (ProjectAccess, error) {
	if !ValidID(id) || cursor != "" && !ValidID(cursor) || limit < 1 || limit > 200 {
		return ProjectAccess{}, Invalid("Invalid project access query.")
	}
	var view ProjectAccess
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, caller)
		if err != nil {
			return err
		}
		if err = lockProjectRead(ctx, tx, actor, id); err != nil {
			return err
		}
		view, err = readProjectAccess(ctx, tx, actor, id)
		if err != nil || !view.CanManage {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT pm.user_id,pm.role,m.role,m.revoked_at IS NOT NULL
 FROM project_members pm JOIN tenant_memberships m USING(tenant_id,user_id)
 WHERE pm.tenant_id=$1 AND pm.project_id=$2 AND pm.user_id>$3
 ORDER BY pm.user_id LIMIT $4`, actor.TenantID, id, cursor, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if len(view.Items) == limit {
				view.Next = &view.Items[limit-1].UserID
				break
			}
			var member ProjectMember
			if err := rows.Scan(&member.UserID, &member.Role, &member.TenantRole, &member.Disabled); err != nil {
				return err
			}
			view.Items = append(view.Items, member)
		}
		return rows.Err()
	})
	if err != nil {
		return ProjectAccess{}, err
	}
	return view, nil
}

// A nil role removes the explicit grant. The receipt describes this change
// only. Replaying it never restores a grant or confers present access.
func (s *Service) ChangeProjectMember(ctx context.Context, cmd Command, id, user string, expected int, role *string) (ProjectGrantReceipt, error) {
	if !ValidID(id) || !ValidID(user) || expected < 1 || role != nil && *role != "editor" && *role != "viewer" {
		return ProjectGrantReceipt{}, Invalid("A project member must be a viewer or an editor.")
	}
	change, action := "removed", "project.member.revoke"
	if role != nil {
		change, action = *role, "project.member.set"
	}
	var view ProjectAccess
	var tenantRole string
	var disabled bool
	return mutate(ctx, s, cmd, action, []any{id, user, expected, change}, func(tx pgx.Tx, actor Actor) error {
		// Follow the same membership -> project lock order as tenant/key revocation.
		memberErr := tx.QueryRow(ctx, `SELECT role,revoked_at IS NOT NULL FROM tenant_memberships WHERE tenant_id=$1 AND user_id=$2 FOR SHARE`, actor.TenantID, user).Scan(&tenantRole, &disabled)
		if memberErr != nil && !errors.Is(memberErr, pgx.ErrNoRows) {
			return memberErr
		}
		if err := authorizeProjectWrite(ctx, tx, actor, id); err != nil {
			return err
		}
		var err error
		view, err = readProjectAccess(ctx, tx, actor, id)
		if err != nil {
			return err
		}
		if !view.CanManage {
			return Forbidden()
		}
		if memberErr != nil {
			return NotFound()
		}
		return nil
	}, func(tx pgx.Tx, actor Actor) (ProjectGrantReceipt, error) {
		var out ProjectGrantReceipt
		if expected != view.Version {
			return out, StaleVersion()
		}
		if user == view.OwnerID {
			return out, conflicts("PROJECT_OWNER", "The owner's access cannot be changed as a member.")
		}
		if role == nil {
			tag, err := tx.Exec(ctx, `DELETE FROM project_members WHERE tenant_id=$1 AND project_id=$2 AND user_id=$3`, actor.TenantID, id, user)
			if err != nil {
				return out, err
			}
			if tag.RowsAffected() == 0 {
				return out, NotFound()
			}
		} else {
			if !view.CanWrite {
				return out, conflicts("PROJECT_ARCHIVED", "Archived projects accept removals only.")
			}
			if disabled {
				return out, NotFound()
			}
			if tenantRole == "admin" || tenantRole == "viewer" && change == "editor" {
				return out, conflicts("TENANT_ROLE_CONFLICT", "Check the tenant role before granting project access.")
			}
			tag, err := tx.Exec(ctx, `INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,$4)
 ON CONFLICT(tenant_id,project_id,user_id) DO UPDATE SET role=EXCLUDED.role WHERE project_members.role<>EXCLUDED.role`, actor.TenantID, id, user, change)
			if err != nil {
				return out, err
			}
			// Avoid rotating the credential grant and invalidating Connector identities for an unchanged role.
			if tag.RowsAffected() == 0 {
				return out, conflicts("PROJECT_ROLE_UNCHANGED", "This project role is already assigned.")
			}
		}
		out = ProjectGrantReceipt{ProjectID: id, UserID: user, Role: change}
		// Revoking linked Connector identities may already have advanced the project.
		if err := tx.QueryRow(ctx, `UPDATE projects SET version=version+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2 RETURNING version`, actor.TenantID, id).Scan(&out.Version); err != nil {
			return out, err
		}
		if err := audit(ctx, tx, cmd, action, id+"/"+user, change); err != nil {
			return out, err
		}
		// Other readers of the project event stream must not see the membership directory.
		return out, publish(ctx, tx, actor.TenantID, &id, nil, action, id, "changed")
	})
}
