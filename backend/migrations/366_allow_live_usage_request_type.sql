-- Allow request_type=5 (live) in usage_logs table.
-- Based on V07 migration 285 (IN (0, 1, 2, 3, 4)), widen the CHECK constraint
-- to 0..5 using NOT VALID followed by a separate VALIDATE CONSTRAINT so writes
-- are not blocked while existing rows are verified.

ALTER TABLE usage_logs
    DROP CONSTRAINT IF EXISTS usage_logs_request_type_check;

ALTER TABLE usage_logs
    ADD CONSTRAINT usage_logs_request_type_check
    CHECK (request_type >= 0 AND request_type <= 5) NOT VALID;

ALTER TABLE usage_logs
    VALIDATE CONSTRAINT usage_logs_request_type_check;
