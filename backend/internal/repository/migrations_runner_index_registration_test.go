package repository

import (
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

// concurrentIndexCreatePattern 匹配 *_notx.sql 中的 CREATE [UNIQUE] INDEX CONCURRENTLY IF NOT EXISTS <name>。
var concurrentIndexCreatePattern = regexp.MustCompile(
	`(?i)CREATE\s+(?:UNIQUE\s+)?INDEX\s+CONCURRENTLY\s+IF\s+NOT\s+EXISTS\s+([A-Za-z_][A-Za-z0-9_]*)`,
)

// invalidIndexCleanupScanFrom 是需要登记失效索引清理的最低迁移序号（含）。
const invalidIndexCleanupScanFrom = 283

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

	// 确认扫描范围确实覆盖了 284，避免目录变化后测试空转通过。
	require.Contains(t, scanned, "284_account_spark_shadow_indexes_notx.sql")
}
