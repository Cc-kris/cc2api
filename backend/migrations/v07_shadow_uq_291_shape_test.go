package migrations

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Offline shape coverage for migration 291 (V07-SHDW-UQ): Spark shadow account unique index fix
// Rebuilds uq_accounts_spark_shadow_per_parent without deleted_at in the key.
func TestMigration291AccountSparkShadowUniqueFixShape(t *testing.T) {
	raw, err := os.ReadFile("291_account_spark_shadow_unique_fix_notx.sql")
	require.NoError(t, err)
	sql := string(raw)

	// DROP INDEX CONCURRENTLY IF EXISTS
	require.Contains(t, sql, "DROP INDEX CONCURRENTLY IF EXISTS uq_accounts_spark_shadow_per_parent")

	// CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS
	require.Contains(t, sql, "CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_accounts_spark_shadow_per_parent")

	// Key columns: parent_account_id and quota_dimension only (no deleted_at)
	keyStart := strings.Index(sql, "ON accounts(")
	require.GreaterOrEqual(t, keyStart, 0, "missing ON accounts(...) clause")
	keyEnd := strings.Index(sql[keyStart:], ")")
	require.GreaterOrEqual(t, keyEnd, 0, "missing closing parenthesis in ON clause")
	keyClause := sql[keyStart : keyStart+keyEnd+1]
	require.NotContains(t, keyClause, "deleted_at", "deleted_at must not be in key columns")

	// Filter condition retains deleted_at IS NULL
	require.Contains(t, sql, "WHERE parent_account_id IS NOT NULL AND quota_dimension='spark' AND deleted_at IS NULL")
}
