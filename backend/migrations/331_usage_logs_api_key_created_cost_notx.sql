-- Serve per-key 30-day / today cost sums from the index alone instead of
-- fetching the usage_logs heap rows for every API key list page.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_usage_logs_api_key_created_cost
    ON usage_logs (api_key_id, created_at)
    INCLUDE (actual_cost);
