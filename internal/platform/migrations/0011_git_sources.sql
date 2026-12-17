CREATE TABLE project_repositories (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    creator_id text NOT NULL,
    connector_id text NOT NULL,
    connector_repository_ref text NOT NULL,
    PRIMARY KEY (tenant_id, project_id, id),
    UNIQUE (tenant_id, project_id, creator_id, connector_id, connector_repository_ref),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    FOREIGN KEY (tenant_id, creator_id) REFERENCES tenant_memberships(tenant_id, user_id)
);

CREATE TABLE repository_revisions (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    repository_id text NOT NULL,
    id text NOT NULL,
    parent_id text,
    archive jsonb NOT NULL CHECK (jsonb_typeof(archive) = 'object'),
    pack jsonb NOT NULL CHECK (jsonb_typeof(pack) = 'object'),
    archive_digest text NOT NULL CHECK (archive_digest ~ '^[a-f0-9]{64}$'),
    files jsonb NOT NULL CHECK (jsonb_typeof(files) = 'array'),
    tombstones jsonb NOT NULL CHECK (jsonb_typeof(tombstones) = 'array'),
    PRIMARY KEY (tenant_id, project_id, repository_id, id),
    FOREIGN KEY (tenant_id, project_id, repository_id) REFERENCES project_repositories(tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id, repository_id, parent_id) REFERENCES repository_revisions(tenant_id, project_id, repository_id, id)
);

CREATE TABLE git_connector_imports (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    creator_id text NOT NULL,
    connector_id text NOT NULL,
    id text NOT NULL,
    base_project_version integer NOT NULL CHECK (base_project_version >= 1),
    base_project_revision_id text,
    repository_ref text NOT NULL,
    mount_path text NOT NULL,
    archive jsonb NOT NULL CHECK (jsonb_typeof(archive) = 'object'),
    pack jsonb NOT NULL CHECK (jsonb_typeof(pack) = 'object'),
    archive_digest text NOT NULL CHECK (archive_digest ~ '^[a-f0-9]{64}$'),
    expires_at timestamptz NOT NULL DEFAULT now() + interval '24 hours',
    PRIMARY KEY (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    FOREIGN KEY (tenant_id, project_id, base_project_revision_id) REFERENCES project_revision_manifests(tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, creator_id) REFERENCES tenant_memberships(tenant_id, user_id)
);
