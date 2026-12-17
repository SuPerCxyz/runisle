ALTER TABLE runtime_sandboxes
    ADD COLUMN max_runtime_seconds bigint CHECK (max_runtime_seconds BETWEEN 1 AND 315360000),
    ADD COLUMN idle_timeout_seconds bigint CHECK (idle_timeout_seconds BETWEEN 1 AND 315360000),
    ADD COLUMN idle_action text CHECK (idle_action IN ('pause','hibernate','stop','delete')),
    ADD COLUMN running_elapsed_us bigint NOT NULL DEFAULT 0 CHECK (running_elapsed_us >= 0),
    ADD COLUMN running_since timestamptz,
    ADD COLUMN last_activity_at timestamptz,
    ADD COLUMN runtime_limit_at timestamptz,
    ADD COLUMN idle_deadline_at timestamptz,
    ADD CHECK (idle_timeout_seconds IS NULL OR idle_action IS NOT NULL);

-- The outbox records each verified observation in durable, tenant-scoped order.
-- Repeated observations of an unchanged state must not open a new interval.
WITH observations AS (
    SELECT tenant_id, resource_id AS id, sequence, created_at, state='RUNNING' AS running
    FROM event_outbox
    WHERE kind='sandbox.observed' AND state IN ('RUNNING','PAUSED','HIBERNATED','STOPPED','KILLED','DELETED')
), changes AS (
    SELECT *, lag(running) OVER (PARTITION BY tenant_id,id ORDER BY sequence) AS preceding
    FROM observations
), intervals AS (
    SELECT *, lead(created_at) OVER (PARTITION BY tenant_id,id ORDER BY sequence) AS ended_at
    FROM changes WHERE running IS DISTINCT FROM preceding
), measured AS (
    SELECT tenant_id,id,
        sum(greatest(0, extract(epoch FROM ended_at-created_at)*1000000)) FILTER (WHERE ended_at IS NOT NULL)::bigint AS elapsed_us,
        max(created_at) FILTER (WHERE ended_at IS NULL) AS running_since
    FROM intervals WHERE running GROUP BY tenant_id,id
)
UPDATE runtime_sandboxes b
SET running_elapsed_us=coalesce(m.elapsed_us,0),
    running_since=CASE WHEN b.state NOT IN ('PAUSED','HIBERNATED','STOPPED','KILLED','DELETED') THEN m.running_since END
FROM measured m WHERE (b.tenant_id,b.id)=(m.tenant_id,m.id);

UPDATE runtime_sandboxes
SET running_since=coalesce(running_since,last_observed_at,created_at)
WHERE state='RUNNING' AND running_since IS NULL;

-- No historical PTY or work-lease timestamps are assumed during an upgrade.
UPDATE runtime_sandboxes SET last_activity_at=clock_timestamp() WHERE running_since IS NOT NULL;

CREATE FUNCTION maintain_sandbox_lifecycle_clocks() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    measured_at timestamptz := clock_timestamp();
    remaining_us bigint;
BEGIN
    IF NEW.state='RUNNING' AND NEW.running_since IS NULL THEN
        NEW.running_since := measured_at;
        NEW.last_activity_at := measured_at;
    ELSIF NEW.running_since IS NOT NULL AND
        (NEW.state IN ('PAUSED','HIBERNATED','STOPPED','KILLED','DELETED') OR
            (NEW.state='FAILED' AND NOT NEW.create_dispatched)) THEN
        NEW.running_elapsed_us := NEW.running_elapsed_us
            + greatest(0,extract(epoch FROM measured_at-NEW.running_since)*1000000)::bigint;
        NEW.running_since := NULL;
    END IF;

    remaining_us := NEW.max_runtime_seconds*1000000-NEW.running_elapsed_us;
    IF remaining_us IS NULL THEN
        NEW.runtime_limit_at := NULL;
    ELSIF NEW.running_since IS NOT NULL THEN
        NEW.runtime_limit_at := NEW.running_since + remaining_us*interval '1 microsecond';
    ELSIF remaining_us <= 0 THEN
        NEW.runtime_limit_at := least(NEW.runtime_limit_at,measured_at);
    ELSE
        NEW.runtime_limit_at := NULL;
    END IF;

    NEW.idle_deadline_at := NEW.last_activity_at + NEW.idle_timeout_seconds*interval '1 second';
    RETURN NEW;
END;
$$;

CREATE TRIGGER runtime_sandbox_lifecycle_clocks
    BEFORE INSERT OR UPDATE OF state,max_runtime_seconds,idle_timeout_seconds,idle_action,last_activity_at
    ON runtime_sandboxes FOR EACH ROW EXECUTE FUNCTION maintain_sandbox_lifecycle_clocks();

CREATE INDEX runtime_sandboxes_runtime_limit ON runtime_sandboxes(runtime_limit_at,tenant_id,id)
    WHERE runtime_limit_at IS NOT NULL AND state NOT IN ('DELETED','KILLED','STOPPED');
CREATE INDEX runtime_sandboxes_idle_deadline ON runtime_sandboxes(idle_deadline_at,tenant_id,id)
    WHERE idle_deadline_at IS NOT NULL AND state='RUNNING' AND desired_state='RUNNING';
