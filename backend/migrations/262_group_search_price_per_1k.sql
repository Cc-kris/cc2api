ALTER TABLE groups ADD COLUMN IF NOT EXISTS search_price_per_1k DECIMAL(20,8);
COMMENT ON COLUMN groups.search_price_per_1k IS 'USD per 1000 Grok searches; NULL uses the default, zero is free';
