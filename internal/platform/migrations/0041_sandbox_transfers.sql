-- Legacy upload plans remain usable for project sync. Only newly issued
-- plans can be sealed for private file transfer by their original API key.
ALTER TABLE uploads
    ADD COLUMN creator_key_id text,
    ADD COLUMN completed_at timestamptz,
    ADD CONSTRAINT uploads_creator_key FOREIGN KEY (tenant_id,creator_key_id) REFERENCES api_keys(tenant_id,id);

-- An export has a dedicated private staged file. A row is committed before
-- creating its file so a crash can never release quota ahead of cleanup.
CREATE TABLE runtime_file_exports (
    tenant_id text NOT NULL,
    id text NOT NULL CHECK (id ~ '^guest-export_[a-z2-7]{26}$'),
    project_id text NOT NULL,
    sandbox_id text NOT NULL,
    owner_id text NOT NULL,
    key_id text NOT NULL,
    incarnation_id text NOT NULL,
    ownership_generation bigint NOT NULL,
    path_hash text NOT NULL CHECK (path_hash ~ '^[a-f0-9]{64}$'),
    size_bytes bigint NOT NULL CHECK (size_bytes BETWEEN 0 AND 8388608),
    digest text NOT NULL CHECK (digest ~ '^[a-f0-9]{64}$'),
    expires_at timestamptz NOT NULL,
    ready boolean NOT NULL DEFAULT false,
    PRIMARY KEY (tenant_id,id),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id),
    FOREIGN KEY (tenant_id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id),
    FOREIGN KEY (tenant_id,owner_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY (tenant_id,key_id) REFERENCES api_keys(tenant_id,id)
);
CREATE INDEX runtime_file_export_expiry ON runtime_file_exports(expires_at);
CREATE INDEX runtime_file_export_owner ON runtime_file_exports(tenant_id,sandbox_id,owner_id,key_id,incarnation_id,path_hash,digest);
