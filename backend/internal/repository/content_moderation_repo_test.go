package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestContentModerationRepositoryCreateLogMatchedKeywordAndEngineMeta(t *testing.T) {
	t.Run("keyword block without engine meta", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		repo := NewContentModerationRepository(db)
		now := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
		logItem := &service.ContentModerationLog{
			RequestID:         "req-kw-1",
			Endpoint:          "/v1/chat/completions",
			Provider:          "openai",
			Model:             "gpt-5.4",
			Mode:              service.ContentModerationModePreBlock,
			Action:            service.ContentModerationActionKeywordBlock,
			Flagged:           true,
			HighestCategory:   "keyword",
			HighestScore:      1.0,
			MatchedKeyword:    "secret-token",
			CategoryScores:    map[string]float64{"keyword": 1.0},
			ThresholdSnapshot: map[string]float64{"sexual": 0.65},
			InputExcerpt:      "excerpt",
		}

		mock.ExpectQuery(`INSERT INTO content_moderation_logs`).
			WithArgs(
				"req-kw-1", nil, "", nil, "", nil, "",
				"/v1/chat/completions", "openai", "gpt-5.4", service.ContentModerationModePreBlock, service.ContentModerationActionKeywordBlock, true, "keyword", 1.0,
				`{"keyword":1}`, `{"sexual":0.65}`, "excerpt", nil, "",
				0, false, false, nil, "secret-token", nil,
			).
			WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(int64(101), now))

		err = repo.CreateLog(context.Background(), logItem)
		require.NoError(t, err)
		require.Equal(t, int64(101), logItem.ID)
		require.Equal(t, now, logItem.CreatedAt)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("api audit with engine meta", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		repo := NewContentModerationRepository(db)
		now := time.Date(2026, 12, 7, 8, 5, 0, 0, time.UTC)
		latency := 42
		logItem := &service.ContentModerationLog{
			RequestID:         "req-api-1",
			Endpoint:          "/v1/chat/completions",
			Provider:          "openai",
			Model:             "gpt-5.4",
			Mode:              service.ContentModerationModePreBlock,
			Action:            service.ContentModerationActionBlock,
			Flagged:           true,
			HighestCategory:   "sexual",
			HighestScore:      0.95,
			CategoryScores:    map[string]float64{"sexual": 0.95},
			ThresholdSnapshot: map[string]float64{"sexual": 0.65},
			InputExcerpt:      "excerpt",
			UpstreamLatencyMS: &latency,
			EngineMeta: &service.ContentModerationEngineMeta{
				Engine: service.ContentModerationEngineOpenAI,
				Model:  "omni-moderation-2024-09-26",
			},
		}

		mock.ExpectQuery(`INSERT INTO content_moderation_logs`).
			WithArgs(
				"req-api-1", nil, "", nil, "", nil, "",
				"/v1/chat/completions", "openai", "gpt-5.4", service.ContentModerationModePreBlock, service.ContentModerationActionBlock, true, "sexual", 0.95,
				`{"sexual":0.95}`, `{"sexual":0.65}`, "excerpt", 42, "",
				0, false, false, nil, "", `{"engine":"openai","model":"omni-moderation-2024-09-26","rules_version":"","skipped_images":0}`,
			).
			WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(int64(102), now))

		err = repo.CreateLog(context.Background(), logItem)
		require.NoError(t, err)
		require.Equal(t, int64(102), logItem.ID)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestContentModerationRepositoryListLogsMatchedKeywordAndEngineMeta(t *testing.T) {
	columns := []string{
		"id", "request_id", "user_id", "user_email", "api_key_id", "api_key_name", "group_id", "group_name",
		"endpoint", "provider", "model", "mode", "action", "flagged", "highest_category", "highest_score",
		"category_scores", "threshold_snapshot", "input_excerpt", "upstream_latency_ms", "error",
		"violation_count", "auto_banned", "email_sent", "user_status", "queue_delay_ms", "matched_keyword", "created_at", "engine_meta",
	}
	now := time.Date(2026, 12, 7, 8, 10, 0, 0, time.UTC)

	t.Run("matched keyword with nil engine meta", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		repo := NewContentModerationRepository(db)
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM content_moderation_logs`).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(int64(1)))
		mock.ExpectQuery(`SELECT\s+l\.id,`).
			WithArgs(20, 0).
			WillReturnRows(sqlmock.NewRows(columns).AddRow(
				int64(1), "req-1", nil, "u@example.com", nil, "k1", nil, "g1",
				"/v1/chat/completions", "openai", "gpt-5.4", "pre_block", "keyword_block", true, "keyword", 1.0,
				[]byte(`{"keyword":1}`), []byte(`{"sexual":0.65}`), "excerpt", nil, "",
				1, false, false, "active", nil, "secret-token", now, nil,
			))

		items, page, err := repo.ListLogs(context.Background(), service.ContentModerationLogFilter{
			Pagination: pagination.PaginationParams{Page: 1, PageSize: 20},
		})
		require.NoError(t, err)
		require.Equal(t, int64(1), page.Total)
		require.Len(t, items, 1)
		require.Equal(t, "secret-token", items[0].MatchedKeyword)
		require.Nil(t, items[0].EngineMeta)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("empty matched keyword with openai engine meta", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		repo := NewContentModerationRepository(db)
		mock.ExpectQuery(`SELECT COUNT\(\*\) FROM content_moderation_logs`).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(int64(1)))
		mock.ExpectQuery(`SELECT\s+l\.id,`).
			WithArgs(20, 0).
			WillReturnRows(sqlmock.NewRows(columns).AddRow(
				int64(2), "req-2", nil, "u@example.com", nil, "k1", nil, "g1",
				"/v1/chat/completions", "openai", "gpt-5.4", "pre_block", "block", true, "sexual", 0.91,
				[]byte(`{"sexual":0.91}`), []byte(`{"sexual":0.65}`), "excerpt", int64(35), "",
				2, false, true, "active", nil, "", now, []byte(`{"engine":"openai","model":"omni-moderation-latest"}`),
			))

		items, page, err := repo.ListLogs(context.Background(), service.ContentModerationLogFilter{
			Pagination: pagination.PaginationParams{Page: 1, PageSize: 20},
		})
		require.NoError(t, err)
		require.Equal(t, int64(1), page.Total)
		require.Len(t, items, 1)
		require.Empty(t, items[0].MatchedKeyword)
		require.NotNil(t, items[0].EngineMeta)
		require.Equal(t, service.ContentModerationEngineOpenAI, items[0].EngineMeta.Engine)
		require.Equal(t, "omni-moderation-latest", items[0].EngineMeta.Model)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestContentModerationRepositoryCountFlaggedByUserSinceExcludesLogOnlyModes(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := NewContentModerationRepository(db)
	since := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)

	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM content_moderation_logs WHERE user_id = \$1 AND flagged = TRUE AND mode <> 'cyber_log_only' AND mode <> 'risk_control_log_only' AND created_at >= \$2`).
		WithArgs(int64(12), since).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(3))

	count, err := repo.CountFlaggedByUserSince(context.Background(), 12, since)
	require.NoError(t, err)
	require.Equal(t, 3, count)
	require.NoError(t, mock.ExpectationsWereMet())
}
