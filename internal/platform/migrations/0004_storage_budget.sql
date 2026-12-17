ALTER TABLE tenants ADD COLUMN object_quota_bytes bigint NOT NULL DEFAULT 8589934592 CHECK (object_quota_bytes >= 0);

CREATE TABLE object_upload_reservations (
    tenant_id text NOT NULL,
    id text NOT NULL CHECK (id ~ '^pending_[a-z0-9]+$'),
    upload_id text NOT NULL,
    digest text NOT NULL CHECK (digest ~ '^[a-f0-9]{64}$'),
    size_bytes bigint NOT NULL CHECK (size_bytes BETWEEN 0 AND 8388608),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, upload_id) REFERENCES uploads(tenant_id, id)
);
CREATE INDEX object_upload_reservation_expiry ON object_upload_reservations(expires_at);
CREATE INDEX object_upload_reservation_digest ON object_upload_reservations(tenant_id, digest);

CREATE TABLE object_archive_reservations (
    tenant_id text NOT NULL REFERENCES tenants(id),
    id text NOT NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
    expires_at timestamptz NOT NULL DEFAULT (clock_timestamp()+interval '2 minutes'),
    PRIMARY KEY (tenant_id, id)
);
CREATE INDEX object_archive_reservation_expiry ON object_archive_reservations(expires_at);
