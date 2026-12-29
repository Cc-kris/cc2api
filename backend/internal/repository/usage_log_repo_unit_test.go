//go:build unit

package repository

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestSafeDateFormat(t *testing.T) {
	tests := []struct {
		name        string
		granularity string
		expected    string
	}{
		// 合法值
		{"hour", "hour", "YYYY-MM-DD HH24:00"},
		{"day", "day", "YYYY-MM-DD"},
		{"week", "week", "IYYY-IW"},
		{"month", "month", "YYYY-MM"},

		// 非法值回退到默认
		{"空字符串", "", "YYYY-MM-DD"},
		{"未知粒度 year", "year", "YYYY-MM-DD"},
		{"未知粒度 minute", "minute", "YYYY-MM-DD"},

		// 恶意字符串
		{"SQL 注入尝试", "'; DROP TABLE users; --", "YYYY-MM-DD"},
		{"带引号", "day'", "YYYY-MM-DD"},
		{"带括号", "day)", "YYYY-MM-DD"},
		{"Unicode", "日", "YYYY-MM-DD"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := safeDateFormat(tc.granularity)
			require.Equal(t, tc.expected, got, "safeDateFormat(%q)", tc.granularity)
		})
	}
}

func TestBuildUsageLogBatchInsertQuery_UsesConflictDoNothing(t *testing.T) {
	log := &service.UsageLog{
		UserID:       1,
		APIKeyID:     2,
		AccountID:    3,
		RequestID:    "req-batch-no-update",
		Model:        "gpt-5",
		InputTokens:  10,
		OutputTokens: 5,
		TotalCost:    1.2,
		ActualCost:   1.2,
		CreatedAt:    time.Now().UTC(),
	}
	prepared := prepareUsageLogInsert(log)

	query, _ := buildUsageLogBatchInsertQuery([]string{usageLogBatchKey(log.RequestID, log.APIKeyID)}, map[string]usageLogInsertPrepared{
		usageLogBatchKey(log.RequestID, log.APIKeyID): prepared,
	})

	require.Contains(t, query, "ON CONFLICT (request_id, api_key_id) DO NOTHING")
	require.NotContains(t, strings.ToUpper(query), "DO UPDATE")
}

// P1-10: Gemini 模拟配额请求计数 SQL 必须排除显式缓存纯存储续期（gcache:patch:%），避免纯续期消耗模型请求次数。
func TestGetGeminiUsageTotalsBatch_ExcludesCachePatchStorageOnlyRequests(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	start := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	accountIDs := []int64{42, 43}

	mock.ExpectQuery(
		regexp.QuoteMeta("COALESCE(SUM(CASE WHEN COALESCE(request_id, '') LIKE 'gcache:patch:%' THEN 0 WHEN LOWER(COALESCE(model, '')) LIKE '%flash%' OR LOWER(COALESCE(model, '')) LIKE '%lite%' THEN 1 ELSE 0 END), 0) AS flash_requests") +
			`[\s\S]*` +
			regexp.QuoteMeta("COALESCE(SUM(CASE WHEN COALESCE(request_id, '') LIKE 'gcache:patch:%' THEN 0 WHEN LOWER(COALESCE(model, '')) LIKE '%flash%' OR LOWER(COALESCE(model, '')) LIKE '%lite%' THEN 0 ELSE 1 END), 0) AS pro_requests"),
	).WithArgs(pq.Array(accountIDs), start, end).
		WillReturnRows(sqlmock.NewRows([]string{
			"account_id", "flash_requests", "pro_requests", "flash_tokens", "pro_tokens", "flash_cost", "pro_cost",
		}).AddRow(int64(42), int64(1), int64(2), int64(1000), int64(2000), 0.15, 0.45))

	repo := newUsageLogRepositoryWithSQL(nil, db)
	got, err := repo.GetGeminiUsageTotalsBatch(context.Background(), accountIDs, start, end)
	require.NoError(t, err)
	require.Equal(t, int64(1), got[42].FlashRequests)
	require.Equal(t, int64(2), got[42].ProRequests)
	require.InDelta(t, 0.15, got[42].FlashCost, 1e-12)
	require.InDelta(t, 0.45, got[42].ProCost, 1e-12)
	require.Zero(t, got[43].FlashRequests)
	require.NoError(t, mock.ExpectationsWereMet())
}

// P1-10: 单账号模型聚合 SQL（GetModelStatsWithFilters）同样必须排除显式缓存纯存储续期（gcache:patch:%）的请求次数，同时保留费用汇总。
func TestGetModelStatsWithFilters_ExcludesCachePatchStorageOnlyRequests(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	start := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)

	mock.ExpectQuery(
		regexp.QuoteMeta("COALESCE(SUM(CASE WHEN COALESCE(request_id, '') LIKE 'gcache:patch:%' THEN 0 ELSE 1 END), 0) as requests") +
			`[\s\S]*` +
			regexp.QuoteMeta("AND account_id = $3"),
	).WithArgs(start, end, int64(42)).
		WillReturnRows(sqlmock.NewRows([]string{
			"model", "requests", "input_tokens", "output_tokens", "cache_creation_tokens", "cache_read_tokens",
			"total_tokens", "cost", "actual_cost", "account_cost",
		}).AddRow("gemini-2.5-pro", int64(1), int64(1000), int64(0), int64(0), int64(0), int64(1000), 12.5, 12.5, 12.5))

	repo := newUsageLogRepositoryWithSQL(nil, db)
	stats, err := repo.GetModelStatsWithFilters(context.Background(), start, end, 0, 0, 42, 0, nil, nil, nil, nil)
	require.NoError(t, err)
	require.Len(t, stats, 1)
	require.Equal(t, "gemini-2.5-pro", stats[0].Model)
	require.Equal(t, int64(1), stats[0].Requests)
	require.InDelta(t, 12.5, stats[0].ActualCost, 1e-12)
	require.NoError(t, mock.ExpectationsWereMet())
}
