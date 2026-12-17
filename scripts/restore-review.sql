-- Read one snapshot. Only stable IDs and access decisions enter the local
-- operator's inventory. Exclude payloads, storage paths, key hashes and URLs.
WITH inventory AS (
    SELECT 'member' AS kind, tenant_id, user_id AS id,
        jsonb_build_array(role, version, revoked_at) AS detail, false AS blocked FROM tenant_memberships
    UNION ALL
    SELECT 'api_key',tenant_id,id,jsonb_build_array(user_id,expires_at,revoked_at),false FROM api_keys
    UNION ALL
    SELECT 'project',tenant_id,id,jsonb_build_array(owner_id,state,version),false FROM projects
    UNION ALL
    SELECT 'project_member',tenant_id,project_id,jsonb_build_array(user_id,role,secret_grant_id),false FROM project_members
    UNION ALL
    SELECT 'secret_ref',tenant_id,id,jsonb_build_array(version,revoked_at),false FROM secret_refs
    UNION ALL
    SELECT 'repository_secret',tenant_id,ref_id,jsonb_build_array(project_id,user_id,version,purpose,expires_at),false
        FROM repository_secret_versions WHERE closed_at IS NULL
    UNION ALL
    SELECT 'issuer',tenant_id,id,jsonb_build_array(version,expires_at,revoked_at),false FROM application_issuers
    UNION ALL
    SELECT 'project_identity',tenant_id,id,jsonb_build_array(project_id,kind,version,expires_at,revoked_at),false
        FROM project_identities
    UNION ALL
    SELECT 'repository_alias',tenant_id,id,jsonb_build_array(project_id,repository_id,identity_id,source,expires_at,conflict_at),false
        FROM repository_aliases WHERE superseded_at IS NULL
    UNION ALL
    SELECT 'repository_push',tenant_id,operation_id,jsonb_build_array(project_id,state),true
        FROM repository_pushes WHERE state IN ('queued','dispatched','unknown')
    UNION ALL
    SELECT 'webdriver',tenant_id,attempt_id,jsonb_build_array(project_id,run_id,state),true
        FROM test_webdriver_sessions WHERE state<>'closed'
    UNION ALL
    SELECT 'execution',tenant_id,id,jsonb_build_array(sandbox_id,state),true
        FROM runtime_executions WHERE state IN ('pending','running')
    UNION ALL
    SELECT 'terminal',tenant_id,id,jsonb_build_array(sandbox_id,owner_id),true FROM runtime_ptys WHERE closed_at IS NULL
    UNION ALL
    SELECT 'debug',tenant_id,id,jsonb_build_array(sandbox_id,owner_id,state),true FROM runtime_debug_sessions
        WHERE state IN ('starting','running','paused')
    UNION ALL
    SELECT 'workspace_lease',tenant_id,id,jsonb_build_array(project_id,writer_id,writer_epoch,writer_expires_at),
        writer_expires_at>statement_timestamp() FROM workspaces WHERE writer_id IS NOT NULL
    UNION ALL
    SELECT 'session',tenant_id,id,jsonb_build_array(principal_id,version),false FROM business_sessions WHERE state='active'
    UNION ALL
    SELECT 'operation',tenant_id,id,jsonb_build_array(kind,status,version,user_id),true FROM operations
        WHERE status IN ('pending','running','cancel_requested')
    UNION ALL
    SELECT 'sandbox',tenant_id,id,jsonb_build_array(state,desired_state,runtime_instance_id),true FROM runtime_sandboxes
        WHERE state NOT IN ('DELETED','KILLED','STOPPED')
    UNION ALL
    SELECT 'volume',tenant_id,volume_id,jsonb_build_array(state,holder_host_id,writer_epoch),state<>'offline' FROM volume_attachments
    UNION ALL
    SELECT 'approval',tenant_id,id,jsonb_build_array(action,user_id,expires_at),true FROM operation_policy_grants
        WHERE revoked_at IS NULL AND used_at IS NULL AND expires_at>statement_timestamp()
    UNION ALL
    SELECT 'purge',tenant_id,project_id,jsonb_build_array(outcome,operation_id,purge_after),true FROM project_retention_actions
        WHERE outcome='scheduled'
    UNION ALL
    SELECT 'preview',tenant_id,id,jsonb_build_array(sandbox_id,expires_at),true FROM runtime_port_mappings
        WHERE revoked_at IS NULL AND expires_at>statement_timestamp()
)
SELECT jsonb_build_object('kind',kind,'tenant_id',tenant_id,'id',id,'detail',detail,'blocked',blocked)
FROM inventory ORDER BY kind COLLATE "C",tenant_id COLLATE "C",id COLLATE "C",detail;
