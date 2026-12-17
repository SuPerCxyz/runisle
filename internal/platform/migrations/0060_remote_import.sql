-- An import may be the very first source. Never synthesize an empty
-- revision in order to identify an approved but not yet synchronized repo.
CREATE TABLE remote_import_pins (
    tenant_id text NOT NULL,
    user_id text NOT NULL,
    key_hash bytea NOT NULL CHECK(octet_length(key_hash)=32),
    api_key_id text NOT NULL,
    project_id text NOT NULL,
    repository_id text NOT NULL,
    version integer NOT NULL,
    base_id text,
    request_hash text NOT NULL,
    scope_hash text NOT NULL,
    tip text NOT NULL CHECK(tip ~ '^[a-f0-9]{40}([a-f0-9]{24})?$'),
    revision_id text,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(tenant_id,user_id,key_hash),
    FOREIGN KEY(tenant_id,api_key_id) REFERENCES api_keys(tenant_id,id),
    FOREIGN KEY(tenant_id,project_id,repository_id) REFERENCES project_repositories(tenant_id,project_id,id),
    FOREIGN KEY(tenant_id,project_id,base_id) REFERENCES project_revision_manifests(tenant_id,project_id,id),
    FOREIGN KEY(tenant_id,project_id,revision_id) REFERENCES project_revision_manifests(tenant_id,project_id,id)
);

