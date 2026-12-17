CREATE TABLE environment_images (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id text NOT NULL,
    template_revision_id text NOT NULL,
    name text NOT NULL,
    tags text[] NOT NULL DEFAULT '{}',
    status text NOT NULL DEFAULT 'enabled' CHECK (status IN ('enabled','disabled','deprecated','quarantined')),
    status_reason text NOT NULL DEFAULT '',
    artifact jsonb NOT NULL,
    platform jsonb NOT NULL,
    declared_capabilities text[] NOT NULL DEFAULT '{}',
    manifest_sha256 text NOT NULL,
    runtime_instance_id text,
    provider_identity text,
    build_ref text,
    marker_sha256 text,
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,id),
    UNIQUE (tenant_id,template_revision_id)
);

CREATE TABLE environment_image_probes (
    tenant_id text NOT NULL,
    template_revision_id text NOT NULL,
    id text NOT NULL,
    runtime_instance_id text NOT NULL,
    provider_identity text NOT NULL,
    build_ref text NOT NULL,
    marker_sha256 text NOT NULL,
    sandbox_id text NOT NULL,
    operation_id text NOT NULL,
    platform jsonb,
    tools jsonb NOT NULL,
    details jsonb NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('verified','unverified','failed')),
    observed_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id,id),
    UNIQUE (tenant_id,operation_id),
    FOREIGN KEY (tenant_id,template_revision_id) REFERENCES environment_images(tenant_id,template_revision_id),
    FOREIGN KEY (tenant_id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id),
    FOREIGN KEY (tenant_id,operation_id) REFERENCES operations(tenant_id,id)
);
CREATE INDEX environment_image_probe_lookup ON environment_image_probes(tenant_id,template_revision_id,observed_at DESC);

CREATE TABLE environment_profiles (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id text NOT NULL,
    current_revision_id text NOT NULL,
    state text NOT NULL DEFAULT 'active' CHECK (state IN ('active','archived')),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    PRIMARY KEY (tenant_id,id)
);
CREATE TABLE environment_profile_revisions (
    tenant_id text NOT NULL,
    profile_id text NOT NULL,
    id text NOT NULL,
    revision_number integer NOT NULL CHECK (revision_number > 0),
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    spec jsonb NOT NULL,
    spec_sha256 text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    created_by text NOT NULL,
    PRIMARY KEY (tenant_id,profile_id,id),
    UNIQUE (tenant_id,profile_id,revision_number),
    FOREIGN KEY (tenant_id,profile_id) REFERENCES environment_profiles(tenant_id,id),
    FOREIGN KEY (tenant_id,created_by) REFERENCES tenant_memberships (tenant_id,user_id)
);
ALTER TABLE environment_profiles ADD FOREIGN KEY (tenant_id,id,current_revision_id)
    REFERENCES environment_profile_revisions(tenant_id,profile_id,id) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE project_environment_bindings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    scope jsonb NOT NULL,
    task_kind text NOT NULL,
    role text NOT NULL,
    target_id text NOT NULL DEFAULT '',
    profile_id text NOT NULL,
    profile_revision_id text NOT NULL,
    policy jsonb NOT NULL,
    dependency_fingerprint text,
    state text NOT NULL DEFAULT 'active' CHECK (state IN ('active','unbound')),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id),
    FOREIGN KEY (tenant_id,profile_id,profile_revision_id) REFERENCES environment_profile_revisions(tenant_id,profile_id,id)
);
CREATE UNIQUE INDEX active_environment_binding ON project_environment_bindings
    (tenant_id,project_id,scope,task_kind,role,target_id,profile_id) WHERE state='active';
CREATE INDEX environment_bindings_context ON project_environment_bindings(tenant_id,project_id,task_kind,role,target_id) WHERE state='active';

CREATE TABLE environment_analyses (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    workspace_id text,
    workspace_generation integer,
    result jsonb NOT NULL,
    PRIMARY KEY (tenant_id,id),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id),
    FOREIGN KEY (tenant_id,project_id,workspace_id) REFERENCES workspaces(tenant_id,project_id,id)
);

CREATE TABLE resolved_environment_plans (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    revision_id text NOT NULL,
    workspace_id text,
    profile_id text,
    profile_revision_id text,
    template_revision_id text NOT NULL,
    binding_id text,
    binding_version integer,
    image_version integer NOT NULL,
    probe_id text NOT NULL,
    runtime_identity text NOT NULL,
    build_ref text NOT NULL,
    marker_sha256 text NOT NULL,
    constraints jsonb NOT NULL,
    result jsonb NOT NULL,
    PRIMARY KEY (tenant_id,id),
    UNIQUE (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,revision_id) REFERENCES project_revision_manifests (tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,project_id,workspace_id) REFERENCES workspaces(tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,profile_id,profile_revision_id) REFERENCES environment_profile_revisions(tenant_id,profile_id,id),
    FOREIGN KEY (tenant_id,template_revision_id) REFERENCES environment_images(tenant_id,template_revision_id),
    FOREIGN KEY (tenant_id,project_id,binding_id) REFERENCES project_environment_bindings(tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,probe_id) REFERENCES environment_image_probes(tenant_id,id)
);

ALTER TABLE runtime_sandboxes ADD COLUMN environment_plan_id text, ADD COLUMN environment_tools_ready boolean NOT NULL DEFAULT false,
    ADD FOREIGN KEY (tenant_id,project_id,environment_plan_id) REFERENCES resolved_environment_plans (tenant_id,project_id,id);

CREATE TABLE session_environment_plans (
    tenant_id text NOT NULL,
    session_id text NOT NULL,
    project_id text NOT NULL,
    plan_id text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,session_id,plan_id),
    FOREIGN KEY (tenant_id,session_id) REFERENCES business_sessions(tenant_id,id),
    FOREIGN KEY (tenant_id,project_id,plan_id) REFERENCES resolved_environment_plans(tenant_id,project_id,id)
);
CREATE TABLE environment_history (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    plan_id text NOT NULL,
    operation_id text NOT NULL,
    session_id text,
    outcome text NOT NULL,
    result jsonb NOT NULL,
    PRIMARY KEY (tenant_id,id),
    UNIQUE (tenant_id,operation_id,outcome),
    FOREIGN KEY (tenant_id,project_id,plan_id) REFERENCES resolved_environment_plans(tenant_id,project_id,id),
    FOREIGN KEY (tenant_id,operation_id) REFERENCES operations(tenant_id,id),
    FOREIGN KEY (tenant_id,session_id) REFERENCES business_sessions(tenant_id,id)
);
CREATE INDEX project_environment_history_lookup ON environment_history(tenant_id,project_id,id);
