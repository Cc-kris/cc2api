//go:build unit

package repository

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
)

func TestLockLiveGroupsDialectQueries(t *testing.T) {
	t.Run("postgres keeps share lock", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Close()) }()
		mock.ExpectQuery(`SELECT id FROM groups.*FOR SHARE`).WithArgs(sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(10))
		require.NoError(t, lockLiveGroups(context.Background(), db, []int64{10}, dialect.Postgres))
		require.NoError(t, mock.ExpectationsWereMet())
		mock.ExpectClose()
	})

	t.Run("sqlite validates without claiming a lock", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Close()) }()
		mock.ExpectQuery(`SELECT id FROM groups WHERE deleted_at IS NULL AND id IN \(\?\) ORDER BY id`).WithArgs(int64(10)).WillReturnRows(sqlmock.NewRows([]string{"id"}))
		require.ErrorIs(t, lockLiveGroups(context.Background(), db, []int64{10}, dialect.SQLite), service.ErrGroupNotFound)
		require.NoError(t, mock.ExpectationsWereMet())
		mock.ExpectClose()
	})
}
