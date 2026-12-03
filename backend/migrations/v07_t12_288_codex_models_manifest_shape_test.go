package migrations

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Offline shape coverage for migration 288 (V07-T12): the group pinned-accounts
// Codex models manifest config column. Nothing here needs a database.
func TestMigration288CodexModelsManifestConfigShape(t *testing.T) {
	raw, err := os.ReadFile("288_group_codex_models_manifest_config.sql")
	require.NoError(t, err)
	sql := string(raw)

	require.Contains(t, sql, "ALTER TABLE groups")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS codex_models_manifest_config JSONB NOT NULL DEFAULT '{}'::jsonb")
	require.Contains(t, sql, "COMMENT ON COLUMN groups.codex_models_manifest_config")
	require.False(t, strings.Contains(strings.ToUpper(sql), "DROP "), "288 must not drop anything")
	require.False(t, strings.Contains(strings.ToUpper(sql), "CONCURRENTLY"), "288 must stay transactional")
}
