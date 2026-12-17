CREATE TABLE tenants (
    id text PRIMARY KEY,
    name text NOT NULL,
    project_limit integer NOT NULL DEFAULT 100 CHECK (project_limit >= 0),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE users (
    id text PRIMARY KEY,
    name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tenant_memberships (
    tenant_id text NOT NULL REFERENCES tenants(id),
    user_id text NOT NULL REFERENCES users(id),
    role text NOT NULL CHECK (role IN ('admin', 'member', 'viewer')),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    revoked_at timestamptz,
    PRIMARY KEY (tenant_id, user_id)
);

CREATE TABLE api_keys (
    tenant_id text NOT NULL,
    id text NOT NULL,
    user_id text NOT NULL,
    key_hash bytea NOT NULL UNIQUE CHECK (length(key_hash) = 32),
    name text NOT NULL,
    prefix text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, user_id) REFERENCES tenant_memberships(tenant_id, user_id)
);
CREATE INDEX api_keys_user ON api_keys(tenant_id, user_id, id);

CREATE TABLE secret_refs (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id text NOT NULL,
    name text NOT NULL,
    resolver_ref text NOT NULL,
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    revoked_at timestamptz,
    PRIMARY KEY (tenant_id, id)
);

CREATE TABLE projects (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id text NOT NULL,
    owner_id text NOT NULL,
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    kind text NOT NULL CHECK (kind IN ('git', 'directory', 'archive', 'artifact', 'target_only', 'empty', 'mixed')),
    state text NOT NULL DEFAULT 'active' CHECK (state IN ('active', 'archived', 'deleting', 'deleted')),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    bindings_version integer NOT NULL DEFAULT 0 CHECK (bindings_version >= 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, owner_id) REFERENCES tenant_memberships(tenant_id, user_id)
);
CREATE INDEX projects_by_name ON projects(tenant_id, name, id);

CREATE TABLE project_members (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    user_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('editor', 'viewer')),
    PRIMARY KEY (tenant_id, project_id, user_id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    FOREIGN KEY (tenant_id, user_id) REFERENCES tenant_memberships(tenant_id, user_id)
);
CREATE INDEX project_members_user ON project_members(tenant_id, user_id, project_id);

CREATE TABLE project_identities (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('git_repository', 'local_connector', 'platform_manifest', 'test_suite', 'external_application')),
    issuer_namespace text NOT NULL,
    issuer_instance text NOT NULL,
    identity_key_hash bytea NOT NULL CHECK (length(identity_key_hash) = 32),
    evidence_ref text NOT NULL,
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    verified_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz,
    revoked_at timestamptz,
    PRIMARY KEY (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);
CREATE UNIQUE INDEX project_identity_active ON project_identities(tenant_id, project_id, kind, issuer_namespace, issuer_instance, identity_key_hash) WHERE revoked_at IS NULL;
CREATE INDEX project_identity_match ON project_identities(tenant_id, kind, issuer_namespace, issuer_instance, identity_key_hash) WHERE revoked_at IS NULL;

CREATE TABLE project_revision_manifests (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    items jsonb NOT NULL CHECK (jsonb_typeof(items) = 'array'),
    manifest_digest text NOT NULL CHECK (manifest_digest ~ '^[a-f0-9]{64}$'),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, project_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);
ALTER TABLE projects ADD COLUMN current_revision_id text,
    ADD FOREIGN KEY (tenant_id, id, current_revision_id) REFERENCES project_revision_manifests(tenant_id, project_id, id);

CREATE TABLE idempotency_keys (
    tenant_id text NOT NULL,
    user_id text NOT NULL,
    action text NOT NULL,
    idempotency_key text NOT NULL,
    request_hash bytea NOT NULL CHECK (length(request_hash) = 32),
    response jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, user_id, action, idempotency_key),
    FOREIGN KEY (tenant_id, user_id) REFERENCES tenant_memberships(tenant_id, user_id)
);

CREATE TABLE operations (
    tenant_id text NOT NULL,
    id text NOT NULL,
    user_id text NOT NULL,
    key_id text NOT NULL,
    project_id text,
    kind text NOT NULL,
    request_id text NOT NULL,
    payload jsonb NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'succeeded', 'failed', 'cancel_requested', 'cancelled')),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    epoch bigint NOT NULL DEFAULT 0 CHECK (epoch >= 0),
    attempt_count integer NOT NULL DEFAULT 0,
    max_attempts integer NOT NULL DEFAULT 4 CHECK (max_attempts > 0),
    available_at timestamptz NOT NULL DEFAULT now(),
    lease_holder text,
    lease_until timestamptz,
    error_code text,
    error_message text,
    retryable boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, user_id) REFERENCES tenant_memberships(tenant_id, user_id),
    FOREIGN KEY (tenant_id, key_id) REFERENCES api_keys(tenant_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);
CREATE INDEX operations_due ON operations(available_at, lease_until, created_at) WHERE status IN ('pending', 'running', 'cancel_requested');
CREATE INDEX operations_tenant_user ON operations(tenant_id, user_id, id);

CREATE TABLE operation_attempts (
    tenant_id text NOT NULL,
    operation_id text NOT NULL,
    epoch bigint NOT NULL,
    worker_id text NOT NULL,
    started_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    outcome text CHECK (outcome IN ('succeeded', 'failed', 'cancelled', 'lease_expired', 'retry_scheduled')),
    PRIMARY KEY (tenant_id, operation_id, epoch),
    FOREIGN KEY (tenant_id, operation_id) REFERENCES operations(tenant_id, id)
);

CREATE TABLE audit_logs (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id text NOT NULL,
    actor_id text NOT NULL,
    action text NOT NULL,
    resource_id text NOT NULL,
    request_id text NOT NULL,
    outcome text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id)
);
CREATE INDEX audit_logs_time ON audit_logs(tenant_id, created_at DESC, id);

CREATE TABLE tenant_event_sequences (
    tenant_id text PRIMARY KEY REFERENCES tenants(id),
    last_sequence bigint NOT NULL DEFAULT 0
);

CREATE TABLE event_outbox (
    tenant_id text NOT NULL REFERENCES tenants(id),
    sequence bigint NOT NULL,
    project_id text,
    operation_id text,
    kind text NOT NULL,
    resource_id text NOT NULL,
    state text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, sequence),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    FOREIGN KEY (tenant_id, operation_id) REFERENCES operations(tenant_id, id)
);
