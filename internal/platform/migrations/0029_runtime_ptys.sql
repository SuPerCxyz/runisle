ALTER TABLE runtime_sandboxes ADD COLUMN guest_pty_ready boolean NOT NULL DEFAULT false;

CREATE TABLE runtime_ptys (
    tenant_id text NOT NULL,
    id text NOT NULL,
    sandbox_id text NOT NULL,
    owner_id text NOT NULL,
    incarnation_id text NOT NULL,
    ownership_generation bigint NOT NULL,
    deadline_at timestamptz NOT NULL,
    rows integer NOT NULL CHECK (rows BETWEEN 1 AND 1000),
    cols integer NOT NULL CHECK (cols BETWEEN 1 AND 1000),
    resize_generation bigint NOT NULL DEFAULT 0,
    opened boolean NOT NULL DEFAULT false,
    close_operation_id text,
    closed_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,id),
    FOREIGN KEY (tenant_id,sandbox_id) REFERENCES runtime_sandboxes(tenant_id,id),
    FOREIGN KEY (tenant_id,owner_id) REFERENCES tenant_memberships(tenant_id,user_id),
    FOREIGN KEY (tenant_id,close_operation_id) REFERENCES operations(tenant_id,id)
);
