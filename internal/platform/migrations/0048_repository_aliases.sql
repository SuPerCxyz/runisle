-- Host-specific evidence never grants repository access or push authority.
CREATE TABLE repository_aliases (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    repository_id text NOT NULL,
    id text NOT NULL,
    source text NOT NULL CHECK(source IN ('provider_api','admin_mapping')),
    instance text NOT NULL,
    provider_id text NOT NULL,
    canonical_url text NOT NULL,
    origin text NOT NULL DEFAULT 'https://github.com:443',
    addresses text[] NOT NULL CHECK(cardinality(addresses) BETWEEN 1 AND 17),
    identity_id text,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz,
    superseded_at timestamptz,
    conflict_at timestamptz,
    PRIMARY KEY (tenant_id,id),
    FOREIGN KEY(tenant_id,project_id,repository_id) REFERENCES project_repositories(tenant_id,project_id,id),
    FOREIGN KEY(tenant_id,project_id,identity_id) REFERENCES project_identities(tenant_id,project_id,id),
    CHECK ((source='admin_mapping')=(identity_id IS NOT NULL)),
    CHECK ((source='admin_mapping')=(expires_at IS NOT NULL))
);
CREATE UNIQUE INDEX repository_aliases_current ON repository_aliases(tenant_id,project_id,repository_id)
    WHERE superseded_at IS NULL;
CREATE INDEX repository_alias_history ON repository_aliases(tenant_id,project_id,repository_id,recorded_at DESC,id DESC);
CREATE INDEX repository_alias_addresses ON repository_aliases USING gin(addresses);

-- Existing evidence is a historical path only, never a new user's proof.
INSERT INTO repository_aliases(tenant_id,project_id,repository_id,id,source,instance,provider_id,canonical_url,addresses,recorded_at)
SELECT tenant_id,project_id,id,'alias_'||gen_random_uuid()::text,'provider_api',provider_instance_id,provider_repo_id,
  'https://github.com/'||canonical_path||'.git',ARRAY['https://github.com/'||canonical_path||'.git'],identity_verified_at
FROM project_repositories WHERE provider_instance_id='github.com' AND identity_verified_at IS NOT NULL;

-- A probe is not a registration. Store transient evidence only for a path
-- already associated with a project the caller is authorized to see.
CREATE TABLE repository_probe_evidence (
    tenant_id text NOT NULL,
    user_id text NOT NULL,
    key_id text NOT NULL,
    canonical_url text NOT NULL,
    provider_id text NOT NULL,
    connection_id text,
    started_at timestamptz NOT NULL,
    valid_until timestamptz NOT NULL,
    PRIMARY KEY(tenant_id,user_id,key_id,canonical_url),
    FOREIGN KEY(tenant_id,user_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY(tenant_id,key_id) REFERENCES api_keys(tenant_id,id),
    FOREIGN KEY(tenant_id,connection_id) REFERENCES repository_secret_versions(tenant_id,connection_id)
);
