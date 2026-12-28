package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannelMonitorMiniMaxProviderMigration360(t *testing.T) {
	content, err := FS.ReadFile("360_channel_monitor_minimax_provider.sql")
	require.NoError(t, err)

	raw := string(content)
	sql := strings.Join(strings.Fields(raw), " ")

	// Idempotent DO block inspecting pg_get_constraintdef for both tables.
	require.Contains(t, sql, "DO $$")
	require.Contains(t, sql, "pg_get_constraintdef(c.oid)")
	require.Contains(t, sql, "t.relname = 'channel_monitors'")
	require.Contains(t, sql, "c.conname = 'channel_monitors_provider_check'")
	require.Contains(t, sql, "t.relname = 'channel_monitor_request_templates'")
	require.Contains(t, sql, "c.conname = 'channel_monitor_request_templates_provider_check'")
	require.Contains(t, sql, "position('minimax' IN monitor_constraint_def) = 0")
	require.Contains(t, sql, "position('minimax' IN template_constraint_def) = 0")

	// Exact 9-provider CHECK constraint (migration 209's 8 providers + minimax) applied to both tables.
	expectedCheck := "CHECK (provider IN ('openai', 'anthropic', 'gemini', 'grok', 'antigravity', 'kimi', 'zhipu', 'deepseek', 'minimax'))"
	require.Equal(t, 2, strings.Count(sql, expectedCheck), "both channel_monitors and channel_monitor_request_templates must have identical 9-provider CHECK constraint")

	// Must not re-introduce dropped platform/quota CHECK constraints (migration 260).
	require.NotContains(t, sql, "user_platform_quotas_platform_check")
	require.NotContains(t, sql, "composite_model_routes_target_platform_check")
}
