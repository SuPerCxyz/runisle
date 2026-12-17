-- Artifacts have an independent per-account quota and default to permanent retention.
ALTER TABLE tenant_memberships
  ADD COLUMN artifact_quota_bytes bigint NOT NULL DEFAULT 10737418240 CHECK (artifact_quota_bytes >= 0);

ALTER TABLE sandbox_artifacts DROP CONSTRAINT IF EXISTS sandbox_artifacts_size_bytes_check;
ALTER TABLE sandbox_artifacts
  ADD CONSTRAINT sandbox_artifacts_size_bytes_check CHECK (size_bytes BETWEEN 0 AND 10737418240);

ALTER TABLE sandbox_artifacts ALTER COLUMN expires_at DROP NOT NULL;
-- Only completed, still-visible ready artifacts become permanent. Expired and
-- already-swept rows are not restored.
UPDATE sandbox_artifacts
  SET expires_at=NULL
  WHERE ready AND expires_at IS NOT NULL AND expires_at>clock_timestamp();
ALTER TABLE sandbox_artifacts
  ALTER COLUMN expires_at SET DEFAULT clock_timestamp()+interval '6 hours';

ALTER TABLE sandbox_artifacts
  ADD COLUMN chunk_size bigint CHECK (chunk_size IS NULL OR chunk_size BETWEEN 1 AND 8388608),
  ADD COLUMN chunk_digests jsonb CHECK (chunk_digests IS NULL OR jsonb_typeof(chunk_digests)='array'),
  ADD COLUMN file_version text;
