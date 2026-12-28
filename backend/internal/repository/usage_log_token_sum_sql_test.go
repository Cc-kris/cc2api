package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestTokenSumSQLQueriesPromoteFirstOperandToBigInt(t *testing.T) {
	start := time.Date(2026, 6, 5, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	t.Run("usageLogRepository.getPerformanceStats uses input_tokens::bigint", func(t *testing.T) {
		db, mock := newSQLMock(t)
		repo := newUsageLogRepositoryWithSQL(nil, db)

		mock.ExpectQuery(`(?s)COALESCE\(SUM\(input_tokens::bigint \+ output_tokens\), 0\) as token_count`).
			WithArgs(sqlmock.AnyArg(), int64(42)).
			WillReturnRows(sqlmock.NewRows([]string{"request_count", "token_count"}).AddRow(int64(10), int64(5000)))

		rpm, tpm, err := repo.getPerformanceStats(context.Background(), 42)
		require.NoError(t, err)
		require.Equal(t, int64(2), rpm)
		require.Equal(t, int64(1000), tpm)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("usageLogRepository.GetUserStats uses input_tokens::bigint", func(t *testing.T) {
		db, mock := newSQLMock(t)
		repo := newUsageLogRepositoryWithSQL(nil, db)

		mock.ExpectQuery(`(?s)COALESCE\(SUM\(input_tokens::bigint \+ output_tokens \+ cache_creation_tokens \+ cache_read_tokens\), 0\) as total_tokens`).
			WithArgs(int64(7), start, end).
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "total_tokens", "total_cost", "input_tokens", "output_tokens", "cache_read_tokens",
			}).AddRow(int64(2), int64(4294967294), 1.25, int64(2147483647), int64(2147483647), int64(0)))

		stats, err := repo.GetUserStats(context.Background(), 7, start, end)
		require.NoError(t, err)
		require.Equal(t, int64(4294967294), stats.TotalTokens)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("opsRepository.UpsertHourlyMetrics uses ul.input_tokens::bigint", func(t *testing.T) {
		db, mock := newSQLMock(t)
		repo := &opsRepository{db: db}

		mock.ExpectExec(`(?s)\(ul\.input_tokens::bigint \+ ul\.output_tokens \+ ul\.cache_creation_tokens \+ ul\.cache_read_tokens\) AS tokens`).
			WithArgs(start, end).
			WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, repo.UpsertHourlyMetrics(context.Background(), start, end))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("opsRepository.queryUsageCounts uses input_tokens::bigint", func(t *testing.T) {
		db, mock := newSQLMock(t)
		repo := &opsRepository{db: db}

		mock.ExpectQuery(`(?s)COALESCE\(SUM\(input_tokens::bigint \+ output_tokens \+ cache_creation_tokens \+ cache_read_tokens\), 0\) AS token_consumed`).
			WithArgs(start, end).
			WillReturnRows(sqlmock.NewRows([]string{"success_count", "token_consumed"}).AddRow(int64(3), int64(4294967294)))

		successCount, tokenConsumed, err := repo.queryUsageCounts(context.Background(), &service.OpsDashboardFilter{}, start, end)
		require.NoError(t, err)
		require.Equal(t, int64(3), successCount)
		require.Equal(t, int64(4294967294), tokenConsumed)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("opsRepository.ListPromptCacheStats promotes cache token sums to bigint", func(t *testing.T) {
		db, mock := newSQLMock(t)
		repo := &opsRepository{db: db}

		mock.ExpectQuery(`(?s)COALESCE\(SUM\(ul\.cache_creation_tokens::bigint \+ ul\.cache_creation_5m_tokens \+ ul\.cache_creation_1h_tokens\), 0\)::bigint AS write_tokens`).
			WithArgs(start, end).
			WillReturnRows(sqlmock.NewRows([]string{"read_tokens", "write_tokens", "estimated_saved_amount"}).AddRow(int64(100), int64(5000000000), "1.50"))
		mock.ExpectQuery(`(?s)AND \(ul\.cache_read_tokens::bigint \+ ul\.cache_creation_tokens \+ ul\.cache_creation_5m_tokens \+ ul\.cache_creation_1h_tokens\) > 0`).
			WithArgs(start, end).
			WillReturnRows(sqlmock.NewRows([]string{"model"}))

		stats, err := repo.ListPromptCacheStats(context.Background(), &service.CacheStatsFilter{StartTime: start, EndTime: end})
		require.NoError(t, err)
		require.Equal(t, int64(5000000000), stats.WriteTokens)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
