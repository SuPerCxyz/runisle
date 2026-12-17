-- Keep the declared references even when a proof is missing so the upgrade fails closed.
CREATE TEMP TABLE runisle_test_workspace_candidates ON COMMIT DROP AS
SELECT j.tenant_id,j.project_id,j.run_id,c.component->>'workspace_id' AS workspace_id,
    c.component->>'plan_id' AS plan_id,o.user_id,w.private_owner_id,
    o.id IS NOT NULL AND w.id IS NOT NULL AND p.id IS NOT NULL
        AND coalesce(a.attempt->>'attempt_id','')<>'' AND coalesce(c.component->>'component_key','')<>'' AS proven
FROM test_jobs j
JOIN test_runs r ON (r.tenant_id,r.project_id,r.id)=(j.tenant_id,j.project_id,j.run_id)
LEFT JOIN operations o ON (o.tenant_id,o.project_id,o.id,o.resource_id)=(r.tenant_id,r.project_id,r.operation_id,r.id)
    AND o.kind='test.run'
CROSS JOIN LATERAL jsonb_array_elements(
    CASE WHEN jsonb_typeof(j.result->'attempts')='array' AND j.result->'attempts'<>'[]'::jsonb
        THEN j.result->'attempts' ELSE jsonb_build_array(j.result) END
) AS a(attempt)
CROSS JOIN LATERAL jsonb_array_elements(
    CASE WHEN jsonb_typeof(a.attempt->'component_workspaces')='array' THEN a.attempt->'component_workspaces'
        WHEN a.attempt->'component_workspaces' IS NOT NULL AND a.attempt->'component_workspaces'<>'null'::jsonb
            THEN jsonb_build_array(a.attempt->'component_workspaces')
        ELSE '[]'::jsonb END
) AS c(component)
LEFT JOIN workspaces w ON (w.tenant_id,w.project_id,w.id)=(j.tenant_id,j.project_id,c.component->>'workspace_id')
LEFT JOIN resolved_environment_plans p ON (p.tenant_id,p.project_id,p.id,p.workspace_id)=
    (w.tenant_id,w.project_id,c.component->>'plan_id',w.id)
    AND p.revision_id=r.result->>'project_revision_manifest_id'
    AND w.base_revision_id=p.revision_id AND p.result->>'provider_kind'='native_firecracker'
    AND coalesce(p.result#>>'{environment_context,target_id}','')<>'';

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_temp.runisle_test_workspace_candidates WHERE NOT proven) THEN
        RAISE EXCEPTION 'TestRun workspace provenance could not be verified';
    END IF;
    IF EXISTS (
        SELECT 1 FROM pg_temp.runisle_test_workspace_candidates
        GROUP BY tenant_id,workspace_id HAVING count(*)<>1
    ) OR EXISTS (
        SELECT 1 FROM pg_temp.runisle_test_workspace_candidates
        WHERE private_owner_id IS NOT NULL AND private_owner_id<>user_id
    ) THEN
        RAISE EXCEPTION 'TestRun workspace provenance has conflicting ownership';
    END IF;
    IF EXISTS (
        SELECT 1 FROM runtime_sandboxes b
        WHERE b.parent_test_operation_id IS NOT NULL AND b.workspace_id IS NOT NULL AND NOT EXISTS (
            SELECT 1 FROM pg_temp.runisle_test_workspace_candidates c
            JOIN test_runs r ON (r.tenant_id,r.project_id,r.id)=(c.tenant_id,c.project_id,c.run_id)
            WHERE (c.tenant_id,c.project_id,c.workspace_id,c.plan_id)=
                (b.tenant_id,b.project_id,b.workspace_id,b.environment_plan_id)
                AND r.operation_id=b.parent_test_operation_id
        )
    ) THEN
        RAISE EXCEPTION 'A TestRun sandbox has no matching workspace provenance';
    END IF;
END
$$;

UPDATE workspaces w SET private_owner_id=c.user_id
FROM pg_temp.runisle_test_workspace_candidates c
WHERE (w.tenant_id,w.project_id,w.id)=(c.tenant_id,c.project_id,c.workspace_id)
    AND w.private_owner_id IS NULL;
