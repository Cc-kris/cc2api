package migrations

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Offline shape coverage for V11-R08 migrations 366 and 367.
func TestMigration366AllowLiveUsageRequestTypeShape(t *testing.T) {
	raw, err := os.ReadFile("366_allow_live_usage_request_type.sql")
	require.NoError(t, err)
	sql := string(raw)

	dropIdx := strings.Index(sql, "DROP CONSTRAINT IF EXISTS usage_logs_request_type_check")
	addIdx := strings.Index(sql, "ADD CONSTRAINT usage_logs_request_type_check")
	checkIdx := strings.Index(sql, "CHECK (request_type >= 0 AND request_type <= 5) NOT VALID")
	validateIdx := strings.Index(sql, "VALIDATE CONSTRAINT usage_logs_request_type_check")

	require.GreaterOrEqual(t, dropIdx, 0, "must drop existing usage_logs_request_type_check constraint")
	require.Greater(t, addIdx, dropIdx, "must add constraint after dropping old one")
	require.Greater(t, checkIdx, addIdx, "must use CHECK (request_type >= 0 AND request_type <= 5) NOT VALID")
	require.Greater(t, validateIdx, checkIdx, "must separately VALIDATE CONSTRAINT after adding NOT VALID constraint")
}

func TestMigration367AddGroupAllowLiveShape(t *testing.T) {
	raw, err := os.ReadFile("367_add_group_allow_live.sql")
	require.NoError(t, err)
	sql := string(raw)

	require.Contains(t, sql, "ALTER TABLE groups ADD COLUMN IF NOT EXISTS allow_live BOOLEAN NOT NULL DEFAULT false")
}
