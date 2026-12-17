CREATE TABLE image_builds (
    tenant_id text NOT NULL,
    id text NOT NULL,
    operation_id text NOT NULL,
    name text NOT NULL,
    runtime_instance_id text NOT NULL,
    recipe_artifact_id text NOT NULL,
    recipe_sha256 text NOT NULL CHECK(recipe_sha256 ~ '^[a-f0-9]{64}$'),
    recipe jsonb NOT NULL,
    state text NOT NULL CHECK(state IN ('queued','building','validating','succeeded','failed','cancelled')),
    result_template_revision_id text,
    candidate jsonb,
    verification_guest_id text,
    guest_termination_accepted boolean NOT NULL DEFAULT false,
    guest_termination_observed boolean NOT NULL DEFAULT false,
    reconciliation_required boolean NOT NULL DEFAULT false,
    log_id text NOT NULL,
    logs jsonb NOT NULL DEFAULT '[]',
    verification_id text,
    verification jsonb,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(tenant_id,id),
    UNIQUE(tenant_id,operation_id),
    UNIQUE(tenant_id,id,operation_id,result_template_revision_id),
    FOREIGN KEY(tenant_id,operation_id) REFERENCES operations(tenant_id,id),
    FOREIGN KEY(tenant_id,result_template_revision_id) REFERENCES environment_images(tenant_id,template_revision_id),
    CHECK((state='succeeded')=(result_template_revision_id IS NOT NULL)),
    CHECK(state<>'succeeded' OR (verification_id IS NOT NULL AND verification IS NOT NULL
        AND guest_termination_accepted AND guest_termination_observed))
);
CREATE UNIQUE INDEX image_build_slots ON image_builds(tenant_id,runtime_instance_id,recipe_sha256)
    WHERE reconciliation_required OR state IN ('queued','building','validating','succeeded');
CREATE UNIQUE INDEX image_build_native_slots ON image_builds(runtime_instance_id)
    WHERE recipe->>'provider_kind'='native_firecracker'
      AND (reconciliation_required OR state IN ('queued','building','validating','succeeded'));
CREATE INDEX image_builds_by_time ON image_builds(tenant_id,created_at DESC,id DESC);

-- 构建探针属于专用临时来宾，无权伪造一个项目沙箱或覆盖已有探针。
ALTER TABLE environment_image_probes
    ALTER COLUMN sandbox_id DROP NOT NULL,
    ADD COLUMN image_build_id text,
    ADD CHECK ((sandbox_id IS NULL) <> (image_build_id IS NULL)),
    ADD FOREIGN KEY(tenant_id,image_build_id,operation_id,template_revision_id)
        REFERENCES image_builds(tenant_id,id,operation_id,result_template_revision_id);
