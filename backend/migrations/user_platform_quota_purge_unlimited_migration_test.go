package migrations

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUserPlatformQuotasPruneUnconfiguredMigration(t *testing.T) {
	content, err := FS.ReadFile("266_prune_unconfigured_user_platform_quotas.sql")
	require.NoError(t, err)
	sql := string(content)
	require.Contains(t, sql, "CREATE TABLE IF NOT EXISTS user_platform_quotas_backup_266")
	require.Contains(t, sql, "WHERE deleted_at IS NULL\n      AND daily_limit_usd IS NULL\n      AND weekly_limit_usd IS NULL\n      AND monthly_limit_usd IS NULL")
	require.Contains(t, sql, "RETURNING id, user_id, platform")
	require.Contains(t, sql, "INSERT INTO user_platform_quotas_backup_266")
	require.Contains(t, sql, "FROM pruned;")
}
