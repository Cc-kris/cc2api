package repository

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// recordingQueryMatcher keeps every executed statement so a test can assert
// exactly which SQL the repository emitted, including negative assertions.
type recordingQueryMatcher struct {
	queries []string
}

func (m *recordingQueryMatcher) Match(expectedSQL, actualSQL string) error {
	m.queries = append(m.queries, actualSQL)
	return sqlmock.QueryMatcherRegexp.Match(expectedSQL, actualSQL)
}

func newRecordingSQLMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock, *recordingQueryMatcher) {
	t.Helper()
	matcher := &recordingQueryMatcher{}
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(matcher))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db, mock, matcher
}

// TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_ResetsQuotaAndCooldownOnly
// locks the explicit admin reset contract: one statement clears every quota
// dimension and the account-level rate-limit cooldown, leaves overload and
// temp-unschedulable state untouched, then refreshes scheduler state.
func TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_ResetsQuotaAndCooldownOnly(t *testing.T) {
	db, mock, matcher := newRecordingSQLMock(t)
	id := int64(42)

	mock.ExpectExec(`UPDATE accounts`).
		WithArgs(id).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO scheduler_outbox`).
		WithArgs(service.SchedulerOutboxEventAccountChanged, &id, nil, nil, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))

	repo := newAccountRepositoryWithSQL(nil, db, nil)
	require.NoError(t, repo.ResetQuotaUsedAndClearRateLimitCooldown(context.Background(), id))
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, matcher.queries, 2)

	update := matcher.queries[0]
	for _, want := range []string{
		`"quota_used": 0`,
		`"quota_daily_used": 0`,
		`"quota_weekly_used": 0`,
		`- 'quota_daily_start'`,
		`- 'quota_weekly_start'`,
		`- 'quota_daily_reset_at'`,
		`- 'quota_weekly_reset_at'`,
		`rate_limited_at = NULL`,
		`rate_limit_reset_at = NULL`,
		`WHERE id = $1 AND deleted_at IS NULL`,
	} {
		require.Contains(t, update, want)
	}
	for _, forbidden := range []string{"overload_until", "temp_unschedulable"} {
		require.NotContains(t, update, forbidden,
			"an explicit quota reset must preserve unrelated scheduler blocks")
	}
	require.Contains(t, matcher.queries[1], "scheduler_outbox")
}

// TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_NoRowsReturnsNotFoundWithoutOutbox
// proves a missing/deleted account produces no phantom scheduler outbox event.
func TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_NoRowsReturnsNotFoundWithoutOutbox(t *testing.T) {
	db, mock, matcher := newRecordingSQLMock(t)

	mock.ExpectExec(`UPDATE accounts`).
		WithArgs(int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 0))

	repo := newAccountRepositoryWithSQL(nil, db, nil)
	err := repo.ResetQuotaUsedAndClearRateLimitCooldown(context.Background(), 42)

	require.ErrorIs(t, err, service.ErrAccountNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, matcher.queries, 1,
		"a missing account must not emit a scheduler outbox event")
}

func TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_UpdateFailureSkipsOutbox(t *testing.T) {
	db, mock, matcher := newRecordingSQLMock(t)
	updateErr := errors.New("update accounts failed")

	mock.ExpectExec(`UPDATE accounts`).
		WithArgs(int64(42)).
		WillReturnError(updateErr)

	repo := newAccountRepositoryWithSQL(nil, db, nil)
	err := repo.ResetQuotaUsedAndClearRateLimitCooldown(context.Background(), 42)

	require.ErrorIs(t, err, updateErr)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, matcher.queries, 1)
}

func TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_RowsAffectedFailureSkipsOutbox(t *testing.T) {
	db, mock, matcher := newRecordingSQLMock(t)
	rowsErr := errors.New("rows affected unavailable")

	mock.ExpectExec(`UPDATE accounts`).
		WithArgs(int64(42)).
		WillReturnResult(sqlmock.NewErrorResult(rowsErr))

	repo := newAccountRepositoryWithSQL(nil, db, nil)
	err := repo.ResetQuotaUsedAndClearRateLimitCooldown(context.Background(), 42)

	require.ErrorIs(t, err, rowsErr)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, matcher.queries, 1)
}

// TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_OutboxFailureIsBestEffort
// preserves the existing scheduler semantics: the durable outbox and the cache
// refresh are best-effort, the quota reset itself is already committed.
func TestAccountRepository_ResetQuotaUsedAndClearRateLimitCooldown_OutboxFailureIsBestEffort(t *testing.T) {
	db, mock, matcher := newRecordingSQLMock(t)
	id := int64(42)

	mock.ExpectExec(`UPDATE accounts`).
		WithArgs(id).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO scheduler_outbox`).
		WillReturnError(errors.New("scheduler_outbox unavailable"))

	repo := newAccountRepositoryWithSQL(nil, db, nil)
	require.NoError(t, repo.ResetQuotaUsedAndClearRateLimitCooldown(context.Background(), id))
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, matcher.queries, 2)
}
