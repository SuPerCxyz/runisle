ALTER TABLE runtime_sandboxes ADD COLUMN disk_size_mb integer NOT NULL DEFAULT 512 CHECK (disk_size_mb BETWEEN 512 AND 1048576);
