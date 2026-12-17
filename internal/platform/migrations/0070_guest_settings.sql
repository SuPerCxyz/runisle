-- Absence of a row leaves old instances and the original isolated policy alone.
CREATE SEQUENCE guest_config_generation;
CREATE TABLE project_outbound_policies (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    version integer NOT NULL CHECK(version>0),
    enabled boolean NOT NULL,
    policy jsonb NOT NULL,
    PRIMARY KEY (tenant_id,project_id),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id) ON DELETE CASCADE
);
CREATE TABLE sandbox_guest_settings (
    tenant_id text NOT NULL,
    sandbox_id text NOT NULL,
    project_id text NOT NULL,
    version integer NOT NULL CHECK(version>0),
    generation bigint NOT NULL DEFAULT nextval('guest_config_generation'),
    configured_by text NOT NULL,
    authorized boolean NOT NULL DEFAULT true,
    attempted_at timestamptz,
    files jsonb NOT NULL DEFAULT '[]',
    policy jsonb NOT NULL,
    last_files jsonb NOT NULL DEFAULT '{}',
    nic_enabled boolean NOT NULL DEFAULT false,
    applied_generation bigint,
    lease_until timestamptz,
    applied_state text NOT NULL DEFAULT 'pending' CHECK(applied_state IN ('offline','pending','applied','failed')),
    PRIMARY KEY (tenant_id,sandbox_id),
    FOREIGN KEY (tenant_id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id) ON DELETE CASCADE
);
CREATE INDEX sandbox_guest_project ON sandbox_guest_settings(tenant_id,project_id);
CREATE INDEX sandbox_guest_renew ON sandbox_guest_settings(lease_until) WHERE nic_enabled;

CREATE FUNCTION drop_deleted_guest_settings() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM sandbox_guest_settings WHERE tenant_id=NEW.tenant_id AND sandbox_id=NEW.id;
    RETURN NEW;
END;
$$;
CREATE TRIGGER sandbox_settings_retire AFTER UPDATE OF state ON runtime_sandboxes
FOR EACH ROW WHEN (NEW.state='DELETED') EXECUTE FUNCTION drop_deleted_guest_settings();
