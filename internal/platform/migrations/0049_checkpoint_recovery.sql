-- Existing checkpoint rows remain immutable. An absent receipt is unknown.
ALTER TABLE runtime_sandboxes
  ADD COLUMN checkpoint_before_delete boolean NOT NULL DEFAULT true,
  ADD COLUMN checkpoint_attempt_at timestamptz,
  ADD COLUMN checkpoint_attempt_deadline timestamptz,
  ADD COLUMN checkpoint_confirmed_at timestamptz;
CREATE INDEX runtime_checkpoints_due ON runtime_sandboxes (tenant_id,runtime_instance_id,checkpoint_attempt_at)
  WHERE state='RUNNING' AND workspace_id IS NOT NULL AND desired_state='RUNNING';

ALTER TABLE workspaces
  ADD COLUMN checkpoint_error text,
  ADD COLUMN checkpoint_failed_at timestamptz,
  ADD COLUMN unconfirmed_generation integer CHECK (unconfirmed_generation >= 0),
  ADD COLUMN unconfirmed_since timestamptz,
  ADD COLUMN unconfirmed_until timestamptz,
  ADD COLUMN recovery_reason text CHECK (recovery_reason IN ('SAVE_FAILED_RETAINED', 'RECOVERY_REQUIRED'));
