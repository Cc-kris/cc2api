-- Allow request_type=4 (cyber_policy blocked) in usage_logs table
-- This migration adds "4" (RequestTypeCyberBlocked) to the CHECK constraint
-- on usage_logs.request_type, allowing upstream cyber_policy events to be
-- recorded as zero-token, non-billable usage rows.

ALTER TABLE usage_logs DROP CONSTRAINT IF EXISTS usage_logs_request_type_check;

ALTER TABLE usage_logs ADD CONSTRAINT usage_logs_request_type_check
    CHECK (request_type IN (0, 1, 2, 3, 4)) NOT VALID;
