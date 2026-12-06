package migrations

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Offline shape coverage for migration 290 (V07-T41): the usage_logs
// native_compaction_v2 marker. Nothing here needs a database.
func TestMigration290NativeCompactionV2Shape(t *testing.T) {
	raw, err := os.ReadFile("290_usage_log_native_compaction_v2.sql")
	require.NoError(t, err)
	sql := string(raw)

	require.Contains(t, sql, "ALTER TABLE usage_logs")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS native_compaction_v2 BOOLEAN NOT NULL DEFAULT FALSE")
	require.Contains(t, sql, "COMMENT ON COLUMN usage_logs.native_compaction_v2")
	require.False(t, strings.Contains(strings.ToUpper(sql), "DROP "), "290 must not drop anything")
	require.False(t, strings.Contains(strings.ToUpper(sql), "CONCURRENTLY"), "290 must stay transactional")
}
