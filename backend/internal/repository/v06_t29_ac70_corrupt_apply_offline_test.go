package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// AC70 requires that corrupt journal data is never applied as zero usage and,
// critically, never overwrites an existing quota row with zero. ReadQuotaUsage
// marks such entries Invalid; this offline fixture drives the production
// ApplyQuotaUsage against SQL expectations so the applied snapshot is asserted
// without a database (no socket, no network).
func TestV06AC70CorruptJournalBatchDoesNotOverwriteUsageWithZero(t *testing.T) {
	const rowID, userID int64 = 7, 42
	const platform = "openai"
	at := time.Date(2026, 11, 18, 12, 0, 0, 0, timezone.Location()).UTC()
	day, week, month := timezone.StartOfDay(at), timezone.StartOfWeek(at), at.Add(-2*time.Hour)

	newRepo := func(t *testing.T) (*userPlatformQuotaRepository, sqlmock.Sqlmock, func()) {
		t.Helper()
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := &userPlatformQuotaRepository{client: client}
		return repo, mock, func() { _ = client.Close() }
	}
	expectCursor := func(mock sqlmock.Sqlmock, prevMS, prevSeq int64) {
		mock.ExpectQuery(regexp.QuoteMeta(`SELECT last_ms,last_seq FROM user_platform_quota_journal_cursor WHERE singleton FOR UPDATE`)).
			WillReturnRows(sqlmock.NewRows([]string{"last_ms", "last_seq"}).AddRow(prevMS, prevSeq))
	}
	expectCursorAdvance := func(mock sqlmock.Sqlmock, ms, seq int64) {
		mock.ExpectExec(regexp.QuoteMeta(`UPDATE user_platform_quota_journal_cursor SET last_ms=$1,last_seq=$2 WHERE singleton`)).
			WithArgs(ms, seq).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	expectRow := func(mock sqlmock.Sqlmock, daily, weekly, monthly float64) {
		mock.ExpectQuery(regexp.QuoteMeta(`FROM user_platform_quotas WHERE id=ANY($1::bigint[])`) + `.*ORDER BY id FOR UPDATE`).
			WithArgs("{7}").WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "platform",
			"daily_usage_usd", "weekly_usage_usd", "monthly_usage_usd",
			"daily_window_start", "weekly_window_start", "monthly_window_start",
			"daily_reset_at", "weekly_reset_at", "monthly_reset_at"}).
			AddRow(rowID, userID, platform, daily, weekly, monthly, day, week, month, nil, nil, nil))
	}
	expectSnapshot := func(mock sqlmock.Sqlmock, daily, weekly, monthly float64) {
		mock.ExpectExec(`^UPDATE user_platform_quotas AS q SET`).
			WithArgs(sqlmock.AnyArg(), userID, platform, daily, weekly, monthly, day, week, month).
			WillReturnResult(sqlmock.NewResult(0, 1))
	}

	t.Run("corrupt_only_batch_leaves_row_untouched", func(t *testing.T) {
		repo, mock, closeDB := newRepo(t)
		defer closeDB()

		// A single corrupt entry: no row snapshot may be written, so the stored
		// usage cannot be zeroed. Only the cursor advances past the bad entry.
		mock.ExpectBegin()
		expectCursor(mock, 0, 0)
		expectCursorAdvance(mock, 10, 1)
		mock.ExpectCommit()

		corrupt := service.QuotaUsageEvent{ID: "10-1", MS: 10, Seq: 1, RowID: rowID, Cost: 0, At: time.Time{}, Invalid: true}
		require.NoError(t, repo.ApplyQuotaUsage(context.Background(), []service.QuotaUsageEvent{corrupt}))
		require.NoError(t, mock.ExpectationsWereMet(), "a corrupt-only batch must not issue a usage UPDATE")
	})

	t.Run("mixed_batch_applies_only_the_valid_event", func(t *testing.T) {
		repo, mock, closeDB := newRepo(t)
		defer closeDB()

		// The row already holds 2 in every window. A corrupt neighbour must be
		// ignored while the valid +0.5 is folded, so the snapshot is 2.5, never 0.
		mock.ExpectBegin()
		expectCursor(mock, 0, 0)
		expectRow(mock, 2, 2, 2)
		expectSnapshot(mock, 2.5, 2.5, 2.5)
		expectCursorAdvance(mock, 11, 1)
		mock.ExpectCommit()

		valid := service.QuotaUsageEvent{ID: "10-0", MS: 10, Seq: 0, RowID: rowID, Cost: 0.5, At: at}
		corrupt := service.QuotaUsageEvent{ID: "11-1", MS: 11, Seq: 1, RowID: rowID, Cost: 0, At: time.Time{}, Invalid: true}
		require.NoError(t, repo.ApplyQuotaUsage(context.Background(), []service.QuotaUsageEvent{valid, corrupt}))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
