package repository

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func newTestPgDumper(t *testing.T, commandContext func(context.Context, string, ...string) *exec.Cmd) (*PgDumper, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return &PgDumper{
		cfg: &config.DatabaseConfig{
			Host:     "db.example.test",
			Port:     5432,
			User:     "sub2api",
			Password: "secret",
			DBName:   "sub2api",
			SSLMode:  "require",
		},
		db:             db,
		commandContext: commandContext,
	}, mock
}

func expectBackupMigrationLock(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
		WithArgs(migrationsAdvisoryLockID).
		WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
}

func expectBackupMigrationUnlock(mock sqlmock.Sqlmock) {
	mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
		WithArgs(migrationsAdvisoryLockID).
		WillReturnResult(sqlmock.NewResult(0, 1))
}

func TestPgDumperAdvisoryLock_DumpHoldsLockThroughReaderClose(t *testing.T) {
	var mock sqlmock.Sqlmock
	commandCreated := false
	dumper, createdMock := newTestPgDumper(t, func(ctx context.Context, name string, args ...string) *exec.Cmd {
		commandCreated = true
		require.Equal(t, "pg_dump", name)
		require.Contains(t, args, "--clean")
		require.NoError(t, mock.ExpectationsWereMet(), "migration lock must be acquired before pg_dump starts")
		return exec.CommandContext(ctx, "sh", "-c", "printf backup-data")
	})
	mock = createdMock
	expectBackupMigrationLock(mock)

	reader, err := dumper.Dump(context.Background())
	require.NoError(t, err)
	require.True(t, commandCreated)

	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Equal(t, "backup-data", string(data))

	expectBackupMigrationUnlock(mock)
	require.Error(t, mock.ExpectationsWereMet(), "migration lock must remain held until reader closes")
	require.NoError(t, reader.Close())
	require.NoError(t, mock.ExpectationsWereMet())
	require.NoError(t, reader.Close(), "reader close must be idempotent")
}

func TestPgDumperAdvisoryLock_DumpReleasesLockOnFailures(t *testing.T) {
	t.Run("stdout pipe setup failure", func(t *testing.T) {
		dumper, mock := newTestPgDumper(t, func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, "sh", "-c", "true")
			cmd.Stdout = io.Discard
			return cmd
		})
		expectBackupMigrationLock(mock)
		expectBackupMigrationUnlock(mock)

		reader, err := dumper.Dump(context.Background())
		require.Nil(t, reader)
		require.ErrorContains(t, err, "create stdout pipe")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("process start failure", func(t *testing.T) {
		dumper, mock := newTestPgDumper(t, func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			return exec.CommandContext(ctx, "/path/that/does/not/exist/pg_dump")
		})
		expectBackupMigrationLock(mock)
		expectBackupMigrationUnlock(mock)

		reader, err := dumper.Dump(context.Background())
		require.Nil(t, reader)
		require.ErrorContains(t, err, "start pg_dump")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("process exit failure", func(t *testing.T) {
		dumper, mock := newTestPgDumper(t, func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			return exec.CommandContext(ctx, "sh", "-c", "printf partial-backup; exit 7")
		})
		expectBackupMigrationLock(mock)

		reader, err := dumper.Dump(context.Background())
		require.NoError(t, err)
		data, err := io.ReadAll(reader)
		require.NoError(t, err)
		require.Equal(t, "partial-backup", string(data))

		expectBackupMigrationUnlock(mock)
		require.ErrorContains(t, reader.Close(), "pg_dump exited with error")
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("unlock failure reported", func(t *testing.T) {
		dumper, mock := newTestPgDumper(t, func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			return exec.CommandContext(ctx, "sh", "-c", "printf backup-data")
		})
		expectBackupMigrationLock(mock)

		reader, err := dumper.Dump(context.Background())
		require.NoError(t, err)
		_, err = io.ReadAll(reader)
		require.NoError(t, err)

		mock.ExpectExec(regexp.QuoteMeta("SELECT pg_advisory_unlock($1)")).
			WithArgs(migrationsAdvisoryLockID).
			WillReturnError(errors.New("unlock unavailable"))
		require.ErrorContains(t, reader.Close(), "release backup migration lock")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestPgDumperAdvisoryLock_RestoreAcquiresAndReleasesLock(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		var mock sqlmock.Sqlmock
		commandCreated := false
		dumper, createdMock := newTestPgDumper(t, func(ctx context.Context, name string, args ...string) *exec.Cmd {
			commandCreated = true
			require.Equal(t, "psql", name)
			require.Contains(t, args, "--single-transaction")
			require.NoError(t, mock.ExpectationsWereMet(), "migration lock must be acquired before psql runs")
			expectBackupMigrationUnlock(mock)
			return exec.CommandContext(ctx, "sh", "-c", "cat >/dev/null")
		})
		mock = createdMock
		expectBackupMigrationLock(mock)

		err := dumper.Restore(context.Background(), strings.NewReader("SELECT 1;"))
		require.NoError(t, err)
		require.True(t, commandCreated)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("psql failure still releases lock", func(t *testing.T) {
		var mock sqlmock.Sqlmock
		dumper, createdMock := newTestPgDumper(t, func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			expectBackupMigrationUnlock(mock)
			return exec.CommandContext(ctx, "sh", "-c", "echo restore boom >&2; exit 2")
		})
		mock = createdMock
		expectBackupMigrationLock(mock)

		err := dumper.Restore(context.Background(), strings.NewReader("INVALID SQL"))
		require.ErrorContains(t, err, "restore boom")
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestPgDumperAdvisoryLock_TimeoutReturnsConflict(t *testing.T) {
	t.Run("Dump timeout returns 409 conflict", func(t *testing.T) {
		commandCreated := false
		dumper, mock := newTestPgDumper(t, func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			commandCreated = true
			return exec.CommandContext(ctx, "sh", "-c", "true")
		})
		for range 20 {
			mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
				WithArgs(migrationsAdvisoryLockID).
				WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))
		}

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		reader, err := dumper.Dump(ctx)
		require.Nil(t, reader)
		require.False(t, commandCreated)
		var appErr *infraerrors.ApplicationError
		require.ErrorAs(t, err, &appErr)
		require.Equal(t, 409, int(appErr.Code))
		require.Equal(t, "BACKUP_MIGRATION_LOCK_CONFLICT", appErr.Reason)
	})

	t.Run("Restore timeout returns 409 conflict", func(t *testing.T) {
		commandCreated := false
		dumper, mock := newTestPgDumper(t, func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
			commandCreated = true
			return exec.CommandContext(ctx, "sh", "-c", "true")
		})
		for range 20 {
			mock.ExpectQuery(regexp.QuoteMeta("SELECT pg_try_advisory_lock($1)")).
				WithArgs(migrationsAdvisoryLockID).
				WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))
		}

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		err := dumper.Restore(ctx, strings.NewReader("SELECT 1;"))
		require.False(t, commandCreated)
		var appErr *infraerrors.ApplicationError
		require.ErrorAs(t, err, &appErr)
		require.Equal(t, 409, int(appErr.Code))
		require.Equal(t, "BACKUP_MIGRATION_LOCK_CONFLICT", appErr.Reason)
	})
}

func TestPgDumperAdvisoryLock_RejectsNilDatabase(t *testing.T) {
	dumper := &PgDumper{cfg: &config.DatabaseConfig{}}
	reader, err := dumper.Dump(context.Background())
	require.Nil(t, reader)
	require.ErrorContains(t, err, "nil sql db")

	err = dumper.Restore(context.Background(), strings.NewReader("SELECT 1;"))
	require.ErrorContains(t, err, "nil sql db")
}
