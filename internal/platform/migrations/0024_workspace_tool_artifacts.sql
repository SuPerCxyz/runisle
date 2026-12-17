ALTER TABLE workspaces ADD COLUMN prepared_plan_id text;
ALTER TABLE workspaces ADD CONSTRAINT workspaces_prepared_plan_fk
    FOREIGN KEY (tenant_id,project_id,prepared_plan_id)
    REFERENCES resolved_environment_plans (tenant_id,project_id,id);

CREATE TABLE workspace_export_artifacts (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    workspace_id text NOT NULL,
    creator_id text NOT NULL,
    id text NOT NULL,
    checkpoint_id text,
    project_revision_id text,
    repository_id text,
    format text NOT NULL CHECK (format IN ('tar','zip','patch','git_bundle')),
    size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
    sha256 text NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id,id),
    CONSTRAINT workspace_export_snapshot CHECK (
        (format IN ('tar','zip') AND num_nonnulls(checkpoint_id,project_revision_id)=1 AND repository_id IS NULL)
        OR (format='patch' AND project_revision_id IS NOT NULL AND repository_id IS NOT NULL)
        OR (format='git_bundle' AND checkpoint_id IS NULL AND project_revision_id IS NOT NULL AND repository_id IS NOT NULL)
    ),
    CONSTRAINT workspace_export_dedup UNIQUE NULLS NOT DISTINCT
        (tenant_id,workspace_id,creator_id,checkpoint_id,project_revision_id,repository_id,format),
    FOREIGN KEY (tenant_id,project_id,workspace_id) REFERENCES workspaces (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,creator_id) REFERENCES tenant_memberships (tenant_id,user_id),
    FOREIGN KEY (tenant_id,project_id,workspace_id,checkpoint_id) REFERENCES workspace_checkpoints (tenant_id,project_id,workspace_id,id),
    FOREIGN KEY (tenant_id,project_id,project_revision_id) REFERENCES project_revision_manifests (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,repository_id) REFERENCES project_repositories (tenant_id,project_id,id)
);
CREATE INDEX workspace_export_artifacts_expiry ON workspace_export_artifacts(expires_at);

CREATE INDEX workspace_checkpoints_history
    ON workspace_checkpoints(tenant_id,project_id,workspace_id,generation DESC,created_at DESC,id DESC);
