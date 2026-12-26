-- 订阅 CNY 换算汇率证据：记录下单时命中的不可变财务汇率版本与折算汇率（1 外币 = X USD）。
ALTER TABLE payment_orders
    ADD COLUMN IF NOT EXISTS fx_rate_version_id BIGINT REFERENCES finance_fx_rate_versions(id) ON DELETE RESTRICT,
    ADD COLUMN IF NOT EXISTS fx_rate_to_usd DECIMAL(20,10);

COMMENT ON COLUMN payment_orders.fx_rate_version_id IS 'Immutable finance_fx_rate_versions.id used for subscription CNY conversion; NULL when no FX conversion applied.';
COMMENT ON COLUMN payment_orders.fx_rate_to_usd IS 'Snapshot of finance_fx_rate_versions.rate_to_usd (1 foreign currency = X USD) at order creation time.';
