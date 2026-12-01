package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestMergeAccountExtraForUpdatePreservesManagedObservations(t *testing.T) {
	incoming := map[string]any{
		"openai_passthrough":               true,
		"codex_cli_only":                   false,
		"codex_5h_used_percent":            12.5,
		"codex_7d_reset_at":                "obsolete",
		"codex_secondary_window_minutes":   100,
		"codex_usage_updated_at":           "old",
		service.GrokObservedModelsExtraKey: "stale-catalog",
	}
	current := map[string]any{
		"openai_passthrough":               false,
		"codex_5h_used_percent":            80.0,
		"codex_7d_used_percent":            55.0,
		"codex_primary_used_percent":       70.0,
		"codex_secondary_window_minutes":   300,
		"codex_usage_updated_at":           "new",
		service.GrokObservedModelsExtraKey: "fresh-catalog",
	}

	merged := mergeAccountExtraForUpdate(incoming, current)
	require.Equal(t, map[string]any{
		"openai_passthrough":               true,
		"codex_cli_only":                   false,
		"codex_5h_used_percent":            80.0,
		"codex_7d_used_percent":            55.0,
		"codex_primary_used_percent":       70.0,
		"codex_secondary_window_minutes":   300,
		"codex_usage_updated_at":           "new",
		service.GrokObservedModelsExtraKey: "fresh-catalog",
	}, merged)
	require.Equal(t, "obsolete", incoming["codex_7d_reset_at"])
	require.Equal(t, "stale-catalog", incoming[service.GrokObservedModelsExtraKey])
	require.Equal(t, false, current["openai_passthrough"])
	require.NotContains(t, current, "codex_cli_only")
}

func TestMergeAccountExtraForUpdateCannotInventCodexObservation(t *testing.T) {
	incoming := map[string]any{"codex_5h_used_percent": 0.0, "codex_identity_mode": "default"}
	require.Equal(t, map[string]any{"codex_identity_mode": "default"}, mergeAccountExtraForUpdate(incoming, nil))
	require.Equal(t, map[string]any{"codex_7d_used_percent": 0.0},
		mergeAccountExtraForUpdate(nil, map[string]any{"codex_7d_used_percent": 0.0, "codex_identity_mode": "default"}))
	require.Nil(t, mergeAccountExtraForUpdate(nil, nil))
}
