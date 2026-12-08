-- 311_ops_system_log_filter_indexes_notx.sql
-- Non-transactional migration for ops_system_logs composite filter indexes.
-- Any INVALID index left by a prior failed run is dropped by migrations_runner.go before executing.

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_ops_system_logs_host_created_at
  ON ops_system_logs (host, created_at DESC);

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_ops_system_logs_api_key_id_created_at
  ON ops_system_logs (api_key_id, created_at DESC);
