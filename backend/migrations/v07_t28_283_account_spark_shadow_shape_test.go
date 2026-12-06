package migrations

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Offline shape coverage for migration 283 (V07-T28): Spark shadow account schema
// (parent_account_id, quota_dimension, constraints). Offline test.
func TestMigration283AccountSparkShadowShape(t *testing.T) {
	raw, err := os.ReadFile("283_account_spark_shadow.sql")
	require.NoError(t, err)
	sql := string(raw)

	// Column additions
	require.Contains(t, sql, "ALTER TABLE accounts")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS parent_account_id BIGINT")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS quota_dimension VARCHAR(20) NOT NULL DEFAULT 'global'")

	// Constraints: all NOT VALID then VALIDATE (defensive)
	require.Contains(t, sql, "ADD CONSTRAINT chk_accounts_quota_dimension")
	require.Contains(t, sql, "quota_dimension IN ('global', 'spark')")
	require.Contains(t, sql, "NOT VALID")
	require.Contains(t, sql, "VALIDATE CONSTRAINT chk_accounts_quota_dimension")

	require.Contains(t, sql, "ADD CONSTRAINT chk_accounts_parent_dimension")
	require.Contains(t, sql, "parent_account_id IS NULL OR quota_dimension='spark'")
	require.Contains(t, sql, "NOT VALID")
	require.Contains(t, sql, "VALIDATE CONSTRAINT chk_accounts_parent_dimension")

	require.Contains(t, sql, "ADD CONSTRAINT chk_accounts_parent_not_self")
	require.Contains(t, sql, "parent_account_id IS NULL OR parent_account_id <> id")
	require.Contains(t, sql, "NOT VALID")
	require.Contains(t, sql, "VALIDATE CONSTRAINT chk_accounts_parent_not_self")

	require.Contains(t, sql, "ADD CONSTRAINT fk_accounts_parent_account_id")
	require.Contains(t, sql, "FOREIGN KEY (parent_account_id) REFERENCES accounts(id)")
	require.Contains(t, sql, "NOT VALID")
	require.Contains(t, sql, "VALIDATE CONSTRAINT fk_accounts_parent_account_id")

	// No destructive operations
	require.False(t, strings.Contains(strings.ToUpper(sql), "DROP "), "283 must not drop anything")

	// Must stay transactional (no CONCURRENTLY in 283)
	require.False(t, strings.Contains(strings.ToUpper(sql), "CONCURRENTLY"), "283 must stay transactional")
}
