package migrations

// Offline, deterministic coverage for T17/T19 migration-shape claims that were
// previously only exercised with a live PostgreSQL instance (integration
// rehearsal) or verified by hand in the deep review. Nothing here needs a
// database, network or production data:
//
//   - ordering: zero-padded prefixes and the column dependencies between the
//     additive migration (261/262) and the consumer (263/264);
//   - idempotence: every DDL statement uses the re-entrant form, and the
//     rerun-safe data statements are guarded;
//   - rollback template shape: the release doc's 260/264/266 rollback SQL is
//     tied back to the forward migrations (266's 15-column list, which must
//     stay free of the 279 *_reset_at columns);
//   - old/new write compatibility: every column added to a table old binaries
//     still write is nullable or defaulted, and the 266 archive has no users FK.
//
// This test intentionally does not claim migration timing, disk growth, replica
// rehearsal or production sign-off; those remain integration/production items.

import (
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// v06Expected is the V06 migration set documented in the release package. The
// ledger test owns the exhaustive filename/object cheque; this list is the
// anchor for the shape assertions below.
var v06Expected = []string{
	"260_drop_platform_check_constraints.sql",
	"261_group_video_model_prices.sql",
	"262_group_search_price_per_1k.sql",
	"263_backfill_group_search_price_from_x_search_setting.sql",
	"264_clear_non_grok_video_generation_config.sql",
	"265_grok_cross_client_model_map_default_off.sql",
	"266_prune_unconfigured_user_platform_quotas.sql",
	"267_grok_video_task_billing_snapshot.sql",
	"268_grok_video_first_completion.sql",
	"279_user_platform_quota_journal.sql",
	"280_group_models_list_config.sql",
	"281_group_duplicate_operation_id.sql",
	"282_group_web_search_price_per_call.sql",
}

func v06SQLFiles(t *testing.T) []string {
	t.Helper()
	all, err := fs.Glob(FS, "*.sql")
	require.NoError(t, err)
	var out []string
	for _, f := range all {
		if f >= "260_" && f < "283_" {
			out = append(out, f)
		}
	}
	sort.Strings(out)
	require.ElementsMatch(t, v06Expected, out, "V06 migration set drifted")
	return out
}

func readV06File(t *testing.T, name string) string {
	t.Helper()
	body, err := FS.ReadFile(name)
	require.NoError(t, err, "missing embedded migration %s", name)
	return string(body)
}

// stripV06SQLComments removes -- line comments and /* */ block comments so that
// structural scans never match documentation prose.
func stripV06SQLComments(sql string) string {
	for {
		start := strings.Index(sql, "/*")
		if start < 0 {
			break
		}
		rest := sql[start+2:]
		end := strings.Index(rest, "*/")
		if end < 0 {
			sql = sql[:start]
			break
		}
		sql = sql[:start] + rest[end+2:]
	}
	var b strings.Builder
	for _, line := range strings.Split(sql, "\n") {
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		b.WriteString(strings.TrimSpace(line))
		b.WriteByte('\n')
	}
	return b.String()
}

// requireKeywordFollowedBy asserts every occurrence of keyword (case
// insensitive) in sql is immediately followed by requiredPrefix. It returns the
// number of occurrences found so callers can require at least one.
func requireKeywordFollowedBy(t *testing.T, file, sql, keyword, requiredPrefix string) int {
	t.Helper()
	upper := strings.ToUpper(sql)
	needle := strings.ToUpper(keyword)
	want := strings.ToUpper(requiredPrefix)
	idx := 0
	found := 0
	for {
		i := strings.Index(upper[idx:], needle)
		if i < 0 {
			break
		}
		pos := idx + i
		after := strings.TrimSpace(upper[pos+len(needle):])
		got := after
		if len(got) > 40 {
			got = got[:40]
		}
		require.Truef(t, strings.HasPrefix(after, want),
			"%s: %q must be followed by %q, got %q", file, keyword, requiredPrefix, got)
		found++
		idx = pos + len(needle)
	}
	return found
}

func TestV06MigrationOrderingIsZeroPaddedAndDependencyOrdered(t *testing.T) {
	files := v06SQLFiles(t)

	prefixRe := regexp.MustCompile(`^(\d{3})_`)
	numbers := make([]int, len(files))
	index := make(map[string]int, len(files))
	for i, f := range files {
		m := prefixRe.FindStringSubmatch(f)
		require.NotNilf(t, m, "%s must use a 3-digit zero-padded prefix", f)
		n, err := strconv.Atoi(m[1])
		require.NoError(t, err)
		numbers[i] = n
		index[f] = i
	}
	for i := 1; i < len(numbers); i++ {
		require.Lessf(t, numbers[i-1], numbers[i],
			"lexical order must match numeric order at %s", files[i])
	}

	// 262 introduces groups.search_price_per_1k; 263 backfills it.
	require.Less(t, index["262_group_search_price_per_1k.sql"], index["263_backfill_group_search_price_from_x_search_setting.sql"],
		"263 backfills a column 262 must add first")
	require.Contains(t, readV06File(t, "262_group_search_price_per_1k.sql"), "ADD COLUMN IF NOT EXISTS search_price_per_1k")
	require.Contains(t, readV06File(t, "263_backfill_group_search_price_from_x_search_setting.sql"), "search_price_per_1k")

	// 261 introduces groups.video_model_prices; 264 archives/clears it.
	require.Less(t, index["261_group_video_model_prices.sql"], index["264_clear_non_grok_video_generation_config.sql"],
		"264 clears a column 261 must add first")
	require.Contains(t, readV06File(t, "261_group_video_model_prices.sql"), "video_model_prices")
	require.Contains(t, readV06File(t, "264_clear_non_grok_video_generation_config.sql"), "video_model_prices")
}

func TestV06MigrationsUseIdempotentReentrantForms(t *testing.T) {
	for _, file := range v06SQLFiles(t) {
		sql := stripV06SQLComments(readV06File(t, file))

		requireKeywordFollowedBy(t, file, sql, "CREATE TABLE", "IF NOT EXISTS")
		requireKeywordFollowedBy(t, file, sql, "ADD COLUMN", "IF NOT EXISTS")
		requireKeywordFollowedBy(t, file, sql, "DROP CONSTRAINT", "IF EXISTS")
		requireKeywordFollowedBy(t, file, sql, "CREATE UNIQUE INDEX", "IF NOT EXISTS")
		requireKeywordFollowedBy(t, file, sql, "CREATE INDEX", "IF NOT EXISTS")

		switch file {
		case "265_grok_cross_client_model_map_default_off.sql":
			require.Contains(t, sql, "ON CONFLICT (key) DO NOTHING",
				"seed setting must not overwrite an explicit admin value on rerun")
		case "279_user_platform_quota_journal.sql":
			require.Contains(t, sql, "ON CONFLICT DO NOTHING",
				"journal cursor seed insert must be re-entrant")
		case "263_backfill_group_search_price_from_x_search_setting.sql":
			require.Contains(t, sql, "g.search_price_per_1k IS NULL",
				"263 rerun must be a no-op once backfilled")
		case "264_clear_non_grok_video_generation_config.sql":
			require.Contains(t, sql, "video_price_480p IS NOT NULL",
				"264 rerun must select nothing once cleared")
			require.Contains(t, sql, "CREATE TABLE IF NOT EXISTS groups_video_price_backup_264 AS",
				"264 must not re-snapshot an existing archive")
		case "266_prune_unconfigured_user_platform_quotas.sql":
			require.Contains(t, sql, "CREATE TABLE IF NOT EXISTS user_platform_quotas_backup_266",
				"266 must not fail when the archive already exists")
			require.Contains(t, sql, "WHERE deleted_at IS NULL", "266 prune predicate")
			require.Contains(t, sql, "daily_limit_usd IS NULL", "266 prune predicate")
			require.Contains(t, sql, "weekly_limit_usd IS NULL", "266 prune predicate")
			require.Contains(t, sql, "monthly_limit_usd IS NULL", "266 prune predicate")
		}
	}
}

func TestV06RollbackTemplateShapeMatchesForwardMigrations(t *testing.T) {
	doc := readReleaseDoc(t)

	section31 := between(t, doc, "### 3.1", "### 3.2")
	section32 := between(t, doc, "### 3.2", "### 3.3")
	section33 := between(t, doc, "### 3.3", "\n## 4.")

	// --- 260 rollback: re-adds exactly the 9-platform CHECK from 214. ---
	migration214 := readV06File(t, "214_allow_kimi_zhipu_deepseek_user_platform_quotas.sql")
	platforms := extractQuotedPlatforms(migration214)
	require.ElementsMatch(t, []string{
		"anthropic", "openai", "gemini", "antigravity", "grok", "seedace",
		"kimi", "zhipu", "deepseek",
	}, platforms, "214 must define the 9 quota platforms")
	for _, p := range platforms {
		require.Containsf(t, section31, "'"+p+"'", "260 rollback must restore platform %q", p)
	}
	require.Contains(t, section31, "ADD CONSTRAINT user_platform_quotas_platform_check")
	require.Contains(t, section31, "NOT VALID")
	require.Contains(t, section31, "VALIDATE CONSTRAINT user_platform_quotas_platform_check")

	// --- 264 rollback: restores exactly the four archived video columns. ---
	for _, col := range []string{
		"video_price_480p", "video_price_720p", "video_price_1080p", "video_model_prices",
	} {
		require.Containsf(t, section32, col+" = b."+col, "264 rollback must restore %s from backup", col)
	}
	require.Contains(t, section32, "FROM groups_video_price_backup_264 AS b")
	require.Contains(t, section32, "WHERE g.id = b.group_id")

	// --- 266 rollback: 15 explicit columns, deliberately excluding 279 columns. ---
	expected := []string{
		"id", "user_id", "platform",
		"daily_limit_usd", "weekly_limit_usd", "monthly_limit_usd",
		"daily_usage_usd", "weekly_usage_usd", "monthly_usage_usd",
		"daily_window_start", "weekly_window_start", "monthly_window_start",
		"created_at", "updated_at", "deleted_at",
	}
	insertRe := regexp.MustCompile(`(?s)INSERT INTO user_platform_quotas\s*\((.*?)\)\s*SELECT`)
	m := insertRe.FindStringSubmatch(section33)
	require.Len(t, m, 2, "266 rollback INSERT column list not found")
	docCols := splitColumns(m[1])
	require.Len(t, docCols, 15, "266 rollback must list 15 columns explicitly")
	require.ElementsMatch(t, expected, docCols)
	for _, forbidden := range []string{"daily_reset_at", "weekly_reset_at", "monthly_reset_at"} {
		require.NotContainsf(t, docCols, forbidden,
			"266 rollback must omit post-266 column %q", forbidden)
	}

	mig266 := readV06File(t, "266_prune_unconfigured_user_platform_quotas.sql")
	migInsertRe := regexp.MustCompile(`(?s)INSERT INTO user_platform_quotas_backup_266\s*\((.*?)\)\s*SELECT`)
	mm := migInsertRe.FindStringSubmatch(mig266)
	require.Len(t, mm, 2, "266 forward backup INSERT column list not found")
	require.ElementsMatch(t, expected, splitColumns(mm[1]),
		"266 rollback column list drifted from the forward backup")

	retRe := regexp.MustCompile(`(?s)RETURNING\s+(.*?)\)`)
	rm := retRe.FindStringSubmatch(mig266)
	require.Len(t, rm, 2, "266 DELETE RETURNING column list not found")
	require.ElementsMatch(t, expected, splitColumns(rm[1]),
		"266 archive must carry the same columns the rollback re-inserts")

	// Safety guards expected in the 266 rollback template.
	require.Contains(t, section33, "FROM user_platform_quotas_backup_266 b")
	require.Contains(t, section33, "WHERE EXISTS (SELECT 1 FROM users u WHERE u.id = b.user_id)",
		"266 rollback must skip users deleted after cutover")
	require.Contains(t, section33, "NOT EXISTS (SELECT 1 FROM user_platform_quotas q WHERE q.id = b.id)",
		"266 rollback must skip rows already present by id")
	require.Contains(t, section33, "setval(pg_get_serial_sequence('user_platform_quotas', 'id')",
		"266 rollback must advance the sequence without reusing ids")
	require.Contains(t, section33, "to_jsonb(q) @> to_jsonb(b)",
		"post-rollback verification must tolerate the 279 columns")
}

func TestV06AdditiveSchemaKeepsOldAndNewWritersCompatible(t *testing.T) {
	// Old binaries build INSERTs against the pre-V06 column set. Every column a
	// V06 migration adds to a table those binaries write must therefore be
	// nullable, or carry a DEFAULT, so an omitted column cannot fail the write.
	nullables := []struct{ file, columnDecl string }{
		{"261_group_video_model_prices.sql", "video_model_prices JSONB;"},
		{"262_group_search_price_per_1k.sql", "search_price_per_1k DECIMAL(20,8);"},
		{"267_grok_video_task_billing_snapshot.sql", "billing_snapshot JSONB;"},
		{"268_grok_video_first_completion.sql", "first_completed_at TIMESTAMPTZ;"},
		{"279_user_platform_quota_journal.sql", "daily_reset_at TIMESTAMPTZ,"},
		{"279_user_platform_quota_journal.sql", "weekly_reset_at TIMESTAMPTZ,"},
		{"279_user_platform_quota_journal.sql", "monthly_reset_at TIMESTAMPTZ;"},
		{"281_group_duplicate_operation_id.sql", "duplicate_operation_id VARCHAR(64);"},
		{"282_group_web_search_price_per_call.sql", "web_search_price_per_call DECIMAL(20,8);"},
	}
	for _, tc := range nullables {
		sql := stripV06SQLComments(readV06File(t, tc.file))
		require.Containsf(t, sql, tc.columnDecl, "%s must add %q", tc.file, tc.columnDecl)
		require.NotContainsf(t, sql, strings.TrimRight(tc.columnDecl, ";,")+" NOT NULL",
			"%s: %q must stay nullable for old writers", tc.file, tc.columnDecl)
	}

	// 280 is NOT NULL but defaulted, so old INSERTs omitting it still succeed.
	sql280 := stripV06SQLComments(readV06File(t, "280_group_models_list_config.sql"))
	require.Contains(t, sql280, "models_list_config JSONB NOT NULL DEFAULT '{}'::jsonb")

	// 281's unique index is partial, so multiple NULL operation ids are legal.
	sql281 := stripV06SQLComments(readV06File(t, "281_group_duplicate_operation_id.sql"))
	require.Contains(t, sql281, "WHERE duplicate_operation_id IS NOT NULL AND deleted_at IS NULL")

	// 266's archive is created with LIKE ... INCLUDING DEFAULTS and must not
	// gain a users FK, so it survives user deletion and old/new inserts.
	sql266 := stripV06SQLComments(readV06File(t, "266_prune_unconfigured_user_platform_quotas.sql"))
	require.Contains(t, sql266, "LIKE user_platform_quotas INCLUDING DEFAULTS")
	require.NotContains(t, sql266, "REFERENCES users")

	// 260 only drops the platform CHECK (no re-add), keeping new platform names
	// insertable while old binaries still pass their own allowed set.
	sql260 := stripV06SQLComments(readV06File(t, "260_drop_platform_check_constraints.sql"))
	require.NotContains(t, sql260, "ADD CONSTRAINT")
	require.Contains(t, sql260, "DROP CONSTRAINT IF EXISTS user_platform_quotas_platform_check")
}

func readReleaseDoc(t *testing.T) string {
	t.Helper()
	// Tests run with the package directory (backend/migrations) as cwd.
	path := "../../docs/upstream-sync/V06-v0.4.5-platform-catalog-grok/release-preflight-and-rollback.md"
	body, err := os.ReadFile(path)
	require.NoError(t, err, "release-preflight-and-rollback.md must exist")
	return string(body)
}

func between(t *testing.T, text, start, end string) string {
	t.Helper()
	i := strings.Index(text, start)
	require.GreaterOrEqualf(t, i, 0, "section %q not found", start)
	rest := text[i:]
	if end == "" {
		return rest
	}
	j := strings.Index(rest, end)
	require.GreaterOrEqualf(t, j, 0, "section end %q not found after %q", end, start)
	return rest[:j]
}

func splitColumns(list string) []string {
	var out []string
	for _, part := range strings.Split(list, ",") {
		col := strings.ToLower(strings.TrimSpace(part))
		if col != "" {
			out = append(out, col)
		}
	}
	return out
}

func extractQuotedPlatforms(sql string) []string {
	re := regexp.MustCompile(`'([a-z]+)'`)
	var out []string
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(sql, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}
