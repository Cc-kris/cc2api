package migrations

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Offline shape coverage for migration 362 (V11-T10): nullable Grok Voice audio
// pricing columns on groups. NULL falls back to code defaults; 0 means free.
func TestMigration362GroupAudioVoicePricingShape(t *testing.T) {
	raw, err := os.ReadFile("362_group_audio_voice_pricing.sql")
	require.NoError(t, err)
	sql := string(raw)

	require.Contains(t, sql, "ALTER TABLE groups ADD COLUMN IF NOT EXISTS audio_realtime_price_per_min DECIMAL(20,8);")
	require.Contains(t, sql, "ALTER TABLE groups ADD COLUMN IF NOT EXISTS audio_tts_price_per_million_chars DECIMAL(20,8);")
	require.Contains(t, sql, "ALTER TABLE groups ADD COLUMN IF NOT EXISTS audio_stt_price_per_hour DECIMAL(20,8);")
	require.False(t, strings.Contains(strings.ToUpper(sql), "NOT NULL"), "362 columns must stay nullable so NULL falls back to code defaults")
	require.False(t, strings.Contains(strings.ToUpper(sql), "DROP "), "362 must not drop anything")
	require.False(t, strings.Contains(strings.ToUpper(sql), "CONCURRENTLY"), "362 must stay transactional")
}
