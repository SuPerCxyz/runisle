-- Reusable tenant outbound policy definitions. Built-ins are virtual unless an
-- administrator overrides them, so they resolve for every existing and future
-- tenant without seeding rows.
CREATE TABLE outbound_policies (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id text NOT NULL,
    scope text NOT NULL CHECK (scope IN ('shared','personal')),
    owner_id text,
    built_in boolean NOT NULL DEFAULT false,
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    version integer NOT NULL CHECK (version > 0),
    policy jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id,id),
    CHECK ((scope = 'personal' AND owner_id IS NOT NULL) OR (scope = 'shared' AND owner_id IS NULL)),
    CHECK (NOT built_in OR (scope = 'shared' AND owner_id IS NULL)),
    FOREIGN KEY (tenant_id,owner_id) REFERENCES tenant_memberships(tenant_id,user_id)
);
CREATE INDEX outbound_policies_owner ON outbound_policies(tenant_id,scope,owner_id);
CREATE INDEX outbound_policies_list ON outbound_policies(tenant_id,built_in DESC,scope,name,id);

ALTER TABLE project_outbound_policies ADD COLUMN outbound_policy_id text;
ALTER TABLE sandbox_guest_settings ADD COLUMN outbound_policy_id text;
CREATE INDEX project_outbound_policy_ref ON project_outbound_policies(tenant_id,outbound_policy_id) WHERE outbound_policy_id IS NOT NULL;
CREATE INDEX sandbox_outbound_policy_ref ON sandbox_guest_settings(tenant_id,outbound_policy_id) WHERE outbound_policy_id IS NOT NULL;
