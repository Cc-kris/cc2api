-- V10 (v0.4.9) feature switches and opt-in defaults.
-- Existing explicit administrator choices must not be overwritten on upgrade.
INSERT INTO settings (key, value, updated_at)
VALUES
    ('ALIPAY_MOBILE_PRECREATE_DEEP_LINK', 'false', NOW()),
    ('SUBSCRIPTION_CNY_CONVERSION_ENABLED', 'false', NOW()),
    ('allow_user_view_error_requests', 'false', NOW()),
    ('usage_ip_geo_enabled', 'false', NOW()),
    ('compact_home_enabled', 'false', NOW()),
    ('affiliate_admin_recharge_enabled', 'false', NOW())
ON CONFLICT (key) DO NOTHING;

-- Map legacy purchase_subscription_enabled to subscription_enabled:
-- if purchase_subscription_enabled = 'false', seed subscription_enabled = 'false';
-- otherwise (including absent key), default subscription_enabled = 'true'.
INSERT INTO settings (key, value, updated_at)
SELECT
    'subscription_enabled',
    COALESCE(
        (
            SELECT CASE WHEN value = 'false' THEN 'false' ELSE 'true' END
            FROM settings
            WHERE key = 'purchase_subscription_enabled'
            LIMIT 1
        ),
        'true'
    ),
    NOW()
ON CONFLICT (key) DO NOTHING;
