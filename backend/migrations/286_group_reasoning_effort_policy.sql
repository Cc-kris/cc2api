-- V07-T22: Per-group OpenAI/Codex reasoning effort policy.
-- max_reasoning_effort:          optional ceiling (minimal/low/medium/high/xhigh/max); empty = no limit
-- reasoning_effort_mappings:     ordered custom mappings, optionally scoped by exact/prefix/suffix model
-- max_reasoning_effort_over_limit: downgrade (default, clamp to ceiling) or deny (reject the request)
-- Upstream 185 + 232 consolidated into the fork's migration number.

ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS max_reasoning_effort VARCHAR(20) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS reasoning_effort_mappings JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN IF NOT EXISTS max_reasoning_effort_over_limit VARCHAR(20) NOT NULL DEFAULT 'downgrade';

COMMENT ON COLUMN groups.max_reasoning_effort IS
    'OpenAI reasoning effort 上限；可选 minimal/low/medium/high/xhigh/max，空串表示不限制';
COMMENT ON COLUMN groups.reasoning_effort_mappings IS
    'OpenAI reasoning effort 自定义映射；可按模型精确名、前缀或后缀限定，先映射再应用上限';
COMMENT ON COLUMN groups.max_reasoning_effort_over_limit IS
    '显式 reasoning effort 超过上限时的行为：downgrade（降级到上限）或 deny（拒绝请求）';
