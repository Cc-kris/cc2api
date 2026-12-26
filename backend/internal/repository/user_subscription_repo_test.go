//go:build unit

package repository

import (
	"context"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUserSubscriptionRepo_ActivateWindowsUsesCoalesceAndGuards(t *testing.T) {
	dailyStart := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	periodicStart := time.Date(2026, 8, 1, 14, 0, 0, 0, time.UTC)

	t.Run("partial_null_or_fresh_updates_via_coalesce", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectExec(`(?s)UPDATE user_subscriptions.*COALESCE\(daily_window_start, \$1\).*COALESCE\(weekly_window_start, \$2\).*COALESCE\(monthly_window_start, \$2\).*status = 'active'.*expires_at > \$2.*daily_window_start IS NULL\s+OR weekly_window_start IS NULL\s+OR monthly_window_start IS NULL`).
			WithArgs(dailyStart, periodicStart, int64(42)).
			WillReturnResult(sqlmock.NewResult(0, 1))

		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := NewUserSubscriptionRepository(client)

		require.NoError(t, repo.ActivateWindows(context.Background(), 42, dailyStart, periodicStart))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("zero_rows_affected_existing_row_is_noop", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectExec(`(?s)UPDATE user_subscriptions.*COALESCE\(daily_window_start, \$1\)`).
			WithArgs(dailyStart, periodicStart, int64(42)).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT "user_subscriptions"\."id" FROM "user_subscriptions" WHERE .* LIMIT 1`).
			WithArgs(int64(42)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(42)))

		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := NewUserSubscriptionRepository(client)

		require.NoError(t, repo.ActivateWindows(context.Background(), 42, dailyStart, periodicStart))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("zero_rows_affected_missing_row_returns_not_found", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectExec(`(?s)UPDATE user_subscriptions.*COALESCE\(daily_window_start, \$1\)`).
			WithArgs(dailyStart, periodicStart, int64(999)).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT "user_subscriptions"\."id" FROM "user_subscriptions" WHERE .* LIMIT 1`).
			WithArgs(int64(999)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))

		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := NewUserSubscriptionRepository(client)

		err = repo.ActivateWindows(context.Background(), 999, dailyStart, periodicStart)
		require.ErrorIs(t, err, service.ErrSubscriptionNotFound)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestUserSubscriptionRepo_RestoreRequiresDeletedAtNotNull(t *testing.T) {
	t.Run("zero_rows_existing_row_returns_not_revoked", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectExec(`(?s)UPDATE "user_subscriptions".*"deleted_at" IS NOT NULL`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT "user_subscriptions"\."id" FROM "user_subscriptions" WHERE .* LIMIT 1`).
			WithArgs(int64(55)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(55)))

		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := NewUserSubscriptionRepository(client)

		_, err = repo.Restore(context.Background(), 55, service.SubscriptionStatusActive)
		require.ErrorIs(t, err, service.ErrSubscriptionNotRevoked)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("zero_rows_missing_row_returns_not_found", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectExec(`(?s)UPDATE "user_subscriptions".*"deleted_at" IS NOT NULL`).
			WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT "user_subscriptions"\."id" FROM "user_subscriptions" WHERE .* LIMIT 1`).
			WithArgs(int64(56)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))

		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := NewUserSubscriptionRepository(client)

		_, err = repo.Restore(context.Background(), 56, service.SubscriptionStatusActive)
		require.ErrorIs(t, err, service.ErrSubscriptionNotFound)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
