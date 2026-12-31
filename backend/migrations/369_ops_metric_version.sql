-- Existing buckets (and inserts by v1 writers) use wire status only.
-- V2 writers explicitly stamp effective-status aggregates. Until a bucket
-- is rebuilt, readers fall back to raw for the entire affected interval.
ALTER TABLE ops_metrics_hourly ADD COLUMN IF NOT EXISTS metric_version smallint NOT NULL DEFAULT 1;
ALTER TABLE ops_metrics_daily ADD COLUMN IF NOT EXISTS metric_version smallint NOT NULL DEFAULT 1;

-- Cross-log monitoring ID. Leave historical usage rows NULL; do not touch the billing key.
ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS ops_request_id text;

-- A legacy ON CONFLICT writer updates computed_at but not metric_version.
-- The matching timestamp allows readers to detect these overwrites.
ALTER TABLE ops_metrics_hourly ADD COLUMN IF NOT EXISTS metric_written_at timestamptz;
ALTER TABLE ops_metrics_daily ADD COLUMN IF NOT EXISTS metric_written_at timestamptz;
