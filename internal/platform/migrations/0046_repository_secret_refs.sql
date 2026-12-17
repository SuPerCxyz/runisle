-- 旧 secret_refs 没有授权范围，不为其推断任何远端或调用者。
ALTER TABLE project_members ADD COLUMN secret_grant_id uuid NOT NULL DEFAULT gen_random_uuid();
CREATE FUNCTION renew_project_secret_grant() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.secret_grant_id := gen_random_uuid();
    RETURN NEW;
END;
$$;
CREATE TRIGGER renew_project_secret_grant BEFORE UPDATE ON project_members
    FOR EACH ROW EXECUTE FUNCTION renew_project_secret_grant();

CREATE TABLE repository_secret_versions (
    tenant_id text NOT NULL,
    ref_id text NOT NULL,
    connection_id text NOT NULL,
    version integer NOT NULL CHECK (version > 0),
    project_id text NOT NULL,
    repository_id text NOT NULL,
    user_id text NOT NULL,
    membership_version integer NOT NULL,
    project_grant text NOT NULL,
    purpose text NOT NULL CHECK(purpose IN ('repository_probe','repository_push')),
    remote_name text NOT NULL,
    remote_url text NOT NULL,
    source_id text NOT NULL,
    private_config text NOT NULL CHECK(private_config ~ '^[a-f0-9]{64}$'),
    private_fingerprint bytea NOT NULL CHECK(octet_length(private_fingerprint)=32),
    activated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    closed_at timestamptz,
    ended_by text CHECK(ended_by IN ('rotated','revoked')),
    PRIMARY KEY(tenant_id,ref_id,version),
    UNIQUE (tenant_id,connection_id),
    FOREIGN KEY(tenant_id,ref_id) REFERENCES secret_refs(tenant_id,id),
    FOREIGN KEY(tenant_id,user_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY(tenant_id,project_id,repository_id) REFERENCES project_repositories(tenant_id,project_id,id),
    CHECK((closed_at IS NULL)=(ended_by IS NULL))
);
CREATE UNIQUE INDEX repository_secret_active_binding ON repository_secret_versions
    (tenant_id,project_id,repository_id,user_id,purpose,remote_name) WHERE closed_at IS NULL;
CREATE INDEX repository_secret_active_user ON repository_secret_versions(tenant_id,user_id,ref_id) WHERE closed_at IS NULL;
CREATE UNIQUE INDEX repository_secret_used_source ON repository_secret_versions(tenant_id,source_id);
CREATE UNIQUE INDEX repository_secret_used_credential ON repository_secret_versions(tenant_id,private_fingerprint);
