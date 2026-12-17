-- Run while the old API, workers, stdio processes and preview proxy are stopped.
-- Keep every historical mapping. Never return a stale credential on replay.
WITH revoked AS (
    UPDATE runtime_port_mappings SET
        revoked_at=coalesce(revoked_at,clock_timestamp()),
        ticket_hash=NULL,ticket_path=NULL,ticket_until=NULL
    WHERE revoked_at IS NULL OR ticket_hash IS NOT NULL
    RETURNING tenant_id,id
)
INSERT INTO audit_logs(tenant_id,id,actor_id,action,resource_id,request_id,outcome)
SELECT tenant_id,'audit_' || replace(gen_random_uuid()::text,'-',''),
    'system:migration','sandbox.port.retired',id,'migration_0061','revoked'
FROM revoked;

UPDATE runtime_sandboxes
SET network_policy_id='isolated',network_generation=network_generation+1,version=version+1
WHERE network_policy_id='isolated-preview';

ALTER TABLE runtime_port_mappings ADD CONSTRAINT retired_guest_ingress
    CHECK (revoked_at IS NOT NULL AND ticket_hash IS NULL AND ticket_path IS NULL AND ticket_until IS NULL);
ALTER TABLE runtime_sandboxes ADD CONSTRAINT retired_preview_policy
    CHECK (network_policy_id<>'isolated-preview');

-- DB state does not prove a V3 relay exited. Require positive endpoint
-- cleanup evidence before settling the resource as closed.
UPDATE test_service_bindings SET state='unverified' WHERE state IN ('reserved','active');
ALTER TABLE test_service_bindings ADD CONSTRAINT retired_cross_vm_routes
    CHECK (state IN ('unverified','closed'));
