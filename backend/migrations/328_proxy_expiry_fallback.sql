ALTER TABLE proxies
    ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ NULL,
    ADD COLUMN IF NOT EXISTS fallback_mode VARCHAR(20) NOT NULL DEFAULT 'none',
    ADD COLUMN IF NOT EXISTS backup_proxy_id BIGINT NULL,
    ADD COLUMN IF NOT EXISTS expiry_warn_days INT NOT NULL DEFAULT 7;

ALTER TABLE accounts
    ADD COLUMN IF NOT EXISTS proxy_fallback_origin_id BIGINT NULL;

ALTER TABLE proxies
    DROP CONSTRAINT IF EXISTS proxies_fallback_mode_check,
    DROP CONSTRAINT IF EXISTS proxies_backup_proxy_id_fkey;

ALTER TABLE proxies
    ADD CONSTRAINT proxies_fallback_mode_check
        CHECK (fallback_mode IN ('none', 'proxy', 'direct')),
    ADD CONSTRAINT proxies_backup_proxy_id_fkey
        FOREIGN KEY (backup_proxy_id) REFERENCES proxies(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS proxies_expires_at_idx ON proxies (expires_at);
CREATE INDEX IF NOT EXISTS proxies_backup_proxy_id_idx ON proxies (backup_proxy_id);
