-- Only authenticated identities own profiles. API keys and sessions are replaceable.
CREATE TABLE personal_guest_settings (
    tenant_id text NOT NULL, user_id text NOT NULL,
    version integer NOT NULL CHECK(version>0), enabled boolean NOT NULL,
    files jsonb NOT NULL, variables jsonb NOT NULL,
    PRIMARY KEY(tenant_id,user_id),
    FOREIGN KEY(tenant_id,user_id) REFERENCES tenant_memberships(tenant_id,user_id)
);
CREATE TABLE sandbox_personal_settings (
    tenant_id text NOT NULL, sandbox_id text NOT NULL,
    inherit_personal boolean NOT NULL DEFAULT true,
    variables jsonb NOT NULL DEFAULT '[]',
    exclude_files jsonb NOT NULL DEFAULT '[]',
    exclude_variables jsonb NOT NULL DEFAULT '[]',
    applied_version integer NOT NULL DEFAULT 0,
    applied_env jsonb NOT NULL DEFAULT '{}',
    PRIMARY KEY(tenant_id,sandbox_id),
    FOREIGN KEY(tenant_id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id) ON DELETE CASCADE
);
CREATE FUNCTION retire_sandbox_personal_settings() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM sandbox_personal_settings WHERE tenant_id=NEW.tenant_id AND sandbox_id=NEW.id;
    RETURN NEW;
END;
$$;
CREATE TRIGGER personal_settings_retire AFTER UPDATE OF state ON runtime_sandboxes
FOR EACH ROW WHEN (NEW.state='DELETED') EXECUTE FUNCTION retire_sandbox_personal_settings();

CREATE INDEX sandbox_create_evidence ON operations(tenant_id,resource_id) WHERE kind='sandbox.create';
CREATE FUNCTION sandbox_principal(b runtime_sandboxes) RETURNS text LANGUAGE sql STABLE AS $$
    SELECT coalesce(b.inactivity_owner, (
        SELECT CASE WHEN count(*)=1 AND bool_and(o.project_id=b.project_id AND o.payload->>'sandbox_id'=b.id)
                    THEN min(o.user_id) END
        FROM operations o
        WHERE o.tenant_id=b.tenant_id AND o.resource_id=b.id AND o.kind='sandbox.create'
    ))
$$;
