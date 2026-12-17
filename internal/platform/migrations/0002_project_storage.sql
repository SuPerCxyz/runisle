CREATE TABLE content_objects (
    tenant_id text NOT NULL REFERENCES tenants(id),
    digest text NOT NULL CHECK (digest ~ '^[a-f0-9]{64}$'),
    size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, digest),
    UNIQUE (tenant_id, digest, size_bytes)
);

CREATE TABLE project_objects (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    digest text NOT NULL,
    size_bytes bigint NOT NULL,
    PRIMARY KEY (tenant_id, project_id, digest),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    FOREIGN KEY (tenant_id, digest, size_bytes) REFERENCES content_objects(tenant_id, digest, size_bytes)
);

CREATE TABLE uploads (
    tenant_id text NOT NULL,
    id text NOT NULL,
    project_id text NOT NULL,
    user_id text NOT NULL,
    chunks jsonb NOT NULL CHECK (jsonb_typeof(chunks) = 'array'),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    FOREIGN KEY (tenant_id, user_id) REFERENCES tenant_memberships(tenant_id, user_id)
);
CREATE INDEX uploads_expiry ON uploads(expires_at);

CREATE TABLE project_sources (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('directory','archive','artifact','test_suite')),
    name text NOT NULL,
    PRIMARY KEY (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);

CREATE TABLE source_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    input_id text NOT NULL,
    id text NOT NULL,
    parent_id text,
    files jsonb NOT NULL CHECK (jsonb_typeof(files) = 'array'),
    tombstones jsonb NOT NULL CHECK (jsonb_typeof(tombstones) = 'array'),
    manifest_digest text NOT NULL CHECK (manifest_digest ~ '^[a-f0-9]{64}$'),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, project_id, input_id, id),
    FOREIGN KEY (tenant_id, project_id, input_id) REFERENCES project_sources(tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, input_id, parent_id) REFERENCES source_revisions(tenant_id, project_id, input_id, id)
);

CREATE TABLE workspaces (
    tenant_id text NOT NULL,
    id text NOT NULL,
    project_id text NOT NULL,
    name text NOT NULL,
    base_revision_id text NOT NULL,
    files jsonb NOT NULL CHECK (jsonb_typeof(files) = 'array'),
    file_digest text NOT NULL CHECK (file_digest ~ '^[a-f0-9]{64}$'),
    base_digest text NOT NULL CHECK (base_digest ~ '^[a-f0-9]{64}$'),
    generation integer NOT NULL DEFAULT 0 CHECK (generation >= 0),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    writer_epoch bigint NOT NULL DEFAULT 0 CHECK (writer_epoch >= 0),
    writer_id text,
    writer_lease_id text,
    writer_expires_at timestamptz,
    last_checkpoint_id text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    UNIQUE (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, base_revision_id) REFERENCES project_revision_manifests(tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, writer_id) REFERENCES tenant_memberships(tenant_id, user_id),
    CHECK ((writer_id IS NULL) = (writer_expires_at IS NULL) AND (writer_id IS NULL) = (writer_lease_id IS NULL))
);
CREATE INDEX workspaces_by_project ON workspaces(tenant_id,project_id,id);

CREATE TABLE workspace_checkpoints (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    workspace_id text NOT NULL,
    id text NOT NULL,
    generation integer NOT NULL CHECK (generation >= 0),
    files jsonb NOT NULL CHECK (jsonb_typeof(files) = 'array'),
    manifest_digest text NOT NULL CHECK (manifest_digest ~ '^[a-f0-9]{64}$'),
    base_revision_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, project_id, workspace_id, id),
    FOREIGN KEY (tenant_id, project_id, workspace_id) REFERENCES workspaces(tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, base_revision_id) REFERENCES project_revision_manifests(tenant_id, project_id, id)
);
ALTER TABLE workspaces ADD FOREIGN KEY (tenant_id, project_id, id, last_checkpoint_id)
    REFERENCES workspace_checkpoints(tenant_id, project_id, workspace_id, id);
