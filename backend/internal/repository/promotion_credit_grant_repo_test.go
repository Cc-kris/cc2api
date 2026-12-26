package repository

import (
	"context"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/stretchr/testify/require"
)

func newPromotionCreditGrantRepoMock(t *testing.T) (*promotionCreditGrantRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	driver := entsql.OpenDB(dialect.Postgres, db)
	client := dbent.NewClient(dbent.Driver(driver))
	t.Cleanup(func() { _ = client.Close() })
	return &promotionCreditGrantRepository{client: client}, mock
}

func TestPromotionCreditGrantRepo_GrantUpsert(t *testing.T) {
	repo, mock := newPromotionCreditGrantRepoMock(t)
	mock.ExpectExec(`INSERT INTO user_promotion_credit_balances\(user_id, remaining_amount, updated_at\)`).
		WithArgs(int64(42), "20.5").
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, repo.GrantPromotionCredit(context.Background(), 42, 20.5))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestPromotionCreditGrantRepo_ClawbackMinRemaining(t *testing.T) {
	repo, mock := newPromotionCreditGrantRepoMock(t)
	mock.ExpectQuery(`WITH locked AS \(.*LEAST\(remaining_amount, \$2::numeric\).*FROM user_promotion_credit_balances.*FOR UPDATE`).
		WithArgs(int64(42), "20").
		WillReturnRows(sqlmock.NewRows([]string{"clawed_back"}).AddRow("12.50"))

	clawed, err := repo.ClawbackPromotionCredit(context.Background(), 42, 20)
	require.NoError(t, err)
	require.InDelta(t, 12.5, clawed, 1e-8)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestPromotionCreditGrantRepo_ClawbackNoRowReturnsZero(t *testing.T) {
	repo, mock := newPromotionCreditGrantRepoMock(t)
	mock.ExpectQuery(`WITH locked AS`).
		WithArgs(int64(42), "20").
		WillReturnRows(sqlmock.NewRows([]string{"clawed_back"}))

	clawed, err := repo.ClawbackPromotionCredit(context.Background(), 42, 20)
	require.NoError(t, err)
	require.Zero(t, clawed)
	require.NoError(t, mock.ExpectationsWereMet())
}
