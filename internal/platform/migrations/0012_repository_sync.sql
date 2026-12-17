CREATE TABLE repository_sync_plans (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    creator_id text NOT NULL,
    manifest_id text NOT NULL,
    result jsonb NOT NULL CHECK (jsonb_typeof(result) = 'object'),
    applied_operation_id text,
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    FOREIGN KEY (tenant_id, creator_id) REFERENCES tenant_memberships(tenant_id, user_id),
    FOREIGN KEY (tenant_id, applied_operation_id) REFERENCES operations(tenant_id, id)
);

ALTER TABLE project_repositories
    ADD COLUMN provider_instance_id text,
    ADD COLUMN provider_repo_id text,
    ADD COLUMN canonical_path text,
    ADD COLUMN identity_verified_at timestamptz,
    ADD CHECK ((provider_instance_id IS NULL) = (provider_repo_id IS NULL)
        AND (provider_instance_id IS NULL) = (canonical_path IS NULL)
        AND (provider_instance_id IS NULL) = (identity_verified_at IS NULL));
CREATE INDEX verified_git_identity ON project_repositories(tenant_id,provider_instance_id,provider_repo_id)
    WHERE provider_repo_id IS NOT NULL;
