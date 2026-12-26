package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// V07-T41 / V07-AC76: native_compaction_v2 is an orthogonal usage filter.
// These offline tests pin the SQL wiring; they need neither a database nor an
// upstream call.

func TestUsageLogRepositoryListWithFiltersNativeCompactionV2(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	nativeCompactionV2 := true
	filters := usagestats.UsageLogFilters{NativeCompactionV2: &nativeCompactionV2, ExactTotal: true}

	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM usage_logs WHERE native_compaction_v2 = $1")).
		WithArgs(true).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(int64(0)))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT ")+".*"+regexp.QuoteMeta(" FROM usage_logs WHERE native_compaction_v2 = $1 ORDER BY id DESC LIMIT $2 OFFSET $3")).
		WithArgs(true, 20, 0).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	logs, page, err := repo.ListWithFilters(context.Background(), pagination.PaginationParams{Page: 1, PageSize: 20}, filters)
	require.NoError(t, err)
	require.Empty(t, logs)
	require.NotNil(t, page)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUsageLogRepositoryGetStatsWithFiltersNativeCompactionV2(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	nativeCompactionV2 := true

	mock.ExpectQuery("(?s)FROM usage_logs WHERE native_compaction_v2 = \\$1").
		WithArgs(true).
		WillReturnRows(sqlmock.NewRows([]string{
			"total_requests", "total_input_tokens", "total_output_tokens", "total_cache_tokens",
			"total_cache_creation_tokens", "total_cache_read_tokens",
			"total_cost", "total_actual_cost", "total_account_cost", "avg_duration_ms",
		}).AddRow(int64(0), int64(0), int64(0), int64(0), int64(0), int64(0), 0.0, 0.0, 0.0, 0.0))

	_, err := repo.GetStatsWithFilters(context.Background(), usagestats.UsageLogFilters{NativeCompactionV2: &nativeCompactionV2})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUsageLogRepositoryUsageTrendNativeCompactionV2BypassesPreaggregate(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	nativeCompactionV2 := true

	mock.ExpectQuery("(?s)FROM usage_logs.*AND native_compaction_v2 = \\$3").
		WithArgs(start, end, true).
		WillReturnRows(sqlmock.NewRows([]string{"date", "requests", "input_tokens", "output_tokens", "cache_creation_tokens", "cache_read_tokens", "total_tokens", "cost", "actual_cost"}))

	_, err := repo.GetUsageTrendWithFilters(context.Background(), start, end, "day", 0, 0, 0, 0, "", nil, nil, &nativeCompactionV2, nil)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUsageLogRepositoryModelStatsNativeCompactionV2(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	nativeCompactionV2 := true

	mock.ExpectQuery("(?s)FROM usage_logs.*AND native_compaction_v2 = \\$3").
		WithArgs(start, end, true).
		WillReturnRows(sqlmock.NewRows([]string{
			"model", "requests", "input_tokens", "output_tokens", "cache_creation_tokens",
			"cache_read_tokens", "total_tokens", "cost", "actual_cost", "account_cost",
		}))

	_, err := repo.GetModelStatsWithFilters(context.Background(), start, end, 0, 0, 0, 0, nil, nil, &nativeCompactionV2, nil)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUsageLogRepositoryGroupStatsNativeCompactionV2(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	nativeCompactionV2 := true

	mock.ExpectQuery("(?s)FROM usage_logs ul.*AND ul.native_compaction_v2 = \\$3").
		WithArgs(start, end, true).
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "group_name", "requests", "total_tokens", "cost", "actual_cost", "account_cost"}))

	_, err := repo.GetGroupStatsWithFilters(context.Background(), start, end, 0, 0, 0, 0, nil, nil, &nativeCompactionV2, nil)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUsageLogRepositoryUserBreakdownNativeCompactionV2(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &usageLogRepository{sql: db}
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	nativeCompactionV2 := true

	mock.ExpectQuery("(?s)FROM usage_logs ul.*AND ul.native_compaction_v2 = \\$3").
		WithArgs(start, end, true).
		WillReturnRows(sqlmock.NewRows([]string{"user_id", "email", "requests", "input_tokens", "output_tokens", "cache_tokens", "total_tokens", "cost", "actual_cost", "account_cost"}))

	_, err := repo.GetUserBreakdownStats(context.Background(), start, end, usagestats.UserBreakdownDimension{
		NativeCompactionV2: &nativeCompactionV2,
	}, 0)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestShouldUsePreaggregatedTrendRejectsNativeCompactionV2Filter(t *testing.T) {
	nativeCompactionV2 := true
	require.True(t, shouldUsePreaggregatedTrend("day", 0, 0, 0, 0, "", nil, nil, nil, nil, ""))
	require.False(t, shouldUsePreaggregatedTrend("day", 0, 0, 0, 0, "", nil, nil, &nativeCompactionV2, nil, ""))
}

func TestPrepareUsageLogInsert_PersistsNativeCompactionV2WithoutChangingRequestType(t *testing.T) {
	log := &service.UsageLog{
		UserID:             1,
		APIKeyID:           2,
		AccountID:          3,
		RequestID:          "req-native-compaction-v2",
		Model:              "gpt-5",
		RequestedModel:     "gpt-5",
		RequestType:        service.RequestTypeStream,
		NativeCompactionV2: true,
		CreatedAt:          time.Date(2025, 1, 5, 13, 0, 0, 0, time.UTC),
	}

	prepared := prepareUsageLogInsert(log)

	require.Len(t, prepared.args, len(usageLogInsertArgTypes))
	require.Equal(t, "boolean", usageLogInsertArgTypes[len(usageLogInsertArgTypes)-2])
	require.Equal(t, true, prepared.args[len(prepared.args)-2])
	require.Equal(t, "boolean", usageLogInsertArgTypes[len(usageLogInsertArgTypes)-1])
	require.Equal(t, false, prepared.args[len(prepared.args)-1])
	require.Equal(t, int16(service.RequestTypeStream), prepared.args[26])
	require.Equal(t, service.RequestTypeStream, log.RequestType)

	// session_id must precede native_compaction_v2 and long_context_billing_applied in the arg table.
	sessionIdx := -1
	for i, typ := range usageLogInsertArgTypes {
		if typ == "text" && i == len(usageLogInsertArgTypes)-4 {
			sessionIdx = i
		}
	}
	require.Equal(t, len(usageLogInsertArgTypes)-4, sessionIdx)
	require.Equal(t, "text", usageLogInsertArgTypes[len(usageLogInsertArgTypes)-4])
}

func TestPrepareUsageLogInsert_PersistsLongContextBillingApplied(t *testing.T) {
	for _, applied := range []bool{false, true} {
		log := &service.UsageLog{
			UserID:                    1,
			APIKeyID:                  2,
			AccountID:                 3,
			RequestID:                 "req-long-context",
			Model:                     "gpt-5.4",
			RequestedModel:            "gpt-5.4",
			LongContextBillingApplied: applied,
			CreatedAt:                 time.Date(2026, 9, 5, 13, 0, 0, 0, time.UTC),
		}
		prepared := prepareUsageLogInsert(log)
		require.Len(t, prepared.args, len(usageLogInsertArgTypes))
		require.Equal(t, "boolean", usageLogInsertArgTypes[len(usageLogInsertArgTypes)-1])
		require.Equal(t, applied, prepared.args[len(prepared.args)-1])
	}
}
