CREATE INDEX CONCURRENTLY IF NOT EXISTS accounts_proxy_fallback_origin_id_idx
    ON accounts (proxy_fallback_origin_id);
