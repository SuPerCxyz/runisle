ALTER TABLE runtime_sandboxes
    ADD COLUMN workspace_checkpoint_id text,
    ADD COLUMN workspace_generation integer CHECK (workspace_generation >= 0),
    ADD COLUMN workspace_lease_id text,
    ADD COLUMN workspace_lease_epoch bigint CHECK (workspace_lease_epoch > 0),
    ADD COLUMN workspace_archive_sha256 text CHECK (workspace_archive_sha256 ~ '^[0-9a-f]{64}$'),
    ADD FOREIGN KEY (tenant_id,project_id,workspace_id,workspace_checkpoint_id)
       REFERENCES workspace_checkpoints(tenant_id,project_id,workspace_id,id),
    ADD CHECK ((workspace_checkpoint_id IS NULL) = (workspace_generation IS NULL)
        AND (workspace_checkpoint_id IS NULL) = (workspace_lease_id IS NULL)
        AND (workspace_checkpoint_id IS NULL) = (workspace_lease_epoch IS NULL)
        AND (workspace_checkpoint_id IS NULL OR workspace_id IS NOT NULL)
        AND (workspace_archive_sha256 IS NULL OR workspace_checkpoint_id IS NOT NULL));
