-- Each approval covers one signed Connector instance, principal, project and
-- registered source. No workstation path or reusable secret is persisted.
CREATE TABLE connector_identities (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    identity_id text NOT NULL,
    connector_id text NOT NULL,
    user_id text NOT NULL,
    key_id text NOT NULL,
    membership_version integer NOT NULL,
    project_grant text NOT NULL,
    input_id text NOT NULL,
    input_kind text NOT NULL CHECK (input_kind IN ('directory','git')),
    directory_hash bytea NOT NULL CHECK (length(directory_hash)=32),
    public_key bytea NOT NULL CHECK (length(public_key)=32),
    token_hash bytea NOT NULL CHECK (length(token_hash)=32),
    PRIMARY KEY(tenant_id,connector_id),
    UNIQUE(tenant_id,project_id,identity_id),
    UNIQUE(tenant_id,public_key),
    UNIQUE(tenant_id,token_hash),
    FOREIGN KEY(tenant_id,project_id,identity_id) REFERENCES project_identities(tenant_id,project_id,id),
    FOREIGN KEY(tenant_id,user_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY(tenant_id,key_id) REFERENCES api_keys(tenant_id,id)
);

-- Removing a user, replacing their project grant or revoking the API key
-- permanently retires their Connector instances. Re-adding a principal does
-- not reinstate an old directory approval.
CREATE FUNCTION revoke_connector_grants() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    WITH revoked AS (
      UPDATE project_identities i SET revoked_at=clock_timestamp(), version=version+1
      FROM connector_identities c
      WHERE (i.tenant_id,i.project_id,i.id)=(c.tenant_id,c.project_id,c.identity_id)
        AND c.tenant_id=OLD.tenant_id AND c.user_id=OLD.user_id AND i.revoked_at IS NULL
        AND CASE TG_TABLE_NAME
          WHEN 'api_keys' THEN c.key_id=to_jsonb(OLD)->>'id'
          WHEN 'project_members' THEN c.project_id=to_jsonb(OLD)->>'project_id' AND c.project_grant=to_jsonb(OLD)->>'secret_grant_id'
          ELSE true END
      RETURNING i.tenant_id,i.project_id,i.id
    ), logged AS (
      INSERT INTO audit_logs(tenant_id,id,actor_id,action,resource_id,request_id,outcome)
        SELECT r.tenant_id,'audit_'||gen_random_uuid()::text,'system:connector','connector.revoke',
          r.id,'req_'||gen_random_uuid()::text,'authorization_changed' FROM revoked r
    )
    UPDATE projects p SET version=version+1,updated_at=clock_timestamp()
      WHERE (p.tenant_id,p.id) IN (SELECT tenant_id,project_id FROM revoked);
    RETURN NULL;
END;
$$;
CREATE TRIGGER connector_project_grant AFTER UPDATE OR DELETE ON project_members
  FOR EACH ROW EXECUTE FUNCTION revoke_connector_grants();
CREATE TRIGGER connector_tenant_grant AFTER UPDATE ON tenant_memberships
  FOR EACH ROW WHEN (NEW.version IS DISTINCT FROM OLD.version OR NEW.revoked_at IS DISTINCT FROM OLD.revoked_at) EXECUTE FUNCTION revoke_connector_grants();
CREATE TRIGGER connector_key_grant AFTER UPDATE OF revoked_at ON api_keys
  FOR EACH ROW WHEN (NEW.revoked_at IS NOT NULL) EXECUTE FUNCTION revoke_connector_grants();
