ALTER TABLE runtime_sandboxes
    ADD COLUMN delete_at timestamptz,
    ADD COLUMN warning_before_seconds integer NOT NULL DEFAULT 0 CHECK (warning_before_seconds BETWEEN 0 AND 86400),
    ADD COLUMN expiry_warning_deadline_at timestamptz,
    ADD COLUMN expiry_warned_at timestamptz;

CREATE TABLE sandbox_expiration_warnings (
    tenant_id text NOT NULL,
    sandbox_id text NOT NULL,
    incarnation_id text NOT NULL,
    deadline_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,sandbox_id,incarnation_id,deadline_at),
    FOREIGN KEY (tenant_id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id)
);

CREATE INDEX runtime_sandboxes_scheduled_deletion ON runtime_sandboxes (delete_at,tenant_id,id)
    WHERE delete_at IS NOT NULL AND state <> 'DELETED';

DROP INDEX sandbox_expiry_per_deadline;
CREATE UNIQUE INDEX sandbox_expiry_per_deadline ON operations
    (tenant_id,resource_id,(payload#>>'{expiry,incarnation_id}'),
     (payload#>>'{expiry,deadline_unix_micros}'),(COALESCE(payload#>>'{expiry,reason}','hard_expires_at')))
    WHERE kind='sandbox.expire';
