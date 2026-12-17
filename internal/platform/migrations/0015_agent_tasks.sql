ALTER TABLE workspaces ADD COLUMN private_owner_id text,
    ADD FOREIGN KEY (tenant_id,private_owner_id) REFERENCES tenant_memberships(tenant_id,user_id);

CREATE TABLE agent_tasks (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    owner_id text NOT NULL,
    session_id text NOT NULL,
    base_revision_id text NOT NULL,
    goal text NOT NULL CHECK (length(goal) BETWEEN 1 AND 16384),
    parallelism integer NOT NULL CHECK (parallelism BETWEEN 1 AND 32),
    environment_context jsonb NOT NULL,
    environment_request jsonb NOT NULL,
    state text NOT NULL CHECK (state IN ('pending','running','blocked','succeeded','failed','cancel_requested','cancelled')),
    cancellation_operation_id text,
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,id),
    UNIQUE (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id),
    FOREIGN KEY (tenant_id,owner_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY (tenant_id,session_id) REFERENCES business_sessions(tenant_id,id),
    FOREIGN KEY (tenant_id,project_id,base_revision_id) REFERENCES project_revision_manifests(tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,cancellation_operation_id) REFERENCES operations(tenant_id,id)
);
CREATE INDEX agent_task_owner ON agent_tasks(tenant_id,owner_id,id);

CREATE TABLE agent_runs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    task_id text NOT NULL,
    id text NOT NULL,
    position integer NOT NULL CHECK (position BETWEEN 1 AND 32),
    attempt integer NOT NULL CHECK (attempt BETWEEN 1 AND 100),
    workspace_id text NOT NULL,
    plan_id text,
    state text NOT NULL CHECK (state IN ('pending','running','blocked','succeeded','failed','cancel_requested','cancelled')),
    result_summary text NOT NULL DEFAULT '' CHECK (length(result_summary) <= 16384),
    result_checkpoint_id text,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,id),
    UNIQUE (tenant_id,task_id,position,attempt),
    UNIQUE (tenant_id,workspace_id),
    FOREIGN KEY (tenant_id,project_id,task_id) REFERENCES agent_tasks(tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,workspace_id) REFERENCES workspaces(tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,plan_id) REFERENCES resolved_environment_plans(tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,workspace_id,result_checkpoint_id) REFERENCES workspace_checkpoints(tenant_id,project_id,workspace_id,id)
);
