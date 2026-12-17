-- envd does not deduplicate stdin or replay terminal output. Store a dispatch
-- fence and acknowledged cursors. Never store input bytes or terminal output.
ALTER TABLE runtime_ptys
    ADD COLUMN envd_open_dispatched boolean NOT NULL DEFAULT false,
    ADD COLUMN envd_input_pending boolean NOT NULL DEFAULT false,
    ADD COLUMN envd_next_input bigint NOT NULL DEFAULT 0 CHECK (envd_next_input>=0),
    ADD COLUMN envd_output_cursor bigint NOT NULL DEFAULT 0 CHECK (envd_output_cursor>=0),
    ADD COLUMN envd_stream text NOT NULL DEFAULT '';
ALTER TABLE runtime_executions ADD COLUMN envd_supervised boolean NOT NULL DEFAULT false;
ALTER TABLE runtime_ptys ADD COLUMN envd_authority text NOT NULL DEFAULT '';
