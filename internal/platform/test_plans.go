package platform

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type testComponent struct {
	Key             string               `json:"component_key"`
	Role            string               `json:"role"`
	Scope           EnvironmentScope     `json:"scope"`
	Environment     EnvironmentRequest   `json:"environment_request"`
	StartCommand    json.RawMessage      `json:"start_command"`
	TestCommand     json.RawMessage      `json:"test_command"`
	Suite           *testSuiteRef        `json:"suite"`
	Browser         *testBrowser         `json:"browser_execution"`
	Dependencies    []string             `json:"depends_on"`
	Ports           []int                `json:"expose_ports"`
	ServiceBindings []testServiceBinding `json:"service_bindings"`
	SecretBindings  []json.RawMessage    `json:"secret_env_refs"`
	Readiness       json.RawMessage      `json:"readiness_probe"`
	TargetBinding   *testTargetBinding   `json:"target_binding"`
}

type testTargetBinding struct {
	Env  string `json:"env_name"`
	Kind string `json:"value_kind"`
}

type testServiceBinding struct {
	Env    string `json:"env_name"`
	Key    string `json:"component_key"`
	Port   int    `json:"port"`
	Scheme string `json:"scheme"`
	Value  string `json:"value_kind"`
	Path   string `json:"path,omitempty"`
}

type testBrowserOS struct {
	Family            string `json:"family"`
	VersionConstraint string `json:"version_constraint,omitempty"`
	Architecture      string `json:"architecture,omitempty"`
}

type testBrowserRequest struct {
	Engine  string        `json:"engine"`
	Brand   string        `json:"brand"`
	Version string        `json:"version"`
	Channel string        `json:"channel,omitempty"`
	OS      testBrowserOS `json:"os"`
}

type testBrowser struct {
	Location         string             `json:"location"`
	Framework        string             `json:"framework"`
	Protocol         string             `json:"protocol"`
	ProviderID       string             `json:"provider_id,omitempty"`
	ProviderRevision string             `json:"provider_revision_id,omitempty"`
	Secrets          []string           `json:"credential_secret_refs,omitempty"`
	Request          testBrowserRequest `json:"browser"`
	Context          json.RawMessage    `json:"context,omitempty"`
}

type testPlanSpec struct {
	Suite         testSuiteRef    `json:"suite"`
	Target        string          `json:"target_id"`
	TargetVersion int             `json:"expected_target_version"`
	Components    []testComponent `json:"environments"`
	Matrix        testMatrixSpec  `json:"matrix"`
	Parallelism   int             `json:"parallelism_limit"`
	Timeout       int             `json:"timeout_seconds"`
	FailFast      bool            `json:"fail_fast"`
	Browser       *testBrowser    `json:"browser_execution"`
	Isolation     *struct {
		Mode string `json:"mode"`
	} `json:"test_data_isolation"`
	Artifacts struct {
		Collect string   `json:"collect_on"`
		Kinds   []string `json:"kinds"`
		Retain  int      `json:"retention_seconds"`
	} `json:"artifact_policy"`
	Retry *testRetryPolicy `json:"retry_policy"`
}

type testRetryPolicy struct {
	Attempts  int      `json:"max_platform_attempts"`
	Framework int      `json:"max_framework_retries"`
	On        []string `json:"retry_on"`
}

func (s testPlanSpec) NativeIsolation() bool {
	return s.Isolation != nil && s.Isolation.Mode == "per_attempt_namespace"
}

type testPlan struct {
	ID        string          `json:"test_plan_id"`
	Revision  string          `json:"test_plan_revision_id"`
	ProjectID string          `json:"project_id"`
	Number    int             `json:"revision_number"`
	Name      string          `json:"name"`
	State     string          `json:"state"`
	Spec      json.RawMessage `json:"spec"`
	Digest    string          `json:"spec_sha256"`
	Version   int             `json:"version"`
	CreatedAt time.Time       `json:"created_at"`
}

const testPlanFields = `p.id,r.id,p.project_id,r.revision_number,r.name,p.state,r.spec,r.spec_sha256,p.version,r.created_at`
const testPlanRevisions = ` FROM test_plans p JOIN test_plan_revisions r
	ON (r.tenant_id,r.project_id,r.plan_id)=(p.tenant_id,p.project_id,p.id)`

func scanTestPlan(row pgx.Row) (testPlan, error) {
	var value testPlan
	err := row.Scan(&value.ID, &value.Revision, &value.ProjectID, &value.Number, &value.Name, &value.State,
		&value.Spec, &value.Digest, &value.Version, &value.CreatedAt)
	return value, visibleError(err)
}

func readTestPlan(ctx context.Context, query queryRow, tenant, project, id, revision string) (testPlan, error) {
	return scanTestPlan(query.QueryRow(ctx, `SELECT `+testPlanFields+testPlanRevisions+
		` WHERE p.tenant_id=$1 AND p.project_id=$2 AND p.id=$3 AND r.id=COALESCE(NULLIF($4,''),p.current_revision_id)`,
		tenant, project, id, revision))
}

func listTestPlans(ctx context.Context, query sessionQuery, actor Actor, a environmentArgs) (environmentPage[testPlan], error) {
	limit := a.num("limit", 50)
	rows, err := query.Query(ctx, `SELECT `+testPlanFields+testPlanRevisions+
		` WHERE p.tenant_id=$1 AND p.project_id=$2 AND p.id>$3 AND ($4='' OR p.state=$4) AND r.id=p.current_revision_id
		ORDER BY p.id LIMIT $5`, actor.TenantID, a.text("project_id"), a.text("cursor"), a.text("state"), limit+1)
	if err != nil {
		return environmentPage[testPlan]{}, err
	}
	defer rows.Close()
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (testPlan, error) { return scanTestPlan(row) })
	return environmentPageOf(items, limit, func(item testPlan) string { return item.ID }), err
}

func orderTestComponents(components []testComponent) ([]testComponent, error) {
	byKey := make(map[string]testComponent, len(components))
	keys := make([]string, 0, len(components))
	hasRunner := false
	for _, component := range components {
		if _, exists := byKey[component.Key]; exists || !(EnvironmentContext{Scope: component.Scope, TaskKind: "e2e", Role: component.Role}).valid() {
			return nil, Invalid("Test component keys and scopes must be valid and unique.")
		}
		byKey[component.Key] = component
		keys = append(keys, component.Key)
		hasRunner = hasRunner || (component.Role == "test_runner" && len(component.TestCommand) > 0)
	}
	if !hasRunner {
		return nil, Invalid("A test plan requires a runner with a test command.")
	}
	slices.Sort(keys)
	visited := make(map[string]bool, len(components))
	active := make(map[string]bool, len(components))
	ordered := make([]testComponent, 0, len(components))
	var visit func(string) error
	visit = func(key string) error {
		if visited[key] {
			return nil
		}
		c, exists := byKey[key]
		if !exists || active[key] {
			return Invalid("The test component graph contains a missing dependency or cycle.")
		}
		active[key] = true
		dependencies := append([]string{}, c.Dependencies...)
		slices.Sort(dependencies)
		for _, dependency := range dependencies {
			if err := visit(dependency); err != nil {
				return err
			}
		}
		delete(active, key)
		visited[key] = true
		ordered = append(ordered, c)
		return nil
	}
	for _, key := range keys {
		if err := visit(key); err != nil {
			return nil, err
		}
	}
	for _, c := range ordered {
		env := make(map[string]bool, len(c.ServiceBindings))
		for _, binding := range c.ServiceBindings {
			if env[binding.Env] || !slices.Contains(c.Dependencies, binding.Key) || !slices.Contains(byKey[binding.Key].Ports, binding.Port) {
				return nil, Invalid("Each service binding must use a unique variable and a declared port on a dependency.")
			}
			env[binding.Env] = true
		}
	}
	return ordered, nil
}

func fixedTestTarget(ctx context.Context, q queryRow, tenant, project, id string, version int) (testTarget, error) {
	target, err := readTestTarget(ctx, q, tenant, project, id)
	if err != nil {
		return target, err
	}
	if target.State != "active" || target.Version != version {
		return target, conflicts("ENVIRONMENT_REVALIDATION_REQUIRED", "A selected target was changed or archived. Review its current configuration.")
	}
	return target, nil
}

func (s *Service) validateTestPlan(ctx context.Context, tx pgx.Tx, tenant, project string, spec testPlanSpec) error {
	if _, err := orderTestComponents(spec.Components); err != nil {
		return err
	}
	if _, err := matrixAxes(spec.Matrix, spec.Components); err != nil {
		return err
	}
	target, err := fixedTestTarget(ctx, tx, tenant, project, spec.Target, spec.TargetVersion)
	if err != nil {
		return err
	}
	if err := validateTestTargetComponent(target, spec.Components); err != nil {
		return err
	}
	if err := s.verifyTestSuite(ctx, tx, tenant, project, spec.Suite); err != nil {
		return err
	}
	for _, component := range spec.Components {
		if component.Suite != nil && *component.Suite != spec.Suite {
			if err := s.verifyTestSuite(ctx, tx, tenant, project, *component.Suite); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateTestTargetComponent(target testTarget, components []testComponent) error {
	if target.Spec.Kind == "sandbox_service" && !slices.ContainsFunc(components, func(c testComponent) bool {
		return c.Key == target.Spec.ComponentKey && (c.Role == "app_under_test" || len(components) == 1 && c.Role == "test_runner") &&
			len(c.StartCommand) > 0 && len(c.Ports) > 0
	}) {
		return Invalid("A sandbox target requires a declared application component with a start command and an exposed port.")
	}
	return nil
}

func (s *Service) changeTestPlan(ctx context.Context, cmd Command, action string, a environmentArgs) (testPlan, error) {
	project, id, name := a.text("project_id"), a.text("test_plan_id"), a.text("name")
	create, archive := action == "test_plan_create", action == "test_plan_archive"
	version, raw := a.num("expected_version", 0), a.raw("spec")
	if (create || name != "") && !validName(name, 256) {
		return testPlan{}, Invalid("Invalid test plan name.")
	}
	return mutate(ctx, s, cmd, action, a.businessFields(), func(tx pgx.Tx, actor Actor) error {
		return authorizeProjectWrite(ctx, tx, actor, project)
	}, func(tx pgx.Tx, actor Actor) (testPlan, error) {
		if err := activeTestProject(ctx, tx, actor, project); err != nil {
			return testPlan{}, err
		}
		number, revision := 1, NewID("test-plan-rev")
		if create {
			if version != 0 {
				return testPlan{}, StaleVersion()
			}
			id = NewID("test-plan")
			if _, err := tx.Exec(ctx, `INSERT INTO test_plans(tenant_id,project_id,id,current_revision_id) VALUES($1,$2,$3,$4)`,
				actor.TenantID, project, id, revision); err != nil {
				return testPlan{}, err
			}
		} else {
			current, err := readTestPlan(ctx, tx, actor.TenantID, project, id, "")
			if err != nil {
				return testPlan{}, err
			}
			if current.Version != version {
				return testPlan{}, StaleVersion()
			}
			if current.State != "active" {
				return testPlan{}, conflicts("INVALID_STATE", "Only an active test plan can be updated or archived.")
			}
			if name == "" {
				name = current.Name
			}
			number = current.Number + 1
			if archive {
				revision = current.Revision
			}
		}
		if !archive {
			var spec testPlanSpec
			if err := json.Unmarshal(raw, &spec); err != nil {
				return testPlan{}, Invalid("Invalid test plan specification.")
			}
			if err := s.validateTestPlan(ctx, tx, actor.TenantID, project, spec); err != nil {
				return testPlan{}, err
			}
			digest, err := contentDigest(a["spec"])
			if err != nil {
				return testPlan{}, err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO test_plan_revisions(tenant_id,project_id,plan_id,id,revision_number,name,spec,spec_sha256)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, actor.TenantID, project, id, revision, number, name, raw, digest); err != nil {
				return testPlan{}, err
			}
		}
		if !create {
			tag, err := tx.Exec(ctx, `UPDATE test_plans SET current_revision_id=$5,version=version+1,
				state=CASE WHEN $6 THEN 'archived' ELSE state END
				WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND version=$4`, actor.TenantID, project, id, version, revision, archive)
			if err != nil {
				return testPlan{}, err
			}
			if tag.RowsAffected() != 1 {
				return testPlan{}, StaleVersion()
			}
		}
		result, err := readTestPlan(ctx, tx, actor.TenantID, project, id, revision)
		if err != nil {
			return result, err
		}
		return result, record(ctx, tx, cmd, &project, nil, action, id, result.State)
	})
}
