package repository

import (
	"context"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestBatchSetLimits_UserRepoSQL(t *testing.T) {
	t.Run("updates both concurrency and rpm_limit including zero", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		repo := &userRepository{sql: db}
		concurrency := 3
		rpmLimit := 0
		ids := []int64{1, 2, 3, 4, 5}

		mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET concurrency = $1, rpm_limit = $2, updated_at = NOW() WHERE id = ANY($3) AND deleted_at IS NULL")).
			WithArgs(3, 0, pq.Array(ids)).
			WillReturnResult(sqlmock.NewResult(0, 5))

		affected, err := repo.BatchUpdateLimits(context.Background(), ids, &concurrency, &rpmLimit)
		require.NoError(t, err)
		require.Equal(t, 5, affected)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("updates only concurrency when rpm_limit is nil", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		repo := &userRepository{sql: db}
		concurrency := 9
		ids := []int64{7}

		mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET concurrency = $1, updated_at = NOW() WHERE id = ANY($2) AND deleted_at IS NULL")).
			WithArgs(9, pq.Array(ids)).
			WillReturnResult(sqlmock.NewResult(0, 1))

		affected, err := repo.BatchUpdateLimits(context.Background(), ids, &concurrency, nil)
		require.NoError(t, err)
		require.Equal(t, 1, affected)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("updates only rpm_limit when concurrency is nil", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		repo := &userRepository{sql: db}
		rpmLimit := 45
		ids := []int64{8, 9}

		mock.ExpectExec(regexp.QuoteMeta("UPDATE users SET rpm_limit = $1, updated_at = NOW() WHERE id = ANY($2) AND deleted_at IS NULL")).
			WithArgs(45, pq.Array(ids)).
			WillReturnResult(sqlmock.NewResult(0, 2))

		affected, err := repo.BatchUpdateLimits(context.Background(), ids, nil, &rpmLimit)
		require.NoError(t, err)
		require.Equal(t, 2, affected)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
