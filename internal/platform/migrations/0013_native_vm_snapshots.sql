CREATE TABLE runtime_native_snapshots (
    tenant_id text NOT NULL,
    id text NOT NULL,
    sandbox_id text NOT NULL,
    source_incarnation_id text NOT NULL,
    name text NOT NULL DEFAULT '',
    manifest jsonb NOT NULL,
    restored_incarnation_id text,
    resumed_in_source boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,id),
    UNIQUE (tenant_id,sandbox_id,id),
    FOREIGN KEY (tenant_id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id)
);

ALTER TABLE runtime_sandboxes
    ADD COLUMN native_snapshot_id text,
    ADD FOREIGN KEY (tenant_id,id,native_snapshot_id) REFERENCES runtime_native_snapshots(tenant_id,sandbox_id,id);
