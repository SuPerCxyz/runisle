-- Remote baselines are independent immutable project revisions. Never
-- advance the Connector's current revision or the writer's generation.
CREATE TABLE remote_fetch_sessions (
 tenant_id text NOT NULL,
 user_id text NOT NULL,
 key_hash bytea NOT NULL CHECK(octet_length(key_hash)=32),
 api_key_id text NOT NULL,
 project_id text NOT NULL,
 version integer NOT NULL,
 base_id text NOT NULL,
 request_hash text NOT NULL,
 scope_hash text NOT NULL,
 tips jsonb NOT NULL CHECK(jsonb_typeof(tips)='array'),
 revision_id text,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(tenant_id,user_id,key_hash),
 FOREIGN KEY(tenant_id,api_key_id) REFERENCES api_keys(tenant_id,id),
 FOREIGN KEY(tenant_id,project_id,base_id) REFERENCES project_revision_manifests(tenant_id,project_id,id),
 FOREIGN KEY(tenant_id,project_id,revision_id) REFERENCES project_revision_manifests(tenant_id,project_id,id)
);

-- Only advertised commits fetched under this exact authorization may
-- become a negotiation base. Local unpublished heads are never sent.
CREATE TABLE remote_fetch_cache (
 tenant_id text NOT NULL,
 project_id text NOT NULL,
 repository_id text NOT NULL,
 scope_hash text NOT NULL,
 ref text NOT NULL,
 head text NOT NULL,
 archive jsonb NOT NULL,
 pack jsonb NOT NULL,
 digest text NOT NULL,
 verified_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 revision_id text,
 PRIMARY KEY (tenant_id,project_id,repository_id,scope_hash,ref,head),
 FOREIGN KEY(tenant_id,project_id,repository_id) REFERENCES project_repositories(tenant_id,project_id,id),
 FOREIGN KEY(tenant_id,project_id,repository_id,revision_id) REFERENCES repository_revisions(tenant_id,project_id,repository_id,id)
);
CREATE INDEX remote_fetch_history ON remote_fetch_cache(tenant_id,project_id,repository_id,scope_hash,ref,verified_at DESC);

-- Charged to the tenant, deliberately unavailable to project readers until
-- the transaction publishes every source. Unpublished data expires.
CREATE TABLE remote_fetch_staged (
 tenant_id text NOT NULL,
 project_id text NOT NULL,
 scope_hash text NOT NULL,
 digest text NOT NULL,
 size_bytes bigint NOT NULL,
 expires_at timestamptz NOT NULL DEFAULT clock_timestamp()+interval '30 minutes',
 retry_after timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(tenant_id,project_id,scope_hash,digest),
 FOREIGN KEY(tenant_id,project_id) REFERENCES projects(tenant_id,id),
 FOREIGN KEY(tenant_id,digest,size_bytes) REFERENCES content_objects(tenant_id,digest,size_bytes)
);
CREATE INDEX remote_fetch_staged_expiry ON remote_fetch_staged(expires_at);
CREATE INDEX remote_fetch_staged_objects ON remote_fetch_staged(tenant_id,digest);

