ALTER TABLE groups ADD COLUMN IF NOT EXISTS video_model_prices JSONB;
COMMENT ON COLUMN groups.video_model_prices IS 'Video USD/second overrides by model family and resolution';
