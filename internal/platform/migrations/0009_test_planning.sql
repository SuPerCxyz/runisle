CREATE TABLE test_targets (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    state text NOT NULL DEFAULT 'active' CHECK (state IN ('active','archived')),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    current_revision integer NOT NULL DEFAULT 1 CHECK (current_revision > 0),
    PRIMARY KEY (tenant_id,project_id,id),
    UNIQUE (tenant_id,id),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id)
);

CREATE TABLE test_target_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    target_id text NOT NULL,
    revision integer NOT NULL CHECK (revision > 0),
    name text NOT NULL,
    spec jsonb NOT NULL,
    spec_sha256 text NOT NULL CHECK (spec_sha256 ~ '^[a-f0-9]{64}$'),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,project_id,target_id,revision),
    FOREIGN KEY (tenant_id,project_id,target_id) REFERENCES test_targets(tenant_id,project_id,id)
);
ALTER TABLE test_targets ADD FOREIGN KEY (tenant_id,project_id,id,current_revision)
    REFERENCES test_target_revisions(tenant_id,project_id,target_id,revision) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE test_suites (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    source_id text NOT NULL,
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    PRIMARY KEY (tenant_id,project_id,id),
    UNIQUE (tenant_id,project_id,id,source_id),
    UNIQUE (tenant_id,project_id,source_id),
    FOREIGN KEY (tenant_id,project_id,source_id) REFERENCES project_sources(tenant_id,project_id,id)
);

CREATE TABLE test_suite_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    suite_id text NOT NULL,
    id text NOT NULL,
    source_id text NOT NULL,
    source_revision_id text NOT NULL,
    project_revision_id text NOT NULL,
    PRIMARY KEY (tenant_id,project_id,suite_id,id),
    UNIQUE (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,suite_id,source_id) REFERENCES test_suites(tenant_id,project_id,id,source_id),
    FOREIGN KEY (tenant_id,project_id,source_id,source_revision_id) REFERENCES source_revisions(tenant_id,project_id,input_id,id),
    FOREIGN KEY (tenant_id,project_id,project_revision_id) REFERENCES project_revision_manifests(tenant_id,project_id,id)
);

ALTER TABLE operations ADD COLUMN result_source_import jsonb;

CREATE TABLE test_plans (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    state text NOT NULL DEFAULT 'active' CHECK (state IN ('active','archived')),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    current_revision_id text NOT NULL,
    PRIMARY KEY (tenant_id,project_id,id),
    UNIQUE (tenant_id,id),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id)
);

CREATE TABLE test_plan_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    plan_id text NOT NULL,
    id text NOT NULL,
    revision_number integer NOT NULL CHECK (revision_number > 0),
    name text NOT NULL,
    spec jsonb NOT NULL,
    spec_sha256 text NOT NULL CHECK (spec_sha256 ~ '^[a-f0-9]{64}$'),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,project_id,plan_id,id),
    UNIQUE (tenant_id,project_id,plan_id,revision_number),
    FOREIGN KEY (tenant_id,project_id,plan_id) REFERENCES test_plans(tenant_id,project_id,id)
);
ALTER TABLE test_plans ADD FOREIGN KEY (tenant_id,project_id,id,current_revision_id)
    REFERENCES test_plan_revisions(tenant_id,project_id,plan_id,id) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE test_matrix_previews (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    plan_id text NOT NULL,
    plan_revision_id text NOT NULL,
    project_revision_id text NOT NULL,
    result jsonb NOT NULL,
    PRIMARY KEY (tenant_id,project_id,id),
    UNIQUE (tenant_id,project_id,id,plan_id),
    FOREIGN KEY (tenant_id,project_id,plan_id,plan_revision_id) REFERENCES test_plan_revisions(tenant_id,project_id,plan_id,id),
    FOREIGN KEY (tenant_id,project_id,project_revision_id) REFERENCES project_revision_manifests(tenant_id,project_id,id)
);

CREATE TABLE test_runs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    preview_id text NOT NULL,
    plan_id text NOT NULL,
    state text NOT NULL CHECK (state IN ('queued','planning','running','cancelling','cancelled','completed','blocked','failed')),
    execution_policy text NOT NULL CHECK (execution_policy IN ('require_all_supported','run_supported_and_report_blocked')),
    result jsonb NOT NULL,
    PRIMARY KEY (tenant_id,project_id,id),
    UNIQUE (tenant_id,id),
    UNIQUE (tenant_id,project_id,preview_id),
    FOREIGN KEY (tenant_id,project_id,preview_id,plan_id) REFERENCES test_matrix_previews(tenant_id,project_id,id,plan_id)
);

CREATE TABLE test_jobs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    run_id text NOT NULL,
    cell_id text NOT NULL,
    position integer NOT NULL CHECK (position >= 0),
    result jsonb NOT NULL,
    PRIMARY KEY (tenant_id,project_id,run_id,cell_id),
    UNIQUE (tenant_id,project_id,run_id,position),
    FOREIGN KEY (tenant_id,project_id,run_id) REFERENCES test_runs(tenant_id,project_id,id)
);

CREATE TABLE test_artifacts (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    run_id text NOT NULL,
    cell_id text NOT NULL,
    id text NOT NULL,
    result jsonb NOT NULL,
    expires_at timestamptz,
    PRIMARY KEY (tenant_id,project_id,run_id,id),
    FOREIGN KEY (tenant_id,project_id,run_id,cell_id) REFERENCES test_jobs(tenant_id,project_id,run_id,cell_id)
);
