CREATE TABLE browser_provider_probes (
    tenant_id text NOT NULL REFERENCES tenants(id),
    provider_id text NOT NULL,
    provider_revision_id text NOT NULL,
    configuration_sha256 text NOT NULL,
    result jsonb NOT NULL,
    PRIMARY KEY (tenant_id,provider_id,provider_revision_id,configuration_sha256)
);

CREATE TABLE test_webdriver_sessions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    run_id text NOT NULL,
    cell_id text NOT NULL,
    attempt_id text NOT NULL,
    provider_id text NOT NULL,
    provider_revision_id text NOT NULL,
    configuration_sha256 text NOT NULL,
    provider_session_id text,
    state text NOT NULL CHECK (state IN ('opening','open','closed','unknown')),
    PRIMARY KEY (tenant_id,project_id,run_id,cell_id,attempt_id),
    FOREIGN KEY (tenant_id,project_id,run_id,cell_id)
        REFERENCES test_jobs(tenant_id,project_id,run_id,cell_id) ON DELETE CASCADE
);
