package platform

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type testTargetSpec struct {
	Kind          string   `json:"kind"`
	BaseURL       string   `json:"base_url,omitempty"`
	Origins       []string `json:"allowed_origins"`
	Secrets       []string `json:"credential_secret_refs"`
	NetworkPolicy string   `json:"network_policy_id"`
	OwnershipRef  string   `json:"ownership_proof_ref,omitempty"`
	HealthPath    string   `json:"health_path,omitempty"`
	ComponentKey  string   `json:"service_component_key,omitempty"`
}

type testTarget struct {
	ID           string         `json:"target_id"`
	ProjectID    string         `json:"project_id"`
	Name         string         `json:"name"`
	Spec         testTargetSpec `json:"spec"`
	Digest       string         `json:"spec_sha256"`
	State        string         `json:"state"`
	Verification string         `json:"verification_state"`
	Version      int            `json:"version"`
	CreatedAt    time.Time      `json:"created_at"`
}

const testTargetFields = `t.id,t.project_id,r.name,r.spec,r.spec_sha256,t.state,t.version,r.created_at`
const testTargetRevisions = ` FROM test_targets t JOIN test_target_revisions r
	ON (r.tenant_id,r.project_id,r.target_id,r.revision)=(t.tenant_id,t.project_id,t.id,t.current_revision)`

func scanTestTarget(row pgx.Row) (testTarget, error) {
	value := testTarget{Verification: "unverified"}
	err := row.Scan(&value.ID, &value.ProjectID, &value.Name, &value.Spec, &value.Digest, &value.State, &value.Version, &value.CreatedAt)
	return value, visibleError(err)
}

func readTestTarget(ctx context.Context, query queryRow, tenant, project, id string) (testTarget, error) {
	return scanTestTarget(query.QueryRow(ctx, `SELECT `+testTargetFields+testTargetRevisions+
		` WHERE t.tenant_id=$1 AND t.project_id=$2 AND t.id=$3`, tenant, project, id))
}

func listTestTargets(ctx context.Context, query sessionQuery, actor Actor, a environmentArgs) (environmentPage[testTarget], error) {
	limit := a.num("limit", 50)
	rows, err := query.Query(ctx, `SELECT `+testTargetFields+testTargetRevisions+
		` WHERE t.tenant_id=$1 AND t.project_id=$2 AND t.id>$3 AND ($4='' OR t.state=$4)
		ORDER BY t.id LIMIT $5`, actor.TenantID, a.text("project_id"), a.text("cursor"), a.text("state"), limit+1)
	if err != nil {
		return environmentPage[testTarget]{}, err
	}
	defer rows.Close()
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (testTarget, error) { return scanTestTarget(row) })
	return environmentPageOf(items, limit, func(item testTarget) string { return item.ID }), err
}

func testURLOrigin(raw string, originOnly bool) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || strings.ContainsAny(raw, "\\\r\n\t ?#") || u.User != nil || u.Opaque != "" ||
		(u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") ||
		strings.Contains(u.Host, "%") || strings.ContainsAny(u.Path, "\\\x00\r\n") ||
		(originOnly && u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return "", Invalid("A test URL must be HTTP(S) without credentials, query or fragment. Allowed origins cannot contain a path.")
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return "", Invalid("A test URL has an invalid port.")
		}
		port = strconv.FormatUint(n, 10)
	} else if u.Scheme == "https" {
		port = "443"
	} else {
		port = "80"
	}
	return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port), nil
}

func validateTestTarget(spec testTargetSpec) error {
	allowed := make(map[string]bool, len(spec.Origins))
	for _, raw := range spec.Origins {
		key, err := testURLOrigin(raw, true)
		if err != nil {
			return err
		}
		if allowed[key] {
			return Invalid("Allowed origins must be unique.")
		}
		allowed[key] = true
	}
	if spec.Kind == "external_url" {
		key, err := testURLOrigin(spec.BaseURL, false)
		if err != nil {
			return err
		}
		if !allowed[key] {
			return Invalid("The target URL's origin must be explicitly allowed.")
		}
	}
	if spec.HealthPath != "" {
		decoded, err := url.PathUnescape(spec.HealthPath)
		if err != nil || !strings.HasPrefix(decoded, "/") || strings.HasPrefix(decoded, "//") || strings.ContainsAny(decoded, "\\?#\x00\r\n") {
			return Invalid("The target health probe must use an origin-relative path.")
		}
	}
	return nil
}

func (s *Service) changeTestTarget(ctx context.Context, cmd Command, name string, a environmentArgs) (testTarget, error) {
	project, id, title := a.text("project_id"), a.text("target_id"), a.text("name")
	create, archive := name == "test_target_create", name == "test_target_archive"
	var spec testTargetSpec
	var err error
	if (create || title != "") && !validName(title, 256) {
		return testTarget{}, Invalid("Invalid test target name.")
	}
	if !archive {
		spec, err = environmentDecode[testTargetSpec](a, "spec")
		if err == nil {
			err = validateTestTarget(spec)
		}
		if err != nil {
			return testTarget{}, err
		}
	}
	version := a.num("expected_version", 0)
	return mutate(ctx, s, cmd, name, a.businessFields(), func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (testTarget, error) {
		if err := activeTestProject(ctx, tx, actor, project); err != nil {
			return testTarget{}, err
		}
		if create {
			if version != 0 {
				return testTarget{}, StaleVersion()
			}
			id = NewID("target")
			if _, err := tx.Exec(ctx, `INSERT INTO test_targets(tenant_id,project_id,id) VALUES($1,$2,$3)`, actor.TenantID, project, id); err != nil {
				return testTarget{}, err
			}
		} else {
			current, err := readTestTarget(ctx, tx, actor.TenantID, project, id)
			if err != nil {
				return testTarget{}, err
			}
			if current.Version != version {
				return testTarget{}, StaleVersion()
			}
			if current.State != "active" {
				return testTarget{}, conflicts("INVALID_STATE", "Only an active test target can be updated or archived.")
			}
			if title == "" {
				title = current.Name
			}
		}
		if !archive {
			digest, err := contentDigest(spec)
			if err != nil {
				return testTarget{}, err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO test_target_revisions(tenant_id,project_id,target_id,revision,name,spec,spec_sha256)
				VALUES($1,$2,$3,$4,$5,$6,$7)`, actor.TenantID, project, id, version+1, title, spec, digest); err != nil {
				return testTarget{}, err
			}
		}
		if !create {
			tag, err := tx.Exec(ctx, `UPDATE test_targets SET version=version+1,
				state=CASE WHEN $5 THEN 'archived' ELSE state END,
				current_revision=CASE WHEN $5 THEN current_revision ELSE version+1 END
				WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND version=$4`, actor.TenantID, project, id, version, archive)
			if err != nil {
				return testTarget{}, err
			}
			if tag.RowsAffected() != 1 {
				return testTarget{}, StaleVersion()
			}
		}
		result, err := readTestTarget(ctx, tx, actor.TenantID, project, id)
		if err != nil {
			return result, err
		}
		return result, record(ctx, tx, cmd, &project, nil, name, id, result.State)
	})
}

func activeTestProject(ctx context.Context, query queryRow, actor Actor, project string) error {
	var state string
	if err := query.QueryRow(ctx, `SELECT state FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, project).Scan(&state); err != nil {
		return visibleError(err)
	}
	if state != "active" {
		return conflicts("INVALID_STATE", fmt.Sprintf("A test operation requires an active project. Current state is %s.", state))
	}
	return nil
}
