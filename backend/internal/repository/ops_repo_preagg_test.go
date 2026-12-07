package repository

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAggregateHourlyRows_TTFTWeightedBySampleCount(t *testing.T) {
	rows := []opsHourlyMetricsRow{
		{
			// 100 successes, but only 1 streaming TTFT sample (1000ms).
			successCount:    100,
			ttftSampleCount: 1,
			durationP50:     sql.NullInt64{Int64: 2000, Valid: true},
			durationP90:     sql.NullInt64{Int64: 3000, Valid: true},
			durationAvg:     sql.NullFloat64{Float64: 2200, Valid: true},
			ttftP50:         sql.NullInt64{Int64: 1000, Valid: true},
			ttftP90:         sql.NullInt64{Int64: 1200, Valid: true},
			ttftP95:         sql.NullInt64{Int64: 1500, Valid: true},
			ttftP99:         sql.NullInt64{Int64: 1800, Valid: true},
			ttftAvg:         sql.NullFloat64{Float64: 1000, Valid: true},
			ttftMax:         sql.NullInt64{Int64: 2000, Valid: true},
		},
		{
			// 10 successes, 9 streaming TTFT samples (100ms).
			successCount:    10,
			ttftSampleCount: 9,
			durationP50:     sql.NullInt64{Int64: 500, Valid: true},
			durationP90:     sql.NullInt64{Int64: 800, Valid: true},
			durationAvg:     sql.NullFloat64{Float64: 600, Valid: true},
			ttftP50:         sql.NullInt64{Int64: 100, Valid: true},
			ttftP90:         sql.NullInt64{Int64: 200, Valid: true},
			ttftP95:         sql.NullInt64{Int64: 300, Valid: true},
			ttftP99:         sql.NullInt64{Int64: 400, Valid: true},
			ttftAvg:         sql.NullFloat64{Float64: 100, Valid: true},
			ttftMax:         sql.NullInt64{Int64: 500, Valid: true},
		},
		{
			// Historical/non-streaming row with ttftSampleCount=0 must not dilute TTFT.
			successCount:    500,
			ttftSampleCount: 0,
			ttftP50:         sql.NullInt64{Int64: 9999, Valid: true},
			ttftP90:         sql.NullInt64{Int64: 9999, Valid: true},
			ttftAvg:         sql.NullFloat64{Float64: 9999, Valid: true},
		},
	}

	got := aggregateHourlyRows(rows)
	require.Equal(t, int64(610), got.successCount)
	require.Equal(t, int64(10), got.ttftSampleCount)

	// Weighted by ttftSampleCount: (1000*1 + 100*9) / 10 = 190
	require.NotNil(t, got.ttft.P50)
	require.Equal(t, 190, *got.ttft.P50)
	// Weighted by ttftSampleCount: (1200*1 + 200*9) / 10 = 300
	require.NotNil(t, got.ttft.P90)
	require.Equal(t, 300, *got.ttft.P90)
	// Weighted by ttftSampleCount: (1000*1 + 100*9) / 10 = 190
	require.NotNil(t, got.ttft.Avg)
	require.Equal(t, 190, *got.ttft.Avg)

	// P95/P99/Max keep conservative MAX merge.
	require.NotNil(t, got.ttft.P95)
	require.Equal(t, 1500, *got.ttft.P95)
	require.NotNil(t, got.ttft.P99)
	require.Equal(t, 1800, *got.ttft.P99)
	require.NotNil(t, got.ttft.Max)
	require.Equal(t, 2000, *got.ttft.Max)
}

func TestUpsertHourlyAndDailyMetrics_TTFTSampleCount(t *testing.T) {
	start := time.Date(2026, 6, 5, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)

	t.Run("hourly upsert populates ttft_sample_count", func(t *testing.T) {
		db, mock := newSQLMock(t)
		repo := &opsRepository{db: db}

		mock.ExpectExec(`(?s)COUNT\(\*\) FILTER \(WHERE first_token_ms IS NOT NULL\) AS ttft_sample_count.*INSERT INTO ops_metrics_hourly.*ttft_sample_count.*ON CONFLICT.*ttft_sample_count = EXCLUDED\.ttft_sample_count`).
			WithArgs(start, end).
			WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, repo.UpsertHourlyMetrics(context.Background(), start, end))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("daily upsert sums and weights TTFT by ttft_sample_count", func(t *testing.T) {
		db, mock := newSQLMock(t)
		repo := &opsRepository{db: db}

		mock.ExpectExec(`(?s)INSERT INTO ops_metrics_daily.*ttft_sample_count.*COALESCE\(SUM\(ttft_sample_count\), 0\) AS ttft_sample_count.*ttft_p50_ms::double precision \* ttft_sample_count.*ttft_p90_ms::double precision \* ttft_sample_count.*ttft_avg_ms \* ttft_sample_count.*ON CONFLICT.*ttft_sample_count = EXCLUDED\.ttft_sample_count`).
			WithArgs(start, end).
			WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, repo.UpsertDailyMetrics(context.Background(), start, end))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestQueryUsageLatency_ReturnsTTFTSampleCount(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &opsRepository{db: db}

	start := time.Date(2026, 6, 5, 1, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)

	mock.ExpectQuery(`(?s)COUNT\(first_token_ms\) AS ttft_sample_count`).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{
			"duration_p50", "duration_p90", "duration_p95", "duration_p99", "duration_avg", "duration_max",
			"ttft_p50", "ttft_p90", "ttft_p95", "ttft_p99", "ttft_avg", "ttft_max", "ttft_sample_count",
		}).AddRow(
			1000.0, 2000.0, 2500.0, 3000.0, 1100.0, int64(3500),
			200.0, 400.0, 500.0, 600.0, 250.0, int64(700), int64(42),
		))

	duration, ttft, sampleCount, err := repo.queryUsageLatency(context.Background(), &service.OpsDashboardFilter{}, start, end)
	require.NoError(t, err)
	require.Equal(t, int64(42), sampleCount)
	require.NotNil(t, duration.P50)
	require.Equal(t, 1000, *duration.P50)
	require.NotNil(t, ttft.P50)
	require.Equal(t, 200, *ttft.P50)
	require.NoError(t, mock.ExpectationsWereMet())
}
