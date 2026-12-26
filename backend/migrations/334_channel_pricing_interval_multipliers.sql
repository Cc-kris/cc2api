-- Persist channel interval multipliers for the four token price components.
-- NULL intentionally preserves the historical interval pricing fallback.

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '10min';

ALTER TABLE channel_pricing_intervals
    ADD COLUMN IF NOT EXISTS input_multiplier NUMERIC(12,6),
    ADD COLUMN IF NOT EXISTS output_multiplier NUMERIC(12,6),
    ADD COLUMN IF NOT EXISTS cache_write_multiplier NUMERIC(12,6),
    ADD COLUMN IF NOT EXISTS cache_read_multiplier NUMERIC(12,6);

ALTER TABLE channel_account_stats_pricing_intervals
    ADD COLUMN IF NOT EXISTS input_multiplier NUMERIC(12,6),
    ADD COLUMN IF NOT EXISTS output_multiplier NUMERIC(12,6),
    ADD COLUMN IF NOT EXISTS cache_write_multiplier NUMERIC(12,6),
    ADD COLUMN IF NOT EXISTS cache_read_multiplier NUMERIC(12,6);

DO $$
DECLARE
    table_name text;
    column_name text;
    constraint_name text;
BEGIN
    FOREACH table_name IN ARRAY ARRAY['channel_pricing_intervals', 'channel_account_stats_pricing_intervals'] LOOP
        FOREACH column_name IN ARRAY ARRAY['input_multiplier', 'output_multiplier', 'cache_write_multiplier', 'cache_read_multiplier'] LOOP
            -- Stay below PostgreSQL's 63-byte identifier limit so replay can
            -- find the same constraint without identifier truncation.
            constraint_name := table_name || '_' || replace(column_name, '_multiplier', '') || '_mult_chk';
            IF NOT EXISTS (
                SELECT 1
                FROM pg_constraint
                WHERE conname = constraint_name
                  AND conrelid = to_regclass(table_name)
            ) THEN
                EXECUTE format(
                    'ALTER TABLE %I ADD CONSTRAINT %I CHECK (%I IS NULL OR (%I > 0 AND %I <= 999999.999999))',
                    table_name,
                    constraint_name,
                    column_name,
                    column_name,
                    column_name
                );
            END IF;
        END LOOP;
    END LOOP;
END $$;

COMMENT ON COLUMN channel_pricing_intervals.input_multiplier IS 'Nullable finite positive token interval input price multiplier; NULL retains legacy fallback';
COMMENT ON COLUMN channel_pricing_intervals.output_multiplier IS 'Nullable finite positive token interval output price multiplier; NULL retains legacy fallback';
COMMENT ON COLUMN channel_pricing_intervals.cache_write_multiplier IS 'Nullable finite positive cache write multiplier for 5m and 1h tiers; NULL retains legacy fallback';
COMMENT ON COLUMN channel_pricing_intervals.cache_read_multiplier IS 'Nullable finite positive cache read multiplier; NULL retains legacy fallback';
COMMENT ON COLUMN channel_account_stats_pricing_intervals.input_multiplier IS 'Nullable finite positive token interval input price multiplier; NULL retains legacy fallback';
COMMENT ON COLUMN channel_account_stats_pricing_intervals.output_multiplier IS 'Nullable finite positive token interval output price multiplier; NULL retains legacy fallback';
COMMENT ON COLUMN channel_account_stats_pricing_intervals.cache_write_multiplier IS 'Nullable finite positive cache write multiplier for 5m and 1h tiers; NULL retains legacy fallback';
COMMENT ON COLUMN channel_account_stats_pricing_intervals.cache_read_multiplier IS 'Nullable finite positive cache read multiplier; NULL retains legacy fallback';
