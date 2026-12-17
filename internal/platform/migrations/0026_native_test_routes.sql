ALTER TABLE operations ADD COLUMN test_component_key text;
ALTER TABLE operations ADD CHECK (test_component_key IS NULL OR parent_test_operation_id IS NOT NULL);
DROP INDEX test_job_child_operation;
CREATE UNIQUE INDEX test_job_child_operation ON operations
    (tenant_id,parent_test_operation_id,test_job_id,kind,COALESCE(test_component_key,''))
    WHERE parent_test_operation_id IS NOT NULL;

CREATE TABLE test_service_bindings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    run_id text NOT NULL,
    cell_id text NOT NULL,
    attempt_id text NOT NULL,
    id text NOT NULL,
    consumer_component text NOT NULL,
    consumer_sandbox_id text NOT NULL,
    consumer_incarnation text NOT NULL,
    consumer_port integer NOT NULL CHECK (consumer_port BETWEEN 1024 AND 65535),
    provider_component text NOT NULL,
    provider_sandbox_id text NOT NULL,
    provider_incarnation text NOT NULL,
    provider_port integer NOT NULL CHECK (provider_port BETWEEN 1024 AND 65535),
    expires_at timestamptz NOT NULL,
    state text NOT NULL CHECK (state IN ('reserved','active','closed','unverified')),
    PRIMARY KEY (tenant_id,project_id,run_id,cell_id,attempt_id,id),
    UNIQUE (tenant_id,project_id,run_id,cell_id,attempt_id,consumer_component,consumer_port),
    CHECK (consumer_component <> provider_component AND consumer_sandbox_id <> provider_sandbox_id),
    FOREIGN KEY (tenant_id,project_id,run_id,cell_id)
        REFERENCES test_jobs(tenant_id,project_id,run_id,cell_id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id,consumer_sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id),
    FOREIGN KEY (tenant_id,provider_sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id)
);
