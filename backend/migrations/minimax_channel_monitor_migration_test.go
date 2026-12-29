package migrations

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannelMonitorMiniMaxProviderMigration360(t *testing.T) {
	content, err := FS.ReadFile("360_channel_monitor_minimax_provider.sql")
	require.NoError(t, err)

	raw := string(content)
	sql := strings.Join(strings.Fields(raw), " ")

	requiredProviders := []string{
		"openai", "anthropic", "gemini", "grok",
		"antigravity", "kimi", "zhipu", "deepseek", "minimax",
	}

	// Idempotent DO block inspecting pg_get_constraintdef against all 9 required providers for both tables.
	require.Contains(t, sql, "DO $$")
	require.Contains(t, sql, "pg_get_constraintdef(c.oid)")
	require.Contains(t, sql, "t.relname = 'channel_monitors'")
	require.Contains(t, sql, "c.conname = 'channel_monitors_provider_check'")
	require.Contains(t, sql, "t.relname = 'channel_monitor_request_templates'")
	require.Contains(t, sql, "c.conname = 'channel_monitor_request_templates_provider_check'")
	require.Contains(t, sql,
		"required_providers CONSTANT TEXT[] := ARRAY[ 'openai', 'anthropic', 'gemini', 'grok', 'antigravity', 'kimi', 'zhipu', 'deepseek', 'minimax' ];")
	require.Equal(t, 2, strings.Count(sql, "FOREACH p IN ARRAY required_providers LOOP"),
		"both channel_monitors and channel_monitor_request_templates must verify the full 9-provider set")
	require.Contains(t, sql, "position('''' || p || '''' IN monitor_constraint_def) = 0")
	require.Contains(t, sql, "position('''' || p || '''' IN template_constraint_def) = 0")

	// Exact 9-provider CHECK constraint (migration 209's 8 providers + minimax) applied to both tables.
	expectedCheck := "CHECK (provider IN ('openai', 'anthropic', 'gemini', 'grok', 'antigravity', 'kimi', 'zhipu', 'deepseek', 'minimax'))"
	require.Equal(t, 2, strings.Count(sql, expectedCheck), "both channel_monitors and channel_monitor_request_templates must have identical 9-provider CHECK constraint")

	// Must not re-introduce dropped platform/quota CHECK constraints (migration 260).
	require.NotContains(t, sql, "user_platform_quotas_platform_check")
	require.NotContains(t, sql, "composite_model_routes_target_platform_check")

	// Verify the completeness guard semantics: a constraint that includes 'minimax'
	// but misses any of the other 8 providers (e.g. legacy 4-provider template + minimax)
	// must NOT be skipped and must trigger rebuild.
	needsRebuild := func(constraintDef string) bool {
		if constraintDef == "" {
			return true
		}
		for _, p := range requiredProviders {
			if !strings.Contains(constraintDef, fmt.Sprintf("'%s'", p)) {
				return true
			}
		}
		return false
	}

	require.True(t, needsRebuild(""), "missing constraint must rebuild")
	require.True(t, needsRebuild("CHECK (provider = ANY (ARRAY['openai'::text, 'anthropic'::text, 'gemini'::text, 'grok'::text, 'minimax'::text]))"),
		"constraint containing minimax but missing antigravity/kimi/zhipu/deepseek must rebuild")
	for _, omitted := range requiredProviders {
		var partial []string
		for _, p := range requiredProviders {
			if p != omitted {
				partial = append(partial, fmt.Sprintf("'%s'::text", p))
			}
		}
		def := "CHECK (provider = ANY (ARRAY[" + strings.Join(partial, ", ") + "]))"
		require.True(t, needsRebuild(def), "missing provider %q must trigger rebuild", omitted)
	}
	require.False(t, needsRebuild("CHECK (provider = ANY (ARRAY['openai'::text, 'anthropic'::text, 'gemini'::text, 'grok'::text, 'antigravity'::text, 'kimi'::text, 'zhipu'::text, 'deepseek'::text, 'minimax'::text]))"),
		"complete 9-provider constraint must skip rebuild idempotently")
	require.False(t, needsRebuild("CHECK (provider = ANY (ARRAY['openai'::text, 'anthropic'::text, 'gemini'::text, 'grok'::text, 'antigravity'::text, 'kimi'::text, 'zhipu'::text, 'deepseek'::text, 'minimax'::text, 'opencode_go'::text]))"),
		"superset constraint from later migration must skip rebuild idempotently")
}
