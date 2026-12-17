-- The public key is scoped to an administrator-approved issuer. A key
-- which has been retired is not accepted as a new registration.
CREATE TABLE application_issuers (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id text NOT NULL,
    namespace text NOT NULL,
    public_key bytea NOT NULL CHECK (length(public_key)=32),
    predecessor_id text,
    issued_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz,
    version integer NOT NULL DEFAULT 1,
    PRIMARY KEY(tenant_id,id),
    UNIQUE(tenant_id,public_key),
    UNIQUE(tenant_id,predecessor_id),
    FOREIGN KEY(tenant_id,predecessor_id) REFERENCES application_issuers(tenant_id,id)
);
CREATE UNIQUE INDEX application_issuer_active ON application_issuers(tenant_id,namespace) WHERE revoked_at IS NULL;
CREATE UNIQUE INDEX application_issuer_origin ON application_issuers(tenant_id,namespace) WHERE predecessor_id IS NULL;

-- A signed statement may be exchanged once. The statement, stable app
-- identifier and raw nonce are never stored in the database.
CREATE TABLE application_proofs (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    id text NOT NULL,
    issuer_id text NOT NULL,
    user_id text NOT NULL,
    key_id text NOT NULL,
    project_version integer NOT NULL,
    nonce_hash bytea NOT NULL CHECK (length(nonce_hash)=32),
    identity_hash bytea NOT NULL CHECK (length(identity_hash)=32),
    bind_before timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    identity_id text,
    PRIMARY KEY(tenant_id,id),
    UNIQUE(tenant_id,issuer_id,nonce_hash),
    UNIQUE(tenant_id,project_id,identity_id),
    FOREIGN KEY(tenant_id,project_id) REFERENCES projects(tenant_id,id),
    FOREIGN KEY(tenant_id,project_id,identity_id) REFERENCES project_identities(tenant_id,project_id,id),
    FOREIGN KEY(tenant_id,issuer_id) REFERENCES application_issuers(tenant_id,id),
    FOREIGN KEY(tenant_id,user_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY(tenant_id,key_id) REFERENCES api_keys(tenant_id,id)
);
CREATE INDEX application_proof_issuer ON application_proofs(tenant_id,issuer_id,project_id);

-- All lookups, including indirect matches for applications with multiple
-- projects, must go through the same proof and issuer lifecycle.
CREATE VIEW active_application_identities AS
 SELECT i.tenant_id,i.project_id,i.id,i.identity_key_hash,i.evidence_ref,i.issuer_namespace,a.id AS issuer_id,
  least(i.expires_at,proof.expires_at,a.expires_at) AS valid_until
 FROM project_identities i JOIN application_proofs proof
 ON (i.tenant_id,i.project_id,i.id,i.evidence_ref,i.identity_key_hash)=(proof.tenant_id,proof.project_id,proof.identity_id,proof.id,proof.identity_hash)
 JOIN application_issuers a ON (proof.tenant_id,proof.issuer_id,i.issuer_namespace)=(a.tenant_id,a.id,a.namespace)
 WHERE i.kind='external_application' AND i.issuer_instance='application_registry'
  AND i.revoked_at IS NULL AND i.expires_at>clock_timestamp() AND proof.expires_at>clock_timestamp()
  AND a.revoked_at IS NULL AND a.expires_at>clock_timestamp();
