ALTER TABLE projects ADD COLUMN retention_days integer NOT NULL DEFAULT 7
    CHECK (retention_days BETWEEN 1 AND 3650);

-- Short-lived policy decisions, never a caller-supplied boolean or bearer credential.
CREATE TABLE operation_policy_grants (
    tenant_id text NOT NULL,
    id text NOT NULL,
    user_id text NOT NULL,
    key_id text NOT NULL,
    membership_version integer NOT NULL CHECK (membership_version > 0),
    action text NOT NULL,
    scope text NOT NULL,
    project_id text NOT NULL,
    expected_version integer NOT NULL CHECK (expected_version > 0),
    request_digest text NOT NULL CHECK (request_digest ~ '^[a-f0-9]{64}$'),
    issued_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    used_at timestamptz,
    operation_id text,
    PRIMARY KEY (tenant_id,id),
    FOREIGN KEY (tenant_id,user_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY (tenant_id,key_id) REFERENCES api_keys(tenant_id,id),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id),
    FOREIGN KEY (tenant_id,operation_id) REFERENCES operations(tenant_id,id),
    UNIQUE (tenant_id,operation_id),
    CHECK ((used_at IS NULL)=(operation_id IS NULL)),
    CHECK (used_at IS NULL OR revoked_at IS NULL)
);
CREATE UNIQUE INDEX policy_grants_open ON operation_policy_grants
    (tenant_id,project_id,user_id,key_id,action,scope) WHERE revoked_at IS NULL AND used_at IS NULL;

CREATE TABLE project_retention_actions (
    sequence bigint GENERATED ALWAYS AS IDENTITY,
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    operation_id text NOT NULL,
    retention_days integer NOT NULL CHECK (retention_days BETWEEN 1 AND 3650),
    scheduled_at timestamptz NOT NULL,
    purge_after timestamptz NOT NULL,
    outcome text NOT NULL DEFAULT 'scheduled' CHECK (outcome IN ('scheduled','cancelled','blocked','purged')),
    closed_at timestamptz,
    PRIMARY KEY (tenant_id,operation_id),
    FOREIGN KEY (tenant_id,project_id) REFERENCES projects(tenant_id,id),
    FOREIGN KEY (tenant_id,operation_id) REFERENCES operation_policy_grants(tenant_id,operation_id),
    CHECK ((outcome='scheduled')=(closed_at IS NULL)),
    CHECK (purge_after=scheduled_at + retention_days * interval '24 hours')
);
CREATE UNIQUE INDEX project_retention_current ON project_retention_actions(tenant_id,project_id) WHERE outcome='scheduled';
CREATE INDEX project_retention_due ON project_retention_actions(purge_after) WHERE outcome='scheduled';
CREATE INDEX project_retention_history ON project_retention_actions(tenant_id,project_id,sequence DESC);

-- Remove project references first. A committed queue item allows crash-safe storage retries.
CREATE TABLE project_object_gc (
    tenant_id text NOT NULL,
    operation_id text NOT NULL,
    digest text NOT NULL CHECK (digest ~ '^[a-f0-9]{64}$'),
    size_bytes bigint NOT NULL CHECK (size_bytes>=0),
    retry_after timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id,operation_id,digest),
    FOREIGN KEY (tenant_id,operation_id) REFERENCES project_retention_actions(tenant_id,operation_id)
);
CREATE INDEX project_gc_due ON project_object_gc(retry_after);
CREATE INDEX project_object_owners ON project_objects(tenant_id,digest);
CREATE INDEX project_operation_activity ON operations(tenant_id,project_id)
    WHERE status IN ('pending','running','cancel_requested');
