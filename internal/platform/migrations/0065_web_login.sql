-- Existing API keys retain their meaning. Web grants share the same revocation
-- and worker fencing boundary, but cannot authenticate a bearer request.
ALTER TABLE api_keys
    ADD COLUMN credential_kind text NOT NULL DEFAULT 'api_key',
    ADD COLUMN web_origin text,
    ADD CONSTRAINT api_key_kind CHECK (
      (credential_kind='api_key' AND web_origin IS NULL) OR
      (credential_kind='web_session' AND web_origin IS NOT NULL AND web_origin LIKE 'https://%' AND prefix=''));

CREATE TABLE web_credentials (
    tenant_id text NOT NULL,
    user_id text NOT NULL,
    username text NOT NULL CHECK (username ~ '^[a-z][a-z0-9_.-]{2,31}$'),
    salt bytea NOT NULL CHECK (octet_length(salt)=32),
    derived_key bytea NOT NULL CHECK (octet_length(derived_key)=32),
    rounds integer NOT NULL CHECK (rounds BETWEEN 600000 AND 2000000),
    must_change boolean NOT NULL DEFAULT true,
    version integer NOT NULL DEFAULT 1 CHECK (version>0),
    suspended boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY(tenant_id,user_id),
    UNIQUE(tenant_id,username),
    FOREIGN KEY (tenant_id,user_id) REFERENCES tenant_memberships(tenant_id,user_id)
);

-- Bounded buckets: a tenant-wide counter plus at most 4096 shared name buckets.
CREATE TABLE web_login_limits (
    tenant_id text NOT NULL REFERENCES tenants(id),
    bucket text NOT NULL,
    window_start timestamptz NOT NULL,
    attempts integer NOT NULL CHECK (attempts>=0),
    PRIMARY KEY (tenant_id,bucket)
);
