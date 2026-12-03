-- V07-T34: Add OpenAI Fast service tier flags to groups table
-- force_openai_fast: Force all requests in this group to use OpenAI Fast tier
-- free_openai_fast: Bill customers using OpenAI Fast at Standard tier rates (subsidy)

-- Migration using idempotent ALTER TABLE + COMMENT ON COLUMN pattern
-- Both columns default to FALSE; only OpenAI platform supports these flags

ALTER TABLE groups ADD COLUMN IF NOT EXISTS force_openai_fast BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE groups ADD COLUMN IF NOT EXISTS free_openai_fast BOOLEAN NOT NULL DEFAULT FALSE;
COMMENT ON COLUMN groups.force_openai_fast IS 'Force OpenAI Fast service tier for group requests';
COMMENT ON COLUMN groups.free_openai_fast IS 'Bill OpenAI Fast/priority usage at Standard tier rates';
