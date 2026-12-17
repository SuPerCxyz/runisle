-- Per-user repository grants. Only the isolated broker can unseal the ciphertext.
CREATE TABLE personal_repository_access (
    tenant_id text NOT NULL,
    user_id text NOT NULL,
    id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    host text NOT NULL,
    port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    username text NOT NULL,
    repository_path text NOT NULL,
    host_key_sha256 text NOT NULL,
    auth_type text NOT NULL CHECK(auth_type IN ('ssh_password','ssh_private_key')),
    enabled boolean NOT NULL,
    version integer NOT NULL CHECK(version > 0),
    credential_version integer NOT NULL CHECK (credential_version BETWEEN 1 AND version),
    ciphertext bytea NOT NULL CHECK(octet_length(ciphertext) BETWEEN 29 AND 16448),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY(tenant_id,user_id,id),
    FOREIGN KEY(tenant_id,user_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY(tenant_id,project_id) REFERENCES projects(tenant_id,id) ON DELETE CASCADE
);
CREATE INDEX repository_access_by_project ON personal_repository_access(tenant_id,project_id,user_id) WHERE enabled;
CREATE TABLE sandbox_repository_bindings (
    tenant_id text NOT NULL, sandbox_id text NOT NULL, user_id text NOT NULL,
    access_id text NOT NULL, access_version integer NOT NULL CHECK(access_version>0),
    PRIMARY KEY(tenant_id,sandbox_id,access_id),
    FOREIGN KEY(tenant_id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id) ON DELETE CASCADE,
    FOREIGN KEY(tenant_id,user_id,access_id) REFERENCES personal_repository_access(tenant_id,user_id,id) ON DELETE CASCADE
);
CREATE FUNCTION retire_repository_bindings() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM sandbox_repository_bindings WHERE tenant_id=NEW.tenant_id AND sandbox_id=NEW.id;
    RETURN NEW;
END;
$$;
CREATE TRIGGER repository_bindings_retire AFTER UPDATE OF state ON runtime_sandboxes
FOR EACH ROW WHEN (NEW.state IN ('STOPPED','DELETED','FAILED','KILLED')) EXECUTE FUNCTION retire_repository_bindings();
