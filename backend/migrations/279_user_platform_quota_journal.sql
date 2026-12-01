-- Keep the acknowledgement cursor in the same transaction as quota updates.
-- The singleton is shared across instances consuming the same Redis journal.
CREATE TABLE IF NOT EXISTS user_platform_quota_journal_cursor (
    singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    last_ms BIGINT NOT NULL DEFAULT 0,
    last_seq BIGINT NOT NULL DEFAULT 0
);
INSERT INTO user_platform_quota_journal_cursor (singleton) VALUES (TRUE) ON CONFLICT DO NOTHING;

-- A manual reset need not change the calendar bucket. Separate fences stop a
-- delayed entry from bringing back reset usage without touching other windows.
ALTER TABLE user_platform_quotas
    ADD COLUMN IF NOT EXISTS daily_reset_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS weekly_reset_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS monthly_reset_at TIMESTAMPTZ;
