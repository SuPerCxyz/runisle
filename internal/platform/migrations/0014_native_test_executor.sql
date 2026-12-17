ALTER TABLE test_runs ADD COLUMN operation_id text;
ALTER TABLE test_runs ADD FOREIGN KEY (tenant_id,operation_id) REFERENCES operations(tenant_id,id);
ALTER TABLE test_artifacts ADD COLUMN body bytea CHECK (octet_length(body) <= 1048576);
ALTER TABLE operations ADD COLUMN parent_test_operation_id text;
ALTER TABLE operations ADD COLUMN test_job_id text;
ALTER TABLE operations ADD FOREIGN KEY (tenant_id,parent_test_operation_id) REFERENCES operations(tenant_id,id);
ALTER TABLE operations ADD CHECK ((parent_test_operation_id IS NULL) = (test_job_id IS NULL));
CREATE UNIQUE INDEX test_job_child_operation ON operations(tenant_id,parent_test_operation_id,test_job_id,kind)
    WHERE parent_test_operation_id IS NOT NULL;
ALTER TABLE runtime_sandboxes ADD COLUMN parent_test_operation_id text;
ALTER TABLE runtime_sandboxes ADD FOREIGN KEY (tenant_id,parent_test_operation_id) REFERENCES operations(tenant_id,id);
CREATE INDEX test_artifacts_expiration ON test_artifacts(expires_at) WHERE expires_at IS NOT NULL;
