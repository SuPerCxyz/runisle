ALTER TABLE workspaces ADD COLUMN git_state jsonb NOT NULL DEFAULT '[]'
    CHECK (jsonb_typeof(git_state)='array');

ALTER TABLE workspace_checkpoints ADD COLUMN git_state jsonb NOT NULL DEFAULT '[]'
    CHECK (jsonb_typeof(git_state)='array');

ALTER TABLE workspace_export_artifacts DROP CONSTRAINT workspace_export_snapshot;
ALTER TABLE workspace_export_artifacts ADD CONSTRAINT workspace_export_snapshot CHECK (
    (format IN ('tar','zip') AND num_nonnulls(checkpoint_id,project_revision_id)=1 AND repository_id IS NULL)
    OR (format='patch' AND project_revision_id IS NOT NULL AND repository_id IS NOT NULL)
    OR (format='git_bundle' AND num_nonnulls(checkpoint_id,project_revision_id)=1 AND repository_id IS NOT NULL)
);
