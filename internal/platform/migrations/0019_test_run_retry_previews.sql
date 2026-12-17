ALTER TABLE test_matrix_previews
    ADD COLUMN derived_from_run_id text,
    ADD COLUMN original_required_total integer CHECK (original_required_total BETWEEN 0 AND 200),
    ADD CHECK ((derived_from_run_id IS NULL) = (original_required_total IS NULL)),
    ADD FOREIGN KEY (tenant_id,project_id,derived_from_run_id) REFERENCES test_runs(tenant_id,project_id,id);
