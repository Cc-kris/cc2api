ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS profit_control_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS profit_min_margin DECIMAL(10,5) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS profit_safety_buffer DECIMAL(10,5) NOT NULL DEFAULT 0;

COMMENT ON COLUMN groups.profit_min_margin IS 'Profit control margin; U is read from accounts.upstream_cost_multiplier.';
COMMENT ON COLUMN groups.profit_safety_buffer IS 'Profit control safety buffer; U is read from accounts.upstream_cost_multiplier.';
