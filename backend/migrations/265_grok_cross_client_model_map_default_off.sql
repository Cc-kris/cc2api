-- Existing explicit administrator choices must not be overwritten on upgrade.
INSERT INTO settings (key, value, updated_at)
VALUES ('grok_cross_client_model_map_enabled', 'false', NOW())
ON CONFLICT (key) DO NOTHING;
