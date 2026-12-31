package repository

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type noopSchedulerCacheStub struct {
	service.SchedulerCache
}

func TestAccountRepo_UpdateSessionWindowEnd_IgnoresZeroAndExpired(t *testing.T) {
	db, mock, matcher := newRecordingSQLMock(t)
	repo := newAccountRepositoryWithSQL(nil, db, nil)

	require.NoError(t, repo.UpdateSessionWindowEnd(context.Background(), 42, time.Time{}))
	require.NoError(t, repo.UpdateSessionWindowEnd(context.Background(), 42, time.Now().Add(-time.Minute)))
	require.NoError(t, repo.UpdateSessionWindowEnd(context.Background(), 42, time.Now().Add(-time.Nanosecond)))

	require.Empty(t, matcher.queries, "zero or expired session_window_end must not hit database")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAccountRepo_UpdateSessionWindowEnd_MonotonicUpdateEnqueuesOutboxAndSyncsCache(t *testing.T) {
	db, mock, matcher := newRecordingSQLMock(t)
	driver := entsql.OpenDB(dialect.Postgres, db)
	client := dbent.NewClient(dbent.Driver(driver))
	t.Cleanup(func() { _ = client.Close() })

	id := int64(42)
	end := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)

	mock.ExpectExec(`UPDATE accounts`).
		WithArgs(end, id).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO scheduler_outbox`).
		WithArgs(service.SchedulerOutboxEventAccountChanged, &id, nil, nil, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(1, 1))
	// syncSchedulerAccountSnapshot reads the updated account via r.GetByID.
	mock.ExpectQuery(`SELECT .* FROM "accounts"`).
		WillReturnError(sql.ErrNoRows)

	repo := newAccountRepositoryWithSQL(client, db, &noopSchedulerCacheStub{})
	require.NoError(t, repo.UpdateSessionWindowEnd(context.Background(), id, end))
	require.NoError(t, mock.ExpectationsWereMet())
	require.GreaterOrEqual(t, len(matcher.queries), 3)

	updateSQL := matcher.queries[0]
	require.Contains(t, updateSQL, "SET session_window_end = $1")
	require.Contains(t, updateSQL, "WHERE id = $2")
	require.Contains(t, updateSQL, "deleted_at IS NULL")
	require.Contains(t, updateSQL, "$1 > NOW()")
	require.Contains(t, updateSQL, "session_window_end IS NULL OR session_window_end < $1")
}

func TestAccountRepo_UpdateSessionWindowEnd_NoRowsAffectedSkipsOutboxAndCacheSync(t *testing.T) {
	db, mock, matcher := newRecordingSQLMock(t)
	id := int64(42)
	end := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)

	mock.ExpectExec(`UPDATE accounts`).
		WithArgs(end, id).
		WillReturnResult(sqlmock.NewResult(0, 0))

	repo := newAccountRepositoryWithSQL(nil, db, &noopSchedulerCacheStub{})
	require.NoError(t, repo.UpdateSessionWindowEnd(context.Background(), id, end))
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, matcher.queries, 1, "no-op conditional update must not enqueue outbox or sync cache")
}

func TestAccountRepo_StateClearsAndOverloadSyncSchedulerSnapshot(t *testing.T) {
	t.Run("SetOverloaded syncs scheduler cache", func(t *testing.T) {
		db, mock, _ := newRecordingSQLMock(t)
		driver := entsql.OpenDB(dialect.Postgres, db)
		client := dbent.NewClient(dbent.Driver(driver))
		t.Cleanup(func() { _ = client.Close() })

		id := int64(51)
		until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)

		mock.ExpectExec(`UPDATE "accounts" SET`).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`INSERT INTO scheduler_outbox`).
			WithArgs(service.SchedulerOutboxEventAccountChanged, &id, nil, nil, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectQuery(`SELECT .* FROM "accounts"`).
			WillReturnError(sql.ErrNoRows)

		repo := newAccountRepositoryWithSQL(client, db, &noopSchedulerCacheStub{})
		require.NoError(t, repo.SetOverloaded(context.Background(), id, until))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("ClearTempUnschedulable syncs scheduler cache", func(t *testing.T) {
		db, mock, _ := newRecordingSQLMock(t)
		driver := entsql.OpenDB(dialect.Postgres, db)
		client := dbent.NewClient(dbent.Driver(driver))
		t.Cleanup(func() { _ = client.Close() })

		id := int64(52)

		mock.ExpectExec(`UPDATE accounts`).
			WithArgs(id).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`INSERT INTO scheduler_outbox`).
			WithArgs(service.SchedulerOutboxEventAccountChanged, &id, nil, nil, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectQuery(`SELECT .* FROM "accounts"`).
			WillReturnError(sql.ErrNoRows)

		repo := newAccountRepositoryWithSQL(client, db, &noopSchedulerCacheStub{})
		require.NoError(t, repo.ClearTempUnschedulable(context.Background(), id))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("ClearModelRateLimits syncs scheduler cache", func(t *testing.T) {
		db, mock, _ := newRecordingSQLMock(t)
		driver := entsql.OpenDB(dialect.Postgres, db)
		client := dbent.NewClient(dbent.Driver(driver))
		t.Cleanup(func() { _ = client.Close() })

		id := int64(53)

		mock.ExpectExec(`UPDATE accounts SET extra =`).
			WithArgs(id, service.PlatformGrok, service.GrokModelQuotaClearGenerationExtraKey).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`INSERT INTO scheduler_outbox`).
			WithArgs(service.SchedulerOutboxEventAccountChanged, &id, nil, nil, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(1, 1))
		mock.ExpectQuery(`SELECT .* FROM "accounts"`).
			WillReturnError(sql.ErrNoRows)

		repo := newAccountRepositoryWithSQL(client, db, &noopSchedulerCacheStub{})
		require.NoError(t, repo.ClearModelRateLimits(context.Background(), id))
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
