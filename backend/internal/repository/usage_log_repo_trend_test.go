package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestDashboardUserUsageTrend_MetricOrderingAndCacheTokens(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC)

	t.Run("tokens metric includes cache tokens and orders by tokens", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		repo := &usageLogRepository{sql: db}
		rows := sqlmock.NewRows([]string{"date", "user_id", "email", "username", "requests", "tokens", "cost", "actual_cost"}).
			AddRow("2026-03-01", int64(1), "tokens@test.com", "tokens", int64(5), int64(1500), 0.2, 0.1).
			AddRow("2026-03-01", int64(2), "spend@test.com", "spend", int64(1), int64(100), 5.0, 5.0)

		mock.ExpectQuery(`ORDER BY SUM\(input_tokens::bigint \+ output_tokens \+ cache_creation_tokens \+ cache_read_tokens\) DESC, user_id ASC[\s\S]*ORDER BY date ASC, tokens DESC, u\.user_id ASC`).
			WithArgs(start, end, 12, start, end).
			WillReturnRows(rows)

		got, err := repo.GetUserUsageTrend(context.Background(), start, end, "day", 12, "tokens")
		require.NoError(t, err)
		require.Len(t, got, 2)
		require.Equal(t, int64(1), got[0].UserID)
		require.Equal(t, int64(1500), got[0].Tokens)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("actual_cost metric ranks and orders by actual_cost", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		repo := &usageLogRepository{sql: db}
		rows := sqlmock.NewRows([]string{"date", "user_id", "email", "username", "requests", "tokens", "cost", "actual_cost"}).
			AddRow("2026-03-01", int64(2), "spend@test.com", "spend", int64(1), int64(100), 5.0, 5.0).
			AddRow("2026-03-01", int64(1), "tokens@test.com", "tokens", int64(5), int64(1500), 0.2, 0.1)

		mock.ExpectQuery(`ORDER BY SUM\(actual_cost\) DESC, user_id ASC[\s\S]*ORDER BY date ASC, actual_cost DESC, u\.user_id ASC`).
			WithArgs(start, end, 12, start, end).
			WillReturnRows(rows)

		got, err := repo.GetUserUsageTrend(context.Background(), start, end, "day", 12, "actual_cost")
		require.NoError(t, err)
		require.Len(t, got, 2)
		require.Equal(t, int64(2), got[0].UserID)
		require.Equal(t, 5.0, got[0].ActualCost)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
