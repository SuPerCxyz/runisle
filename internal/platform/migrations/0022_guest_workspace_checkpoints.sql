ALTER TABLE operations ADD COLUMN result_checkpoint jsonb CHECK (result_checkpoint IS NULL OR jsonb_typeof(result_checkpoint) = 'object');
