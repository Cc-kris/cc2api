-- Store the first qualifying completion observation separately from immutable billing inputs.
-- Legacy tasks and tasks not yet observed complete remain NULL; no backfill.
ALTER TABLE grok_video_task_bindings ADD COLUMN IF NOT EXISTS first_completed_at TIMESTAMPTZ;
