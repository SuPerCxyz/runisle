-- The revision identifier is also the opaque Host job ID. Neither storage paths
-- nor initialization scripts are persisted in public metadata or audit records.
CREATE TABLE vm_image_revisions (
 tenant_id text NOT NULL REFERENCES tenants(id),
 id text NOT NULL,
 image_id text NOT NULL,
 revision integer NOT NULL CHECK(revision>0),
 kind text NOT NULL CHECK(kind IN ('base','custom')),
 owner_id text NOT NULL,
 actor_id text NOT NULL,
 key_id text NOT NULL,
 parent_id text,
 state text NOT NULL CHECK(state IN ('uploading','queued','building','verifying','verified','published','disabled','revoked','failed','cancelled')),
 current_release boolean NOT NULL DEFAULT false,
 version integer NOT NULL DEFAULT 1,
 document jsonb NOT NULL,
 script_sha256 text NOT NULL,
 receipt jsonb,
 reservation bigint NOT NULL CHECK(reservation>=0),
 expires_at timestamptz,
 cleanup_pending boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(tenant_id,id),
 UNIQUE(tenant_id,image_id,revision),
 FOREIGN KEY(tenant_id,parent_id) REFERENCES vm_image_revisions(tenant_id,id),
 FOREIGN KEY(tenant_id,owner_id) REFERENCES tenant_memberships(tenant_id,user_id),
 CHECK ((kind='custom')=(parent_id IS NOT NULL)),
 CHECK (NOT current_release OR state='published')
);
CREATE UNIQUE INDEX vm_image_current ON vm_image_revisions(tenant_id,image_id) WHERE current_release;
CREATE INDEX vm_image_pending ON vm_image_revisions(updated_at) WHERE state IN ('queued','building','verifying','uploading') OR cleanup_pending;
-- Preserve plan -> probe FKs and enforce exactly one provenance source.
ALTER TABLE environment_image_probes
 ADD COLUMN factory_revision_id text,
 DROP CONSTRAINT environment_image_probes_check,
 ALTER COLUMN operation_id DROP NOT NULL,
 ADD FOREIGN KEY(tenant_id,factory_revision_id) REFERENCES vm_image_revisions(tenant_id,id),
 ADD CONSTRAINT image_probe_provenance CHECK (num_nonnulls(factory_revision_id,sandbox_id,image_build_id)=1 AND ((factory_revision_id IS NULL AND operation_id IS NOT NULL)
 OR (factory_revision_id IS NOT NULL AND factory_revision_id=template_revision_id AND sandbox_id IS NULL AND operation_id IS NULL AND outcome='verified')));
