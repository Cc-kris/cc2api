-- 310_ops_log_filters_and_key_attribution.sql
-- Add queryable host/api_key_id columns to ops_system_logs and nullable
-- valid-key prefix snapshot column to ops_error_logs.
-- Security end-state: stores only nullable 8-char valid-key prefix snapshot,
-- with no separate audit table or plaintext lookup columns.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';

ALTER TABLE ops_system_logs
    ADD COLUMN IF NOT EXISTS host VARCHAR(255);

ALTER TABLE ops_system_logs
    ADD COLUMN IF NOT EXISTS api_key_id BIGINT;

ALTER TABLE ops_error_logs
    ADD COLUMN IF NOT EXISTS api_key_prefix VARCHAR(32);
