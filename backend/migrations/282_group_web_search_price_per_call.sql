ALTER TABLE groups ADD COLUMN IF NOT EXISTS web_search_price_per_call DECIMAL(20,8);
COMMENT ON COLUMN groups.web_search_price_per_call IS 'USD per OpenAI alpha/search web search call; NULL uses the default 0.01, zero is free';
