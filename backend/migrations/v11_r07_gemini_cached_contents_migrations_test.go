package migrations

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestV11R07MigrationsEmbedAndChecksums(t *testing.T) {
	want := []string{
		"363_gemini_cached_contents.sql",
		"364_gemini_cached_contents_channel_usage.sql",
		"365_gemini_cached_contents_mutation_lease.sql",
	}
	seenChecksums := make(map[string]string, len(want))
	for _, name := range want {
		raw, err := FS.ReadFile(name)
		require.NoErrorf(t, err, "missing embedded V11-R07 migration %s", name)
		trimmed := strings.TrimSpace(string(raw))
		require.NotEmptyf(t, trimmed, "empty migration %s", name)

		sum := sha256.Sum256([]byte(trimmed))
		checksum := hex.EncodeToString(sum[:])
		prev, dup := seenChecksums[checksum]
		require.Falsef(t, dup, "migration %s has duplicate checksum with %s", name, prev)
		seenChecksums[checksum] = name

		upper := strings.ToUpper(trimmed)
		require.Falsef(t, strings.HasSuffix(name, "_notx.sql"), "%s should be transactional", name)
		require.NotContainsf(t, upper, "CONCURRENTLY", "%s must not use CONCURRENTLY", name)
	}
}

func TestV11R07Migration363GeminiCachedContentsShape(t *testing.T) {
	raw, err := FS.ReadFile("363_gemini_cached_contents.sql")
	require.NoError(t, err)
	sqlText := strings.ToLower(strings.Join(strings.Fields(string(raw)), " "))
	require.Contains(t, sqlText, "create table if not exists gemini_cached_contents")
	require.Contains(t, sqlText, "public_id varchar(64) not null")
	require.Contains(t, sqlText, "upstream_name varchar(512) not null")
	require.Contains(t, sqlText, "total_token_count bigint not null default 0")
	require.Contains(t, sqlText, "expire_time timestamptz not null")
	require.Contains(t, sqlText, "create unique index if not exists idx_gemini_cached_contents_public_id on gemini_cached_contents (public_id)")
	require.Contains(t, sqlText, "create index if not exists idx_gemini_cached_contents_api_key_active on gemini_cached_contents (api_key_id, id desc) where deleted_at is null")
	require.Contains(t, sqlText, "create index if not exists idx_gemini_cached_contents_account on gemini_cached_contents (account_id)")
}

func TestV11R07Migration364ChannelUsageShape(t *testing.T) {
	raw, err := FS.ReadFile("364_gemini_cached_contents_channel_usage.sql")
	require.NoError(t, err)
	sqlText := strings.ToLower(strings.Join(strings.Fields(string(raw)), " "))
	require.Contains(t, sqlText, "alter table gemini_cached_contents add column if not exists channel_usage jsonb not null default '{}'::jsonb")
}

func TestV11R07Migration365MutationLeaseShape(t *testing.T) {
	raw, err := FS.ReadFile("365_gemini_cached_contents_mutation_lease.sql")
	require.NoError(t, err)
	sqlText := strings.ToLower(strings.Join(strings.Fields(string(raw)), " "))
	require.Contains(t, sqlText, "alter table gemini_cached_contents")
	require.Contains(t, sqlText, "add column if not exists mutation_token varchar(64) null")
	require.Contains(t, sqlText, "add column if not exists mutation_lease_until timestamptz null")
	require.Contains(t, sqlText, "create index if not exists idx_gemini_cached_contents_pending_mutation on gemini_cached_contents (mutation_lease_until) where mutation_token is not null and deleted_at is null")
}
