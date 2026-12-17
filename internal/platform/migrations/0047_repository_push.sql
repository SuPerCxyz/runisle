-- An in-flight or uncertain dispatch fences the exact remote branch.
CREATE TABLE repository_pushes (
    tenant_id text NOT NULL,
    operation_id text NOT NULL,
    project_id text NOT NULL,
    repository_id text NOT NULL,
    workspace_id text NOT NULL,
    checkpoint_id text NOT NULL,
    remote_digest text NOT NULL CHECK (remote_digest ~ '^[a-f0-9]{64}$'),
    destination text NOT NULL,
    plan jsonb NOT NULL CHECK (jsonb_typeof(plan)='object'),
    state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','dispatched','unknown','rejected','confirmed','cancelled','failed')),
    dispatched_at timestamptz,
    completed_at timestamptz,
    PRIMARY KEY(tenant_id,operation_id),
    FOREIGN KEY(tenant_id,operation_id) REFERENCES operation_policy_grants(tenant_id,operation_id),
    FOREIGN KEY(tenant_id,project_id,repository_id) REFERENCES project_repositories(tenant_id,project_id,id),
    FOREIGN KEY(tenant_id,project_id,workspace_id,checkpoint_id) REFERENCES workspace_checkpoints(tenant_id,project_id,workspace_id,id),
    CHECK (state NOT IN ('dispatched','unknown','confirmed','rejected') OR dispatched_at IS NOT NULL)
);
CREATE UNIQUE INDEX repository_push_fence ON repository_pushes(tenant_id,remote_digest,destination)
    WHERE state IN ('queued','dispatched','unknown');
CREATE INDEX repository_push_project ON repository_pushes(tenant_id,project_id)
    WHERE state IN ('queued','dispatched','unknown');
CREATE TABLE repository_push_approvals (
 tenant_id text NOT NULL,
 grant_id text NOT NULL,
 plan jsonb NOT NULL CHECK (jsonb_typeof(plan)='object'),
 PRIMARY KEY (tenant_id,grant_id),
 FOREIGN KEY (tenant_id,grant_id) REFERENCES operation_policy_grants(tenant_id,id)
);
