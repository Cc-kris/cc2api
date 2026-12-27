package repository

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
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

func TestPromotionCreditGrantRepo_ClawbackPreservesSubCentPrecision(t *testing.T) {
	repo, mock := newPromotionCreditGrantRepoMock(t)
	mock.ExpectQuery(`WITH locked AS \(.*LEAST\(remaining_amount, \$2::numeric\).*FROM user_promotion_credit_balances.*FOR UPDATE`).
		WithArgs(int64(42), "20").
		WillReturnRows(sqlmock.NewRows([]string{"clawed_back"}).AddRow("0.0050000000"))

	clawed, err := repo.ClawbackPromotionCredit(context.Background(), 42, 20)
	require.NoError(t, err)
	require.Equal(t, 0.005, clawed, "sub-cent clawback must not be rounded to 0.01")

	// Simulating rollback re-grant must pass exact 0.005, not 0.01.
	mock.ExpectExec(`INSERT INTO user_promotion_credit_balances\(user_id, remaining_amount, updated_at\)`).
		WithArgs(int64(42), "0.005").
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.GrantPromotionCredit(context.Background(), 42, clawed))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestPromotionCreditGrantRepo_SQLiteClawbackAndRollbackPreservesSubCentPrecision(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	_, err = db.ExecContext(ctx, `
CREATE TABLE user_promotion_credit_balances (
	user_id INTEGER PRIMARY KEY,
	remaining_amount REAL NOT NULL DEFAULT 0,
	updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
)`)
	require.NoError(t, err)

	driver := entsql.OpenDB(dialect.SQLite, db)
	client := dbent.NewClient(dbent.Driver(driver))
	t.Cleanup(func() { _ = client.Close() })
	repo := &promotionCreditGrantRepository{client: client}

	require.NoError(t, repo.GrantPromotionCredit(ctx, 42, 0.005))

	clawed, err := repo.ClawbackPromotionCredit(ctx, 42, 20)
	require.NoError(t, err)
	require.Equal(t, 0.005, clawed)

	var afterClawback float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT remaining_amount FROM user_promotion_credit_balances WHERE user_id = ?`, 42).Scan(&afterClawback))
	require.Equal(t, 0.0, afterClawback)

	require.NoError(t, repo.GrantPromotionCredit(ctx, 42, clawed))
	var afterRollback float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT remaining_amount FROM user_promotion_credit_balances WHERE user_id = ?`, 42).Scan(&afterRollback))
	require.Equal(t, 0.005, afterRollback)
}
