ALTER TABLE runtime_sandboxes
    ADD COLUMN provider_pause_mode text CHECK (provider_pause_mode IN ('full', 'filesystem')),
    ADD COLUMN provider_paused_retention_seconds bigint CHECK (provider_paused_retention_seconds >= 0);
