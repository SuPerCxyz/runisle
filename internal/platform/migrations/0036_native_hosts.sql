CREATE TABLE native_hosts (
    tenant_id text NOT NULL REFERENCES tenants(id),
    runtime_instance_id text NOT NULL,
    provider_identity text NOT NULL,
    template_revision_id text NOT NULL,
    build_ref text NOT NULL,
    description jsonb,
    scheduling text NOT NULL DEFAULT 'active' CHECK (scheduling IN ('active','draining','maintenance')),
    version integer NOT NULL DEFAULT 1 CHECK (version>0),
    status jsonb NOT NULL,
    connected boolean NOT NULL,
    health_reason text NOT NULL DEFAULT '',
    checked_at timestamptz NOT NULL,
    last_heartbeat timestamptz,
    reconnected_at timestamptz,
    registered_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id,runtime_instance_id),
    UNIQUE (provider_identity)
);

CREATE INDEX runtime_sandboxes_native_capacity ON runtime_sandboxes(tenant_id,runtime_instance_id,provider_identity)
    WHERE provider_kind='native_firecracker' AND state NOT IN ('DELETED','STOPPED','KILLED','HIBERNATED');
