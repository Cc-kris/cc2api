-- Archive and remove active rows with three NULL limits. Zero is a configured limit.
-- The migration runner executes both steps in one transaction. A backup failure rolls back the delete.
-- Deleted history is left in place. The archive has no FK to users so it survives user deletion.
CREATE TABLE IF NOT EXISTS user_platform_quotas_backup_266 (
    LIKE user_platform_quotas INCLUDING DEFAULTS
);

WITH pruned AS (
    DELETE FROM user_platform_quotas
    WHERE deleted_at IS NULL
      AND daily_limit_usd IS NULL
      AND weekly_limit_usd IS NULL
      AND monthly_limit_usd IS NULL
    RETURNING id, user_id, platform, daily_limit_usd, weekly_limit_usd, monthly_limit_usd,
              daily_usage_usd, weekly_usage_usd, monthly_usage_usd, daily_window_start,
              weekly_window_start, monthly_window_start, created_at, updated_at, deleted_at
)
INSERT INTO user_platform_quotas_backup_266 (
    id, user_id, platform, daily_limit_usd, weekly_limit_usd, monthly_limit_usd,
    daily_usage_usd, weekly_usage_usd, monthly_usage_usd, daily_window_start,
    weekly_window_start, monthly_window_start, created_at, updated_at, deleted_at
)
SELECT id, user_id, platform, daily_limit_usd, weekly_limit_usd, monthly_limit_usd,
       daily_usage_usd, weekly_usage_usd, monthly_usage_usd, daily_window_start,
       weekly_window_start, monthly_window_start, created_at, updated_at, deleted_at
FROM pruned;
