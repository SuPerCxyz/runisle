ALTER TABLE runtime_sandboxes
    ADD COLUMN session_id text,
    ADD COLUMN session_open_operation_id text,
    ADD UNIQUE (tenant_id,session_id,id),
    ADD UNIQUE (tenant_id,session_open_operation_id),
    ADD FOREIGN KEY (tenant_id,session_id,workspace_id)
        REFERENCES session_workspaces(tenant_id,session_id,workspace_id),
    ADD FOREIGN KEY (tenant_id,session_open_operation_id) REFERENCES operations(tenant_id,id),
    ADD CHECK ((session_id IS NULL) = (session_open_operation_id IS NULL)
        AND (session_id IS NULL OR (workspace_id IS NOT NULL AND environment_plan_id IS NOT NULL)));

CREATE INDEX runtime_sandboxes_session_workspace ON runtime_sandboxes (tenant_id,session_id,workspace_id)
    WHERE session_id IS NOT NULL;

ALTER TABLE business_sessions ADD COLUMN sandbox_id text,
    ADD FOREIGN KEY (tenant_id,id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,session_id,id);
