ALTER TABLE operations ADD COLUMN provider_dispatched boolean NOT NULL DEFAULT false;

-- Earlier workers used the attempt count to decide when to dispatch connect.
UPDATE operations SET provider_dispatched=true
WHERE kind='sandbox.connect' AND (attempt_count>0 OR epoch>0);

ALTER TABLE runtime_sandboxes
    ADD COLUMN termination_dispatched boolean NOT NULL DEFAULT false,
    ADD COLUMN termination_accepted_at timestamptz;

-- Prior workers could infer termination from GET returning 404.
UPDATE runtime_sandboxes SET state='CLEANUP_FAILED',termination_dispatched=true,version=version+1
WHERE provider_kind='e2b_runtime' AND create_dispatched AND state IN ('KILLED','DELETED');
