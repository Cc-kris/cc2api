package migrations

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestV06MigrationLedgerAndReleaseDocConsistency(t *testing.T) {
	expected := []struct {
		file     string
		required []string
	}{
		{
			file: "260_drop_platform_check_constraints.sql",
			required: []string{
				"ALTER TABLE user_platform_quotas",
				"DROP CONSTRAINT IF EXISTS user_platform_quotas_platform_check",
			},
		},
		{
			file: "261_group_video_model_prices.sql",
			required: []string{
				"ALTER TABLE groups ADD COLUMN IF NOT EXISTS video_model_prices JSONB",
			},
		},
		{
			file: "262_group_search_price_per_1k.sql",
			required: []string{
				"ALTER TABLE groups ADD COLUMN IF NOT EXISTS search_price_per_1k DECIMAL(20,8)",
			},
		},
		{
			file: "263_backfill_group_search_price_from_x_search_setting.sql",
			required: []string{
				"FROM settings WHERE key = 'x_search_price_per_request'",
				"UPDATE groups AS g SET search_price_per_1k",
				"g.platform = 'grok'",
			},
		},
		{
			file: "264_clear_non_grok_video_generation_config.sql",
			required: []string{
				"CREATE TABLE IF NOT EXISTS groups_video_price_backup_264 AS",
				"WHERE platform NOT IN ('grok', 'seedace', 'composite')",
				"video_price_480p",
				"video_price_720p",
				"video_price_1080p",
				"video_model_prices",
			},
		},
		{
			file: "265_grok_cross_client_model_map_default_off.sql",
			required: []string{
				"'grok_cross_client_model_map_enabled'",
				"ON CONFLICT (key) DO NOTHING",
			},
		},
		{
			file: "266_prune_unconfigured_user_platform_quotas.sql",
			required: []string{
				"CREATE TABLE IF NOT EXISTS user_platform_quotas_backup_266",
				"DELETE FROM user_platform_quotas",
				"INSERT INTO user_platform_quotas_backup_266",
			},
		},
		{
			file: "267_grok_video_task_billing_snapshot.sql",
			required: []string{
				"ALTER TABLE grok_video_task_bindings ADD COLUMN IF NOT EXISTS billing_snapshot JSONB",
			},
		},
		{
			file: "268_grok_video_first_completion.sql",
			required: []string{
				"ALTER TABLE grok_video_task_bindings ADD COLUMN IF NOT EXISTS first_completed_at TIMESTAMPTZ",
			},
		},
		{
			file: "279_user_platform_quota_journal.sql",
			required: []string{
				"CREATE TABLE IF NOT EXISTS user_platform_quota_journal_cursor",
				"ADD COLUMN IF NOT EXISTS daily_reset_at TIMESTAMPTZ",
				"ADD COLUMN IF NOT EXISTS weekly_reset_at TIMESTAMPTZ",
				"ADD COLUMN IF NOT EXISTS monthly_reset_at TIMESTAMPTZ",
			},
		},
		{
			file: "280_group_models_list_config.sql",
			required: []string{
				"ADD COLUMN IF NOT EXISTS models_list_config JSONB NOT NULL DEFAULT '{}'::jsonb",
			},
		},
		{
			file: "281_group_duplicate_operation_id.sql",
			required: []string{
				"ADD COLUMN IF NOT EXISTS duplicate_operation_id VARCHAR(64)",
				"CREATE UNIQUE INDEX IF NOT EXISTS idx_groups_duplicate_operation_id_active",
			},
		},
		{
			file: "282_group_web_search_price_per_call.sql",
			required: []string{
				"ALTER TABLE groups ADD COLUMN IF NOT EXISTS web_search_price_per_call DECIMAL(20,8)",
			},
		},
	}

	allFiles, err := fs.Glob(FS, "*.sql")
	require.NoError(t, err)
	var actualV06 []string
	for _, f := range allFiles {
		if f >= "260_" && f < "283_" {
			actualV06 = append(actualV06, f)
			require.False(t, strings.HasSuffix(f, "_notx.sql"), "V06 migration %s must not be _notx", f)
		}
	}
	sort.Strings(actualV06)

	expectedNames := make([]string, 0, len(expected))
	for _, item := range expected {
		expectedNames = append(expectedNames, item.file)
		body, readErr := FS.ReadFile(item.file)
		require.NoError(t, readErr, "missing embedded migration %s", item.file)
		sqlText := string(body)
		for _, needle := range item.required {
			require.Contains(t, sqlText, needle, "migration %s missing %q", item.file, needle)
		}
	}
	require.Equal(t, expectedNames, actualV06, "V06 migration ledger (260–282) drifted")

	docPath := filepath.Join("..", "..", "docs", "upstream-sync", "V06-v0.4.5-platform-catalog-grok", "release-preflight-and-rollback.md")
	docRaw, err := os.ReadFile(docPath)
	require.NoError(t, err, "release-preflight-and-rollback.md must exist")
	docText := string(docRaw)

	for _, name := range expectedNames {
		require.Contains(t, docText, name, "release doc missing migration file %s", name)
	}
	for _, obj := range []string{
		"user_platform_quotas_platform_check",
		"groups_video_price_backup_264",
		"user_platform_quotas_backup_266",
		"user_platform_quota_journal_cursor",
		"userplatformquota_user_id_platform_uq",
		"idx_groups_duplicate_operation_id_active",
		"grok_video_task_bindings",
		"billing_snapshot",
		"first_completed_at",
		"x_search_price_per_request",
		"sales_pricing_resolver_enabled",
		"grok_cross_client_model_map_enabled",
		"web_search_price_per_call",
	} {
		require.Contains(t, docText, obj, "release doc missing verified DB object %q", obj)
	}
}
