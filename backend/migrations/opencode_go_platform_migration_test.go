//go:build unit

package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenCodeGoPlatformMigration361(t *testing.T) {
	content, err := FS.ReadFile("361_channel_monitor_opencode_provider.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(content)), " ")
	require.Contains(t, sql, "channel_monitors_provider_check")
	require.Contains(t, sql, "channel_monitor_request_templates_provider_check")
	require.Contains(t, sql, "'minimax'")
	require.Contains(t, sql, "'opencode_go'")
	require.Contains(t, sql, "position('opencode_go' IN monitor_constraint_def) = 0")
	require.Contains(t, sql, "position('opencode_go' IN template_constraint_def) = 0")
	require.Contains(t, sql,
		"CHECK (provider IN ('openai', 'anthropic', 'gemini', 'grok', 'antigravity', 'kimi', 'zhipu', 'deepseek', 'minimax', 'opencode_go'))")
}
