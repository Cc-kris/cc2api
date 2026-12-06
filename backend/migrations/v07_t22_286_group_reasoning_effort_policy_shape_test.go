package migrations

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Offline shape coverage for migration 286 (V07-T22): the group reasoning effort
// ceiling, custom mappings, and over-limit action. Nothing here needs a database.
func TestMigration286GroupReasoningEffortPolicyShape(t *testing.T) {
	raw, err := os.ReadFile("286_group_reasoning_effort_policy.sql")
	require.NoError(t, err)
	sql := string(raw)

	require.Contains(t, sql, "ALTER TABLE groups")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS max_reasoning_effort VARCHAR(20) NOT NULL DEFAULT ''")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS reasoning_effort_mappings JSONB NOT NULL DEFAULT '[]'::jsonb")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS max_reasoning_effort_over_limit VARCHAR(20) NOT NULL DEFAULT 'downgrade'")
	require.Contains(t, sql, "COMMENT ON COLUMN groups.max_reasoning_effort")
	require.Contains(t, sql, "COMMENT ON COLUMN groups.reasoning_effort_mappings")
	require.Contains(t, sql, "COMMENT ON COLUMN groups.max_reasoning_effort_over_limit")
	require.False(t, strings.Contains(strings.ToUpper(sql), "DROP "), "286 must not drop anything")
	require.False(t, strings.Contains(strings.ToUpper(sql), "CONCURRENTLY"), "286 must stay transactional")
}
