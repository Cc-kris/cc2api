//go:build unit

package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

func TestGetAllGroupUsageSummaryUsesHalfOpenSnapshotWindows(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	loc, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	window := usagestats.GroupUsageSummaryWindow{
		SnapshotNow:    time.Date(2024, 3, 11, 9, 0, 0, 0, loc),
		YesterdayStart: time.Date(2024, 3, 9, 0, 0, 0, 0, loc),
		TodayStart:     time.Date(2024, 3, 10, 0, 0, 0, 0, loc),
		WeekStart:      time.Date(2024, 3, 11, 0, 0, 0, 0, loc),
		MonthStart:     time.Date(2024, 3, 1, 0, 0, 0, 0, loc),
	}
	mock.ExpectQuery(regexp.QuoteMeta("LEFT JOIN usage_logs ul ON ul.group_id = g.id AND ul.created_at < $2")).
		WithArgs(window.TodayStart, window.SnapshotNow, window.YesterdayStart, window.TodayStart, window.WeekStart, window.MonthStart).
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "total_cost", "today_cost", "yesterday_cost", "this_week_cost", "this_month_cost"}).
			AddRow(int64(4), 8.5, 0.0, 0.0, 0.0, 3.25))

	repo := newUsageLogRepositoryWithSQL(nil, db)
	results, err := repo.GetAllGroupUsageSummary(context.Background(), window)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.Equal(t, int64(4), results[0].GroupID)
	require.Equal(t, 8.5, results[0].TotalCost)
	require.Zero(t, results[0].TodayCost)
	require.NotNil(t, results[0].YesterdayCost)
	require.Zero(t, *results[0].YesterdayCost, "available zero must stay distinguishable from unavailable")
	require.NotNil(t, results[0].ThisWeekCost)
	require.Zero(t, *results[0].ThisWeekCost, "available zero must remain numeric")
	require.NotNil(t, results[0].ThisMonthCost)
	require.Equal(t, 3.25, *results[0].ThisMonthCost)
	require.NoError(t, mock.ExpectationsWereMet())
}
