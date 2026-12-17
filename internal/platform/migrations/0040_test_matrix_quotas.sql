-- The previous resolver cannot complete work once its worker is replaced.
-- Keep the previous schema intact so that worker can drain the queue first.
LOCK TABLE test_runs IN SHARE ROW EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM test_runs WHERE state IN ('queued','planning','running','cancelling'))
        OR EXISTS (SELECT 1 FROM operations WHERE (kind='test.run' OR parent_test_operation_id IS NOT NULL)
            AND status IN ('pending','running','cancel_requested')) THEN
        RAISE EXCEPTION 'Drain active TestRuns and their child operations with the previous worker before applying 0040';
    END IF;
END;
$$;

CREATE TABLE test_matrix_quotas (
    tenant_id text PRIMARY KEY REFERENCES tenants(id),
    max_cells integer NOT NULL DEFAULT 24 CHECK (max_cells BETWEEN 1 AND 24),
    parallelism_limit integer NOT NULL DEFAULT 4 CHECK (parallelism_limit BETWEEN 1 AND 4),
    max_platform_attempts integer NOT NULL DEFAULT 2 CHECK (max_platform_attempts BETWEEN 1 AND 2),
    timeout_seconds integer NOT NULL DEFAULT 86400 CHECK (timeout_seconds BETWEEN 1 AND 86400),
    version integer NOT NULL DEFAULT 1 CHECK (version > 0)
);
-- Serialize tenant creation with this backfill so rolling upgrades cannot skip a tenant.
LOCK TABLE tenants IN SHARE ROW EXCLUSIVE MODE;
CREATE FUNCTION initialize_test_matrix_quota() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO test_matrix_quotas(tenant_id) VALUES(NEW.id);
    RETURN NEW;
END;
$$;
CREATE TRIGGER tenant_test_matrix_quota
    AFTER INSERT ON tenants FOR EACH ROW EXECUTE FUNCTION initialize_test_matrix_quota();

INSERT INTO test_matrix_quotas(tenant_id) SELECT id FROM tenants;
