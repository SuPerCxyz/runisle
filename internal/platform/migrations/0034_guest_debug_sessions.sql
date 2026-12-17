ALTER TABLE runtime_sandboxes ADD COLUMN guest_debug_adapters text[] NOT NULL DEFAULT '{}';

CREATE TABLE runtime_debug_sessions (
    tenant_id text NOT NULL,
    id text NOT NULL,
    sandbox_id text NOT NULL,
    workspace_id text NOT NULL,
    owner_id text NOT NULL,
    incarnation_id text NOT NULL,
    ownership_generation bigint NOT NULL,
    workspace_lease_id text NOT NULL,
    workspace_lease_epoch bigint NOT NULL,
    adapter text NOT NULL CHECK (adapter IN ('delve','debugpy')),
    deadline_at timestamptz NOT NULL,
    state text NOT NULL DEFAULT 'starting' CHECK (state IN ('starting','running','paused','stopped','failed')),
    last_event text NOT NULL DEFAULT 'starting',
    stop_operation_id text,
    launch_error_code text,
    launch_error_status integer,
    CHECK ((launch_error_code IS NULL AND launch_error_status IS NULL) OR
           (launch_error_code IS NOT NULL AND launch_error_status IS NOT NULL AND launch_error_status BETWEEN 400 AND 599)),
    PRIMARY KEY (tenant_id,id),
    FOREIGN KEY (tenant_id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id),
    FOREIGN KEY (tenant_id,workspace_id) REFERENCES workspaces(tenant_id,id),
    FOREIGN KEY (tenant_id,owner_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY (tenant_id,stop_operation_id) REFERENCES operations(tenant_id,id)
);

CREATE UNIQUE INDEX runtime_debug_active_session ON runtime_debug_sessions(tenant_id,sandbox_id,incarnation_id)
    WHERE state IN ('starting','running','paused');
