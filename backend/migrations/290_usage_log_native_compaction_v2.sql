-- V07-T41: mark usage rows positively identified as native OpenAI remote compaction v2.
-- Orthogonal to the transport request_type (stream/sync/ws_v2) and never used for billing.
ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS native_compaction_v2 BOOLEAN NOT NULL DEFAULT FALSE;

COMMENT ON COLUMN usage_logs.native_compaction_v2 IS
    'True only when the request was identified at runtime as native OpenAI remote compaction v2';
