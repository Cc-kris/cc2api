package migrations

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Offline shape coverage for migration 289 (V07-T34): the group force_openai_fast
// and free_openai_fast service tier flags. Nothing here needs a database.
func TestMigration289GroupOpenAIFastShape(t *testing.T) {
	raw, err := os.ReadFile("289_group_openai_fast.sql")
	require.NoError(t, err)
	sql := string(raw)

	require.Contains(t, sql, "ALTER TABLE groups")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS force_openai_fast BOOLEAN NOT NULL DEFAULT FALSE")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS free_openai_fast BOOLEAN NOT NULL DEFAULT FALSE")
	require.Contains(t, sql, "COMMENT ON COLUMN groups.force_openai_fast")
	require.Contains(t, sql, "COMMENT ON COLUMN groups.free_openai_fast")
	require.False(t, strings.Contains(strings.ToUpper(sql), "DROP "), "289 must not drop anything")
	require.False(t, strings.Contains(strings.ToUpper(sql), "CONCURRENTLY"), "289 must stay transactional")
}
