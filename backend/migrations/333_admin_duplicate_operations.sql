CREATE TABLE IF NOT EXISTS admin_duplicate_operations (
    operation_id VARCHAR(64) PRIMARY KEY,
    resource_kind VARCHAR(40) NOT NULL,
    fingerprint VARCHAR(64) NOT NULL,
    target_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
