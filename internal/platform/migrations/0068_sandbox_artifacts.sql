-- Saved files have an independent lifetime. Never resolve a live path when downloading.
CREATE TABLE sandbox_artifacts (
 tenant_id text NOT NULL,
 id text NOT NULL CHECK(id ~ '^guest-export_[a-z2-7]{26}$'),
 owner_id text NOT NULL,
 project_id text NOT NULL,
 sandbox_id text NOT NULL,
 workspace_id text,
 ownership_generation bigint NOT NULL,
 incarnation_id text NOT NULL,
 filename text NOT NULL CHECK(filename ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,119}$'),
 size_bytes bigint NOT NULL CHECK(size_bytes BETWEEN 0 AND 8388608),
 digest text NOT NULL CHECK(digest ~ '^[a-f0-9]{64}$'),
 cleanup_after timestamptz,
 ready boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 expires_at timestamptz NOT NULL DEFAULT clock_timestamp()+interval '2 minutes',
 PRIMARY KEY(tenant_id,id),
 FOREIGN KEY(tenant_id,owner_id) REFERENCES tenant_memberships(tenant_id,user_id),
 FOREIGN KEY(tenant_id,project_id) REFERENCES projects(tenant_id,id),
 FOREIGN KEY(tenant_id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id)
);
CREATE INDEX sandbox_artifacts_expiry ON sandbox_artifacts((coalesce(cleanup_after,expires_at)),id);
CREATE INDEX sandbox_artifacts_owner ON sandbox_artifacts(tenant_id,owner_id,id) WHERE ready;
CREATE INDEX sandbox_artifacts_project ON sandbox_artifacts(tenant_id,project_id);
