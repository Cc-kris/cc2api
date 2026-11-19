-- Existing NULL rows may already have been billed at creation by older app versions.
ALTER TABLE grok_video_task_bindings ADD COLUMN IF NOT EXISTS billing_snapshot JSONB;

COMMENT ON COLUMN grok_video_task_bindings.billing_snapshot IS
  'Immutable create-time inputs for deferred video settlement. NULL denotes legacy create-time billing; never backfill.';
