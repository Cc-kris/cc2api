package repository

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"
	"testing/fstest"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestAcquireMigrationAdvisoryLock_RejectsNilDB(t *testing.T) {
	release, err := AcquireMigrationAdvisoryLock(context.Background(), nil)
	require.Nil(t, release)
	require.Error(t, err)
	require.Contains(t, err.Error(), "nil sql db")
}

func TestAcquireMigrationAdvisoryLock_AcquiresAndIdempotentlyReleases(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(migrationsAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))

	release, err := AcquireMigrationAdvisoryLock(context.Background(), db)
	require.NoError(t, err)
	require.NotNil(t, release)
	require.NoError(t, mock.ExpectationsWereMet())

	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(migrationsAdvisoryLockID).
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, release())
	require.NoError(t, mock.ExpectationsWereMet())

	// Second release call must be a no-op (no duplicate pg_advisory_unlock).
	require.NoError(t, release())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAcquireMigrationAdvisoryLock_RetriesUntilAcquired(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(migrationsAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(migrationsAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(migrationsAdvisoryLockID).
		WillReturnResult(sqlmock.NewResult(0, 1))

	ctx, cancel := context.WithTimeout(context.Background(), migrationsLockRetryInterval*4)
	defer cancel()

	release, err := AcquireMigrationAdvisoryLock(ctx, db)
	require.NoError(t, err)
	require.NotNil(t, release)
	require.NoError(t, release())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAcquireMigrationAdvisoryLock_ContextTimeoutDiscardsConnection(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(migrationsAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	release, err := AcquireMigrationAdvisoryLock(ctx, db)
	require.Nil(t, release)
	require.Error(t, err)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Contains(t, err.Error(), "acquire migrations lock")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAcquireMigrationAdvisoryLock_QueryErrorDiscardsConnection(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(migrationsAdvisoryLockID).
		WillReturnError(errors.New("db unavailable"))

	release, err := AcquireMigrationAdvisoryLock(context.Background(), db)
	require.Nil(t, release)
	require.Error(t, err)
	require.Contains(t, err.Error(), "acquire migrations lock")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAcquireMigrationAdvisoryLock_UnlockErrorDiscardsConnectionAndCachesError(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(migrationsAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))

	release, err := AcquireMigrationAdvisoryLock(context.Background(), db)
	require.NoError(t, err)
	require.NotNil(t, release)

	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(migrationsAdvisoryLockID).
		WillReturnError(errors.New("unlock failed"))

	err = release()
	require.Error(t, err)
	require.Contains(t, err.Error(), "release migrations lock")
	require.NoError(t, mock.ExpectationsWereMet())

	// Repeated release returns the cached error without issuing another SQL exec.
	err2 := release()
	require.Equal(t, err, err2)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestV10T01Invalid347And351IndexesAreDroppedBeforeRetry(t *testing.T) {
	cases := []struct {
		name      string
		migration string
		indexName string
		sqlBody   string
	}{
		{
			name:      "347_ops_error_logs_user_time",
			migration: "347_ops_error_logs_user_time_idx_notx.sql",
			indexName: "idx_ops_error_logs_user_time",
			sqlBody: `
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_ops_error_logs_user_time
    ON ops_error_logs (user_id, created_at DESC)
    WHERE user_id IS NOT NULL;
`,
		},
		{
			name:      "351_usage_logs_api_key_latest_ip",
			migration: "351_usage_logs_api_key_latest_ip_notx.sql",
			indexName: "idx_usage_logs_api_key_latest_ip",
			sqlBody: `
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_usage_logs_api_key_latest_ip
    ON usage_logs (api_key_id, created_at DESC, id DESC)
    INCLUDE (ip_address)
    WHERE ip_address IS NOT NULL AND ip_address <> '';
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()

			prepareMigrationsBootstrapExpectations(mock)
			mock.ExpectQuery("SELECT checksum FROM schema_migrations WHERE filename = \\$1").
				WithArgs(tc.migration).
				WillReturnError(sql.ErrNoRows)
			mock.ExpectQuery(regexp.QuoteMeta("SELECT EXISTS (")).
				WithArgs(tc.indexName).
				WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
			mock.ExpectExec(regexp.QuoteMeta("DROP INDEX CONCURRENTLY IF EXISTS " + tc.indexName)).
				WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec(regexp.QuoteMeta("CREATE INDEX CONCURRENTLY IF NOT EXISTS " + tc.indexName)).
				WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec("INSERT INTO schema_migrations \\(filename, checksum\\) VALUES \\(\\$1, \\$2\\)").
				WithArgs(tc.migration, sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
				WithArgs(migrationsAdvisoryLockID).
				WillReturnResult(sqlmock.NewResult(0, 1))

			fsys := fstest.MapFS{
				tc.migration: &fstest.MapFile{Data: []byte(tc.sqlBody)},
			}

			err = applyMigrationsFS(context.Background(), db, fsys)
			require.NoError(t, err)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
