-- Add long_context_billing_applied flag to usage_logs so long-context tier billing
-- is persisted end-to-end and surfaced on usage log reads (V10-R22).
ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS long_context_billing_applied BOOLEAN NOT NULL DEFAULT FALSE;
