package migrations

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Offline shape coverage for migration 284 (V07-T28): Spark shadow account indexes
// (idx_accounts_parent_account_id, uq_accounts_spark_shadow_per_parent).
// Uses CONCURRENTLY for safe index creation on live tables.
func TestMigration284AccountSparkShadowIndexesShape(t *testing.T) {
	raw, err := os.ReadFile("284_account_spark_shadow_indexes_notx.sql")
	require.NoError(t, err)
	sql := string(raw)

	// CONCURRENTLY index creation
	require.Contains(t, sql, "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_accounts_parent_account_id")
	require.Contains(t, sql, "ON accounts(parent_account_id)")
	require.Contains(t, sql, "WHERE parent_account_id IS NOT NULL")

	// Unique index with filtered conditions
	require.Contains(t, sql, "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_accounts_spark_shadow_per_parent")
	require.Contains(t, sql, "ON accounts(parent_account_id, quota_dimension, deleted_at)")
	require.Contains(t, sql, "WHERE parent_account_id IS NOT NULL AND quota_dimension='spark' AND deleted_at IS NULL")

	// No destructive operations
	require.False(t, strings.Contains(strings.ToUpper(sql), "DROP "), "284 must not drop anything")
}
