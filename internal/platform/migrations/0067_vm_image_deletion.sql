-- Tombstones preserve revision numbers, plan/probe provenance and audits.
ALTER TABLE vm_image_revisions
 DROP CONSTRAINT vm_image_revisions_state_check,
 ADD CONSTRAINT vm_image_revisions_state_check CHECK
 (state IN ('uploading','queued','building','verifying','verified','published','disabled','revoked','failed','cancelled','deleting','delete_failed','deleted'));
CREATE INDEX vm_image_deleting ON vm_image_revisions(updated_at) WHERE state='deleting';
CREATE INDEX sandbox_image_dependency ON runtime_sandboxes(tenant_id,template_revision_id);
