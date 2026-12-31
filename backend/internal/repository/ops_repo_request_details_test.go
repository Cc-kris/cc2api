package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestListRequestDetails_ReturnsAccountName(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := &opsRepository{db: db}
	start := time.Date(2026, 5, 22, 1, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	createdAt := start.Add(5 * time.Minute)

	const status = "COALESCE(NULLIF(o.upstream_status_code, 0), o.status_code, 0)"
	mock.ExpectQuery(`(?s)FROM usage_logs ul.*NOT EXISTS .*FROM ops_error_logs oe.*`+
		regexp.QuoteMeta(status+" AS status_code")+`.*FROM ops_error_logs o.*o\.is_count_tokens = FALSE.*`+
		regexp.QuoteMeta(status+" >= 400")+`.*SELECT COUNT\(1\) FROM combined`).
		WithArgs(start, end).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(int64(1)))

	rows := sqlmock.NewRows([]string{
		"kind", "created_at", "request_id", "platform", "model", "requested_model", "upstream_model", "duration_ms", "first_token_ms", "status_code", "error_id",
		"phase", "severity", "message", "user_id", "user_email", "api_key_id", "account_id", "account_name", "group_id", "group_name", "stream",
	}).AddRow(
		"success", createdAt, "req-1", "openai", "gpt-5.4", "gpt-5.4", "gpt-5.4-upstream", 123, 45, nil, nil,
		nil, nil, nil, int64(11), "user@example.com", int64(22), int64(42), "上游账号", int64(33), "默认分组", false,
	)
	mock.ExpectQuery("(?s)SELECT\\s+kind,.*account_name.*FROM combined").
		WithArgs(start, end, 10, 0).
		WillReturnRows(rows)

	got, total, err := repo.ListRequestDetails(context.Background(), &service.OpsRequestDetailFilter{
		StartTime: &start,
		EndTime:   &end,
		Page:      1,
		PageSize:  10,
	})

	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Equal(t, int64(1), total)
	require.Len(t, got, 1)
	require.Equal(t, "user@example.com", got[0].UserEmail)
	require.Equal(t, "上游账号", got[0].AccountName)
	require.Equal(t, "默认分组", got[0].GroupName)
	require.Equal(t, "gpt-5.4", got[0].RequestedModel)
	require.Equal(t, "gpt-5.4-upstream", got[0].UpstreamModel)
	require.NotNil(t, got[0].AccountID)
	require.Equal(t, int64(42), *got[0].AccountID)
	require.NotNil(t, got[0].FirstTokenMs)
	require.Equal(t, 45, *got[0].FirstTokenMs)
}

func TestOpsRepositoryListRequestDetails_LatencySort(t *testing.T) {
	for _, tc := range []struct {
		name  string
		sort  string
		order string
	}{
		{name: "TTFT", sort: "ttft_desc", order: "first_token_ms DESC NULLS LAST, created_at DESC"},
		{name: "duration", sort: "duration_desc", order: "duration_ms DESC NULLS LAST, created_at DESC"},
		{name: "default", order: "created_at DESC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newSQLMock(t)
			repo := &opsRepository{db: db}
			start := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
			end := start.Add(time.Hour)
			filter := &service.OpsRequestDetailFilter{
				StartTime: &start,
				EndTime:   &end,
				Sort:      tc.sort,
				Page:      2,
				PageSize:  10,
			}

			mock.ExpectQuery(`SELECT COUNT\(1\) FROM combined`).
				WithArgs(start, end).
				WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(13))
			rows := sqlmock.NewRows([]string{
				"kind", "created_at", "request_id", "platform", "model", "requested_model", "upstream_model", "duration_ms", "first_token_ms",
				"status_code", "error_id", "phase", "severity", "message", "user_id", "user_email", "api_key_id", "account_id", "account_name", "group_id", "group_name", "stream",
			}).
				AddRow("success", start, "req-slow", "openai", "gpt-5.5", "gpt-5.5", "gpt-5.5", 12000, 800, nil, nil, nil, nil, nil, 1, "u@example.com", 2, 3, "acc", 4, "grp", true).
				AddRow("error", start, "req-zero", "openai", "gpt-5.5", "gpt-5.5", "gpt-5.5", 9000, 0, 502, 5, "upstream", "error", "failed", 1, "u@example.com", 2, 3, "acc", 4, "grp", true).
				AddRow("success", start, "req-missing", "openai", "gpt-5.5", "gpt-5.5", "gpt-5.5", 5000, nil, nil, nil, nil, nil, nil, 1, "u@example.com", 2, 3, "acc", 4, "grp", false)
			mock.ExpectQuery(`(?s)ul\.first_token_ms AS first_token_ms.*o\.time_to_first_token_ms AS first_token_ms.*SELECT.*duration_ms,\s+first_token_ms,.*ORDER BY `+tc.order+`\s+LIMIT \$3 OFFSET \$4`).
				WithArgs(start, end, 10, 10).
				WillReturnRows(rows)

			items, total, err := repo.ListRequestDetails(context.Background(), filter)
			require.NoError(t, err)
			require.EqualValues(t, 13, total)
			require.Len(t, items, 3)
			require.NotNil(t, items[0].FirstTokenMs)
			require.Equal(t, 800, *items[0].FirstTokenMs)
			require.Equal(t, 12000, *items[0].DurationMs)
			require.NotNil(t, items[1].FirstTokenMs)
			require.Zero(t, *items[1].FirstTokenMs)
			require.Nil(t, items[2].FirstTokenMs)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
