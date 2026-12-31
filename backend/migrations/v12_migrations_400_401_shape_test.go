package migrations

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMigration400AddsAccountGroupSchedulerIndexes(t *testing.T) {
	content, err := FS.ReadFile("400_account_group_scheduler_indexes_notx.sql")
	require.NoError(t, err)

	sql := string(content)
	require.Contains(t, sql, "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_account_groups_group_priority_account")
	require.Contains(t, sql, "ON account_groups (group_id, priority, account_id)")
	require.Contains(t, sql, "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_account_groups_account_priority_group")
	require.Contains(t, sql, "ON account_groups (account_id, priority, group_id)")
}

func TestMigration401AddsAccountAutoPauseExpiryPartialIndex(t *testing.T) {
	content, err := FS.ReadFile("401_account_auto_pause_partial_index_notx.sql")
	require.NoError(t, err)

	sql := string(content)
	require.Contains(t, sql, "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_accounts_autopause_expiry_due")
	require.Contains(t, sql, "ON accounts (expires_at)")
	require.Contains(t, sql, "WHERE deleted_at IS NULL")
	require.Contains(t, sql, "schedulable = TRUE")
	require.Contains(t, sql, "auto_pause_on_expired = TRUE")
	require.Contains(t, sql, "expires_at IS NOT NULL")
}
