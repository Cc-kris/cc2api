package migrations

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestV09T40UsageLogAPIKeyCostIndexMigrationShape(t *testing.T) {
	raw, err := FS.ReadFile("331_usage_logs_api_key_created_cost_notx.sql")
	require.NoError(t, err)

	sql := strings.Join(strings.Fields(string(raw)), " ")
	require.Contains(t, sql, "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_usage_logs_api_key_created_cost")
	require.Contains(t, sql, "ON usage_logs (api_key_id, created_at)")
	require.Contains(t, sql, "INCLUDE (actual_cost)")
	require.NotContains(t, strings.ToLower(sql), "where")
}
