-- Both profiles retain the provider's isolated egress and private ingress.
-- Only isolated-preview may issue a single-use authorization for a Guest GET.
ALTER TABLE runtime_sandboxes
    ADD COLUMN network_policy_id text NOT NULL DEFAULT 'isolated'
        CHECK(network_policy_id IN ('isolated','isolated-preview')),
    ADD COLUMN network_generation integer NOT NULL DEFAULT 1 CHECK(network_generation > 0);

CREATE TABLE runtime_port_mappings (
    tenant_id text NOT NULL,
    id text NOT NULL,
    sandbox_id text NOT NULL,
    owner_id text NOT NULL,
    key_id text NOT NULL,
    execution_id text NOT NULL,
    incarnation_id text NOT NULL,
    ownership_generation bigint NOT NULL,
    network_generation integer NOT NULL,
    guest_port integer NOT NULL CHECK (guest_port IN (3000,4173,5173,8000,8080,8888)),
    protocol text NOT NULL CHECK (protocol='http'),
    access text NOT NULL CHECK (access IN ('private','authenticated')),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    ticket_hash bytea CHECK(length(ticket_hash)=32),
    ticket_path text,
    ticket_until timestamptz,
    CHECK ((ticket_hash IS NULL AND ticket_path IS NULL AND ticket_until IS NULL)
        OR (ticket_hash IS NOT NULL AND ticket_path IS NOT NULL AND ticket_until IS NOT NULL AND ticket_until<=expires_at)),
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id),
    FOREIGN KEY (tenant_id,owner_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY (tenant_id,key_id) REFERENCES api_keys(tenant_id,id),
    FOREIGN KEY (tenant_id,execution_id) REFERENCES runtime_executions(tenant_id,id)
);
CREATE UNIQUE INDEX runtime_port_ticket ON runtime_port_mappings(ticket_hash) WHERE ticket_hash IS NOT NULL;
CREATE INDEX runtime_port_owner ON runtime_port_mappings(tenant_id,sandbox_id,owner_id,key_id,id) WHERE revoked_at IS NULL;
CREATE INDEX runtime_port_execution ON runtime_port_mappings(tenant_id,execution_id) WHERE revoked_at IS NULL;
CREATE INDEX runtime_port_expiry ON runtime_port_mappings(expires_at);

-- Stop granting access in the same transaction as the lifecycle transition.
-- The materialized revocation remains in force after a pause/resume, rollback
-- of a policy edit by another operator or a subsequent execution on this VM.
CREATE FUNCTION revoke_runtime_ports() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME='runtime_sandboxes' THEN
        UPDATE runtime_port_mappings SET revoked_at=clock_timestamp(),ticket_hash=NULL,ticket_path=NULL,ticket_until=NULL
          WHERE tenant_id=NEW.tenant_id AND sandbox_id=NEW.id AND revoked_at IS NULL;
    ELSIF TG_TABLE_NAME='runtime_executions' THEN
        UPDATE runtime_port_mappings SET revoked_at=clock_timestamp(),ticket_hash=NULL,ticket_path=NULL,ticket_until=NULL
          WHERE tenant_id=NEW.tenant_id AND execution_id=NEW.id AND revoked_at IS NULL;
    ELSE
        UPDATE runtime_port_mappings SET revoked_at=clock_timestamp(),ticket_hash=NULL,ticket_path=NULL,ticket_until=NULL
          WHERE tenant_id=NEW.tenant_id AND key_id=NEW.id AND revoked_at IS NULL;
    END IF;
    RETURN NEW;
END;
$$;
CREATE TRIGGER runtime_port_sandbox AFTER UPDATE ON runtime_sandboxes FOR EACH ROW
    WHEN (OLD.guest_agent_ready AND NOT NEW.guest_agent_ready OR OLD.build_verified AND NOT NEW.build_verified
        OR OLD.state IS DISTINCT FROM NEW.state OR OLD.desired_state IS DISTINCT FROM NEW.desired_state
        OR OLD.active_operation_id IS DISTINCT FROM NEW.active_operation_id
        OR OLD.incarnation_id IS DISTINCT FROM NEW.incarnation_id
        OR OLD.ownership_generation IS DISTINCT FROM NEW.ownership_generation
        OR OLD.provider_sandbox_id IS DISTINCT FROM NEW.provider_sandbox_id
        OR OLD.provider_identity IS DISTINCT FROM NEW.provider_identity
        OR OLD.network_policy_id IS DISTINCT FROM NEW.network_policy_id
        OR OLD.network_generation IS DISTINCT FROM NEW.network_generation)
    EXECUTE FUNCTION revoke_runtime_ports();
CREATE TRIGGER runtime_port_execution_exit AFTER UPDATE OF state ON runtime_executions FOR EACH ROW
    WHEN(OLD.state='running' AND NEW.state<>'running') EXECUTE FUNCTION revoke_runtime_ports();
CREATE TRIGGER runtime_port_key_revoked AFTER UPDATE OF revoked_at ON api_keys FOR EACH ROW
    WHEN(NEW.revoked_at IS NOT NULL) EXECUTE FUNCTION revoke_runtime_ports();
