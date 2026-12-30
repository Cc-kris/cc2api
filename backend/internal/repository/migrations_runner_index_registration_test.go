package repository

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

// concurrentIndexCreatePattern 匹配 *_notx.sql 中的 CREATE [UNIQUE] INDEX CONCURRENTLY
// [IF NOT EXISTS] [schema.]<name>，兼顾带引号的标识符；漏掉任一写法都会让防护空转。
var concurrentIndexCreatePattern = regexp.MustCompile(
	`(?i)CREATE\s+(?:UNIQUE\s+)?INDEX\s+CONCURRENTLY\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:[A-Za-z_][A-Za-z0-9_]*\.)?"?([A-Za-z_][A-Za-z0-9_]*)"?`,
)

// invalidIndexCleanupScanFrom 是需要登记失效索引清理的最低迁移序号（含）。
// 设为 1 以覆盖全部 *_notx.sql，包括 062/072/076/078/120 等旧的 CONCURRENTLY 索引迁移。
const invalidIndexCleanupScanFrom = 1

// TestUsageLogAuditIndexMigrationsCoverAllConcurrentIndexes 防止新增的 CONCURRENTLY 索引迁移漏登记。
// 漏登记时 CONCURRENTLY 建索引失败留下的 INVALID 索引会被 IF NOT EXISTS 跳过，唯一约束永远不生效。
func TestUsageLogAuditIndexMigrationsCoverAllConcurrentIndexes(t *testing.T) {
	entries, err := migrations.FS.ReadDir(".")
	require.NoError(t, err)

	var scanned []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, nonTransactionalMigrationSuffix) {
			continue
		}
		seq, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil || seq < invalidIndexCleanupScanFrom {
			continue
		}
		scanned = append(scanned, name)

		body, err := migrations.FS.ReadFile(name)
		require.NoError(t, err)

		var created []string
		for _, m := range concurrentIndexCreatePattern.FindAllStringSubmatch(string(body), -1) {
			created = append(created, m[1])
		}
		if len(created) == 0 {
			continue
		}

		registered := usageLogAuditIndexMigrations[name]
		for _, indexName := range created {
			require.Containsf(t, registered, indexName,
				"%s creates index %s CONCURRENTLY but migrations_runner.go usageLogAuditIndexMigrations does not register it; "+
					"a failed build leaves an INVALID index that IF NOT EXISTS will skip", name, indexName)
		}
	}

	// 确认扫描范围确实覆盖了旧迁移与新迁移，避免目录变化后测试空转通过。
	require.Contains(t, scanned, "062_add_scheduler_and_usage_composite_indexes_notx.sql")
	require.Contains(t, scanned, "284_account_spark_shadow_indexes_notx.sql")
	require.Contains(t, scanned, "400_account_group_scheduler_indexes_notx.sql")
	require.Contains(t, scanned, "401_account_auto_pause_partial_index_notx.sql")
}

func TestV12Invalid400AccountGroupSchedulerIndexesAreDroppedBeforeRetry(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	for _, idx := range []string{
		"idx_account_groups_group_priority_account",
		"idx_account_groups_account_priority_group",
	} {
		mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS (")).
			WithArgs(idx).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectExec(regexp.QuoteMeta("DROP INDEX CONCURRENTLY IF EXISTS " + idx)).
			WillReturnResult(sqlmock.NewResult(0, 0))
	}

	err = prepareNonTransactionalMigration(context.Background(), db, "400_account_group_scheduler_indexes_notx.sql")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestV12Invalid401AutoPauseExpiryIndexIsDroppedBeforeRetry(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS (")).
		WithArgs("idx_accounts_autopause_expiry_due").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	mock.ExpectExec(regexp.QuoteMeta("DROP INDEX CONCURRENTLY IF EXISTS idx_accounts_autopause_expiry_due")).
		WillReturnResult(sqlmock.NewResult(0, 0))

	err = prepareNonTransactionalMigration(context.Background(), db, "401_account_auto_pause_partial_index_notx.sql")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestV09T02Invalid328aIndexIsDroppedBeforeRetry(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS (")).
		WithArgs("accounts_proxy_fallback_origin_id_idx").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	mock.ExpectExec(regexp.QuoteMeta("DROP INDEX CONCURRENTLY IF EXISTS accounts_proxy_fallback_origin_id_idx")).
		WillReturnResult(sqlmock.NewResult(0, 0))

	err = prepareNonTransactionalMigration(context.Background(), db, "328a_account_proxy_fallback_origin_idx_notx.sql")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestV09T40InvalidAPIKeyCostIndexIsDroppedBeforeRetry(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS (")).
		WithArgs("idx_usage_logs_api_key_created_cost").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	mock.ExpectExec(regexp.QuoteMeta("DROP INDEX CONCURRENTLY IF EXISTS idx_usage_logs_api_key_created_cost")).
		WillReturnResult(sqlmock.NewResult(0, 0))

	err = prepareNonTransactionalMigration(context.Background(), db, "331_usage_logs_api_key_created_cost_notx.sql")
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestConcurrentIndexCreatePatternMatchesVariants 固化匹配器覆盖面：不能只认
// IF NOT EXISTS 或未加引号的写法，否则新增迁移可能绕过登记检查。
func TestConcurrentIndexCreatePatternMatchesVariants(t *testing.T) {
	cases := map[string][]string{
		"CREATE INDEX CONCURRENTLY idx_a ON t(x);":                            {"idx_a"},
		"CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_b ON t(x);":        {"uq_b"},
		"create unique index concurrently if not exists public.uq_c on t(x);": {"uq_c"},
		`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS "uq_d" ON t(x);`:      {"uq_d"},
		"CREATE INDEX idx_e ON t(x);":                                         nil,
		"DROP INDEX CONCURRENTLY IF EXISTS uq_f;":                             nil,
	}
	for sql, want := range cases {
		var got []string
		for _, m := range concurrentIndexCreatePattern.FindAllStringSubmatch(sql, -1) {
			got = append(got, m[1])
		}
		require.Equal(t, want, got, sql)
	}
}
