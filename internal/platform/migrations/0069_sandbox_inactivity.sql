-- Existing instances and explicitly legacy policies never enter this mode.
ALTER TABLE runtime_sandboxes
    ADD COLUMN inactivity_owner text,
    ADD COLUMN inactivity_policy_enabled boolean,
    ADD COLUMN absolute_limit_at timestamptz,
    ADD COLUMN idle_delete_seconds bigint CHECK (idle_delete_seconds BETWEEN 1 AND 315360000),
    ADD COLUMN idle_delete_at timestamptz,
    ADD CHECK ((inactivity_owner IS NULL)=(inactivity_policy_enabled IS NULL)),
    ADD CHECK (idle_delete_seconds IS NULL OR (inactivity_policy_enabled IS TRUE AND (idle_timeout_seconds IS NULL OR idle_delete_seconds > idle_timeout_seconds))),
    ADD CHECK (inactivity_policy_enabled IS NOT TRUE OR idle_action IS NOT DISTINCT FROM 'stop'),
    ADD CHECK (inactivity_owner IS NULL OR provider_kind='native_firecracker');

-- runtime_sandbox_lifecycle_clocks runs first, setting last_activity_at on RUNNING.
CREATE FUNCTION sandbox_inactivity_clock() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.idle_delete_at := NEW.last_activity_at + NEW.idle_delete_seconds * interval '1 second';
    RETURN NEW;
END;
$$;
CREATE TRIGGER sandbox_inactivity_clock
    BEFORE INSERT OR UPDATE OF state,last_activity_at,idle_delete_seconds
    ON runtime_sandboxes FOR EACH ROW
    WHEN (NEW.inactivity_owner IS NOT NULL) EXECUTE FUNCTION sandbox_inactivity_clock();
CREATE INDEX sandbox_inactivity_delete_due ON runtime_sandboxes(idle_delete_at,tenant_id,id)
    WHERE idle_delete_at IS NOT NULL AND state <> 'DELETED';
