CREATE TABLE session_clients (
    tenant_id text NOT NULL,
    principal_id text NOT NULL,
    namespace text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, principal_id, namespace),
    FOREIGN KEY (tenant_id, principal_id) REFERENCES tenant_memberships(tenant_id, user_id)
);

CREATE TABLE business_sessions (
    tenant_id text NOT NULL,
    principal_id text NOT NULL,
    id text NOT NULL,
    client_namespace text,
    external_ref_hash bytea CHECK (octet_length(external_ref_hash)=32),
    state text NOT NULL DEFAULT 'active' CHECK (state IN ('active','closed')),
    stage text NOT NULL DEFAULT 'resolving',
    binding_version integer NOT NULL DEFAULT 0 CHECK (binding_version >= 0),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    environment_context jsonb,
    environment_request jsonb,
    last_activity_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, principal_id) REFERENCES tenant_memberships(tenant_id, user_id),
    FOREIGN KEY (tenant_id, principal_id, client_namespace) REFERENCES session_clients(tenant_id, principal_id, namespace),
    CHECK (external_ref_hash IS NULL OR client_namespace IS NOT NULL)
);
CREATE INDEX business_sessions_principal ON business_sessions(tenant_id,principal_id,id);
CREATE UNIQUE INDEX business_sessions_external ON business_sessions(tenant_id,principal_id,client_namespace,external_ref_hash)
    WHERE external_ref_hash IS NOT NULL;

CREATE TABLE session_project_bindings (
    tenant_id text NOT NULL,
    session_id text NOT NULL,
    id text NOT NULL,
    project_id text NOT NULL,
    role text NOT NULL CHECK (role IN ('primary','auxiliary')),
    created_binding_version integer NOT NULL,
    ended_binding_version integer,
    created_at timestamptz NOT NULL DEFAULT now(),
    ended_at timestamptz,
    PRIMARY KEY (tenant_id, session_id, id),
    FOREIGN KEY (tenant_id, session_id) REFERENCES business_sessions(tenant_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id),
    CHECK ((ended_at IS NULL) = (ended_binding_version IS NULL)),
    CHECK (ended_binding_version IS NULL OR ended_binding_version>created_binding_version)
);
CREATE UNIQUE INDEX session_project_active ON session_project_bindings(tenant_id,session_id,project_id) WHERE ended_at IS NULL;
CREATE UNIQUE INDEX session_single_primary ON session_project_bindings(tenant_id,session_id) WHERE ended_at IS NULL AND role='primary';

CREATE TABLE session_workspaces (
    tenant_id text NOT NULL,
    session_id text NOT NULL,
    project_id text NOT NULL,
    workspace_id text NOT NULL,
    opened_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, session_id, workspace_id),
    FOREIGN KEY (tenant_id, session_id) REFERENCES business_sessions(tenant_id, id),
    FOREIGN KEY (tenant_id, project_id, workspace_id) REFERENCES workspaces(tenant_id, project_id, id)
);

CREATE TABLE session_sync_plans (
    tenant_id text NOT NULL,
    session_id text NOT NULL,
    id text NOT NULL,
    project_id text NOT NULL,
    resume_mode text NOT NULL,
    required_action text NOT NULL,
    missing_revision_id text,
    requested_baseline jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, session_id, id),
    FOREIGN KEY (tenant_id, session_id) REFERENCES business_sessions(tenant_id, id),
    FOREIGN KEY (tenant_id, project_id) REFERENCES projects(tenant_id, id)
);
