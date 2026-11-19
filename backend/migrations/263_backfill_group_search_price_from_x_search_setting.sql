-- Preserve the legacy setting for rollback. Guard the conversion in CASE so
-- malformed values never reach PostgreSQL's numeric cast, regardless of plan.
WITH legacy AS (
    SELECT CASE WHEN btrim(value) ~ '^(0|[1-9][0-9]{0,9})(\.[0-9]{1,10})?$'
           THEN btrim(value)::numeric * 1000 END AS price
    FROM settings WHERE key = 'x_search_price_per_request'
)
UPDATE groups AS g SET search_price_per_1k = ROUND(legacy.price, 8)
FROM legacy
WHERE legacy.price > 0 AND legacy.price < 1000000000000
  AND g.platform = 'grok' AND g.deleted_at IS NULL AND g.search_price_per_1k IS NULL;
