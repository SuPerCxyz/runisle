-- Keys approved for external applications cannot sign test suite assertions.
ALTER TABLE application_issuers ADD COLUMN purpose text NOT NULL DEFAULT 'external_application'
    CHECK (purpose IN ('external_application','test_suite'));
ALTER TABLE application_proofs ADD COLUMN replaces_identity_id text;

-- This index maps one external suite to exactly one current project. Keep
-- the old proofs forever for replay and revocation checks.
CREATE TABLE suite_identity_owners (
    tenant_id text NOT NULL,
    namespace text NOT NULL,
    identity_hash bytea NOT NULL CHECK (length(identity_hash)=32),
    project_id text NOT NULL,
    identity_id text NOT NULL,
    PRIMARY KEY (tenant_id,namespace,identity_hash),
    FOREIGN KEY (tenant_id,project_id,identity_id) REFERENCES project_identities(tenant_id,project_id,id)
);

CREATE VIEW active_suite_identities AS
 SELECT i.tenant_id,i.project_id,i.id,i.identity_key_hash,i.evidence_ref,i.issuer_namespace,a.id AS issuer_id,
  least(i.expires_at,proof.expires_at,a.expires_at) AS valid_until
 FROM project_identities i JOIN application_proofs proof
 ON (i.tenant_id,i.project_id,i.id,i.evidence_ref,i.identity_key_hash)=(proof.tenant_id,proof.project_id,proof.identity_id,proof.id,proof.identity_hash)
 JOIN application_issuers a ON (proof.tenant_id,proof.issuer_id,i.issuer_namespace)=(a.tenant_id,a.id,a.namespace)
 JOIN suite_identity_owners m ON (i.tenant_id,i.project_id,i.id,i.issuer_namespace,i.identity_key_hash)
   =(m.tenant_id,m.project_id,m.identity_id,m.namespace,m.identity_hash)
 WHERE i.kind='test_suite' AND i.issuer_instance='signed_suite_registry' AND a.purpose='test_suite'
  AND i.revoked_at IS NULL AND i.expires_at>clock_timestamp() AND proof.expires_at>clock_timestamp()
  AND a.revoked_at IS NULL AND a.expires_at>clock_timestamp();

CREATE VIEW active_issued_identities AS
 SELECT 'test_suite'::text AS kind,s.* FROM active_suite_identities s
 UNION ALL SELECT 'external_application'::text AS kind,i.* FROM active_application_identities i
 JOIN application_issuers a ON (i.tenant_id,i.issuer_id)=(a.tenant_id,a.id) AND a.purpose='external_application';

-- Reproduce all signed fields from durable immutable references. The
-- per-binding private signing key is transient, never stored.
CREATE TABLE signed_manifest_bindings (
    tenant_id text NOT NULL,
    project_id text NOT NULL,
    identity_id text NOT NULL,
    revision_id text NOT NULL,
    project_version integer NOT NULL CHECK (project_version>0),
    signer bytea NOT NULL CHECK (length(signer)=32),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY(tenant_id,project_id,identity_id),
    UNIQUE(tenant_id,signer),
    FOREIGN KEY(tenant_id,project_id,identity_id) REFERENCES project_identities(tenant_id,project_id,id),
    FOREIGN KEY(tenant_id,project_id,revision_id) REFERENCES project_revision_manifests(tenant_id,project_id,id)
);
CREATE UNIQUE INDEX signed_manifest_ref ON project_identities(tenant_id,evidence_ref)
    WHERE issuer_instance='signed_manifest' AND kind='platform_manifest';
