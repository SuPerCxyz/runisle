package platform

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

type environmentProfile struct {
	ID          string          `json:"profile_id"`
	RevisionID  string          `json:"profile_revision_id"`
	Number      int             `json:"revision_number"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	State       string          `json:"state"`
	Spec        json.RawMessage `json:"spec"`
	Digest      string          `json:"spec_sha256"`
	Version     int             `json:"version"`
	CreatedAt   time.Time       `json:"created_at"`
	CreatedBy   string          `json:"created_by"`
}

type environmentProfileSpec struct {
	Selection struct {
		Mode     string `json:"mode"`
		Template string `json:"template_revision_id,omitempty"`
	} `json:"selection"`
	Runtimes             []string                     `json:"runtime_instance_ids"`
	Platform             EnvironmentPlatform          `json:"platform"`
	Requirements         []EnvironmentToolRequirement `json:"tool_requirements"`
	Capabilities         []string                     `json:"required_capabilities"`
	InjectionProfiles    []json.RawMessage            `json:"injection_profile_refs,omitempty"`
	Secrets              []string                     `json:"secret_refs"`
	Resources            map[string]int               `json:"resource_limits"`
	Network              string                       `json:"network_policy_id"`
	WorkingDirectory     string                       `json:"working_directory"`
	PackageInstallPolicy string                       `json:"package_install_policy"`
	Fallback             string                       `json:"fallback_policy"`
	Browser              json.RawMessage              `json:"browser_execution"`
}

const profileFields = `p.id,r.id,r.revision_number,r.name,r.description,p.state,r.spec,r.spec_sha256,p.version,r.created_at,r.created_by`

func scanEnvironmentProfile(row pgx.Row) (environmentProfile, error) {
	var profile environmentProfile
	err := row.Scan(&profile.ID, &profile.RevisionID, &profile.Number, &profile.Name, &profile.Description, &profile.State,
		&profile.Spec, &profile.Digest, &profile.Version, &profile.CreatedAt, &profile.CreatedBy)
	return profile, visibleError(err)
}

func readEnvironmentProfile(ctx context.Context, query queryRow, actor Actor, profile, revision string, lock string) (environmentProfile, error) {
	return scanEnvironmentProfile(query.QueryRow(ctx, `SELECT `+profileFields+
		` FROM environment_profiles p JOIN environment_profile_revisions r ON (r.tenant_id,r.profile_id)=(p.tenant_id,p.id)
		WHERE p.tenant_id=$1 AND p.id=$2 AND r.id=COALESCE(NULLIF($3,''),p.current_revision_id)`+lock, actor.TenantID, profile, revision))
}

func listEnvironmentProfiles(ctx context.Context, query sessionQuery, actor Actor, a environmentArgs) (environmentPage[environmentProfile], error) {
	if project := a.text("project_id"); project != "" {
		if err := readEnvironmentProject(ctx, query, actor, project); err != nil {
			return environmentPage[environmentProfile]{}, err
		}
	}
	limit := a.num("limit", 50)
	items := make([]environmentProfile, 0, limit)
	rows, err := query.Query(ctx, `SELECT `+profileFields+` FROM environment_profiles p JOIN environment_profile_revisions r
		ON (r.tenant_id,r.profile_id,r.id)=(p.tenant_id,p.id,p.current_revision_id)
		WHERE p.tenant_id=$1 AND p.id>$2 AND ($3='' OR p.state=$3) AND ($4='' OR EXISTS(
		SELECT 1 FROM project_environment_bindings b WHERE b.tenant_id=p.tenant_id AND b.project_id=$4 AND b.profile_id=p.id AND b.state='active'))
		ORDER BY p.id LIMIT $5`, actor.TenantID, a.text("cursor"), a.text("state"), a.text("project_id"), limit+1)
	if err != nil {
		return environmentPage[environmentProfile]{}, err
	}
	defer rows.Close()
	for rows.Next() {
		profile, err := scanEnvironmentProfile(rows)
		if err != nil {
			return environmentPage[environmentProfile]{}, err
		}
		items = append(items, profile)
	}
	return environmentPageOf(items, limit, func(item environmentProfile) string { return item.ID }), rows.Err()
}

func (s *Service) changeEnvironmentProfile(ctx context.Context, cmd Command, action string, a environmentArgs) (environmentProfile, error) {
	id, name, spec, version := a.text("profile_id"), a.text("name"), a.raw("spec"), a.num("expected_version", 0)
	if action == "create" && (!validName(name, 256) || version != 0) {
		return environmentProfile{}, Invalid("A new profile requires a name and an initial version.")
	}
	if name != "" && !validName(name, 256) {
		return environmentProfile{}, Invalid("Invalid profile name.")
	}
	return mutate(ctx, s, cmd, "environment.profile."+action, []any{id, name, a.text("description"), spec, version, a.text("reason")}, sessionWriter,
		func(tx pgx.Tx, actor Actor) (environmentProfile, error) {
			var result environmentProfile
			if action == "create" {
				result.ID, result.RevisionID, result.Number = NewID("profile"), NewID("profile-rev"), 1
				if _, err := tx.Exec(ctx, `INSERT INTO environment_profiles(tenant_id,id,current_revision_id) VALUES($1,$2,$3)`,
					actor.TenantID, result.ID, result.RevisionID); err != nil {
					return environmentProfile{}, err
				}
			} else {
				current, err := readEnvironmentProfile(ctx, tx, actor, id, "", " FOR UPDATE OF p")
				if err != nil {
					return environmentProfile{}, err
				}
				if current.Version != version {
					return environmentProfile{}, StaleVersion()
				}
				if current.State != "active" {
					return environmentProfile{}, conflicts("PROFILE_ARCHIVED", "The environment profile is archived.")
				}
				result = current
			}
			if action == "archive" {
				if _, err := tx.Exec(ctx, `UPDATE environment_profiles SET state='archived',version=version+1 WHERE tenant_id=$1 AND id=$2`,
					actor.TenantID, result.ID); err != nil {
					return environmentProfile{}, err
				}
			} else {
				var rules environmentProfileSpec
				if err := json.Unmarshal(spec, &rules); err != nil {
					return environmentProfile{}, Invalid("The environment profile specification is invalid.")
				}
				if len(rules.InjectionProfiles) > 0 {
					return environmentProfile{}, Unsupported("Required environment injection is not configured. No revision was saved.")
				}
				if rules.Selection.Template != "" {
					if err := lockNewVMReference(ctx, tx, actor.TenantID, rules.Selection.Template); err != nil {
						return environmentProfile{}, err
					}
					if _, err := readEnvironmentImage(ctx, tx, actor, "", rules.Selection.Template); err != nil {
						return environmentProfile{}, err
					}
				}
				if rules.WorkingDirectory != "" && rules.WorkingDirectory != "." && !validManifestPath(rules.WorkingDirectory) {
					return environmentProfile{}, Invalid("The working directory must be inside the selected workspace.")
				}
				if action == "update" {
					result.RevisionID, result.Number = NewID("profile-rev"), result.Number+1
				}
				if name != "" {
					result.Name = name
				}
				if _, supplied := a["description"]; supplied {
					result.Description = a.text("description")
				}
				var normalized any
				if err := json.Unmarshal(spec, &normalized); err != nil {
					return environmentProfile{}, err
				}
				digest, err := contentDigest(normalized)
				if err != nil {
					return environmentProfile{}, err
				}
				if _, err := tx.Exec(ctx, `INSERT INTO environment_profile_revisions(tenant_id,profile_id,id,revision_number,name,description,spec,spec_sha256,created_by)
					VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, actor.TenantID, result.ID, result.RevisionID, result.Number,
					result.Name, result.Description, spec, digest, actor.UserID); err != nil {
					return environmentProfile{}, err
				}
				if action == "update" {
					if _, err := tx.Exec(ctx, `UPDATE environment_profiles SET current_revision_id=$3,version=version+1 WHERE tenant_id=$1 AND id=$2`,
						actor.TenantID, result.ID, result.RevisionID); err != nil {
						return environmentProfile{}, err
					}
				}
			}
			final, err := readEnvironmentProfile(ctx, tx, actor, result.ID, "", "")
			if err != nil {
				return environmentProfile{}, err
			}
			return final, record(ctx, tx, cmd, nil, nil, "environment.profile."+action, final.ID, final.State)
		})
}

func readEnvironmentProject(ctx context.Context, query queryRow, actor Actor, id string) error {
	var visible string
	err := query.QueryRow(ctx, `SELECT p.id FROM projects p WHERE p.tenant_id=$1 AND p.state<>'deleted'
		AND p.id=$4 AND `+readProjectPermission, actor.TenantID, actor.UserID, actor.Role, id).Scan(&visible)
	return visibleError(err)
}
