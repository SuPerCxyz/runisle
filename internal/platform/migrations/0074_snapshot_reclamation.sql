-- Only an explicit authorized request creates a row. Never backfill old snapshots.
CREATE TABLE runtime_snapshot_reclamation (
    tenant_id text NOT NULL,
    snapshot_id text NOT NULL,
    attempt_id text NOT NULL,
    state text NOT NULL CHECK (state IN ('reclaiming','failed','reclaimed')),
    failure_code text,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id,snapshot_id),
    FOREIGN KEY (tenant_id,snapshot_id) REFERENCES runtime_native_snapshots(tenant_id,id),
    CHECK ((state='failed')=(failure_code IS NOT NULL))
);

-- No command text, authentication material or output in operation/event metadata.
CREATE TABLE runtime_execution_outputs (
    tenant_id text NOT NULL,
    execution_id text NOT NULL,
    out_size integer NOT NULL DEFAULT 0 CHECK(out_size BETWEEN 0 AND 8388608),
    err_size integer NOT NULL DEFAULT 0 CHECK(err_size BETWEEN 0 AND 8388608),
    out_end boolean NOT NULL DEFAULT false,
    err_end boolean NOT NULL DEFAULT false,
    out_cut boolean NOT NULL DEFAULT false,
    err_cut boolean NOT NULL DEFAULT false,
    purged boolean NOT NULL DEFAULT false,
    PRIMARY KEY(tenant_id,execution_id),
    FOREIGN KEY(tenant_id,execution_id) REFERENCES runtime_executions(tenant_id,id)
);
CREATE TABLE runtime_execution_chunks (
    tenant_id text NOT NULL,
    execution_id text NOT NULL,
    stream text NOT NULL CHECK(stream IN ('stdout','stderr')),
    start_byte integer NOT NULL CHECK(start_byte>=0),
    data bytea NOT NULL CHECK(octet_length(data) BETWEEN 1 AND 262144 AND start_byte+octet_length(data)<=8388608),
    PRIMARY KEY(tenant_id,execution_id,stream,start_byte),
    FOREIGN KEY(tenant_id,execution_id) REFERENCES runtime_execution_outputs(tenant_id,execution_id)
);
