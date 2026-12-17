ALTER TABLE operations ADD COLUMN test_attempt_id text;
ALTER TABLE operations ADD CHECK (test_attempt_id IS NULL OR parent_test_operation_id IS NOT NULL);

UPDATE operations AS child SET test_attempt_id = job.result->'attempts'->0->>'attempt_id'
FROM test_runs AS run
JOIN test_jobs AS job ON (job.tenant_id,job.project_id,job.run_id)=(run.tenant_id,run.project_id,run.id)
WHERE (child.tenant_id,child.project_id,child.parent_test_operation_id)=(run.tenant_id,run.project_id,run.operation_id)
    AND child.test_job_id = job.result->>'job_id'
    AND child.parent_test_operation_id IS NOT NULL;

DROP INDEX test_job_child_operation;
CREATE UNIQUE INDEX test_job_child_operation ON operations
    (tenant_id,parent_test_operation_id,test_job_id,kind,COALESCE(test_component_key,''),COALESCE(test_attempt_id,''))
    WHERE parent_test_operation_id IS NOT NULL;
