ALTER TABLE runtime_sandboxes ADD COLUMN hard_expiry_evidence jsonb;

CREATE INDEX runtime_sandboxes_hard_expiry ON runtime_sandboxes (hard_expires_at,tenant_id,id)
    WHERE state NOT IN ('STOPPED','KILLED','DELETED');

CREATE UNIQUE INDEX sandbox_expiry_per_deadline ON operations
    (tenant_id,resource_id,(payload#>>'{expiry,incarnation_id}'),(payload#>>'{expiry,deadline_unix_micros}'))
    WHERE kind='sandbox.expire';
