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

// 账号已删除（或不存在）时，UPDATE accounts 命中 0 行。配额计数应被跳过，
// 余额、订阅和幂等记录仍须正常结算。
func TestUsageBillingEffects_MissingAccountSkipsQuotaButSettlesOtherEffects(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	subscriptionID := int64(11)
	cmd := &service.UsageBillingCommand{
		RequestID:        "req-missing-account",
		UserID:           7,
		AccountID:        99,
		AccountType:      service.AccountTypeServiceAccount,
		BalanceCost:      2.5,
		SubscriptionID:   &subscriptionID,
		SubscriptionCost: 1.25,
		AccountQuotaCost: 3.0,
	}
	cmd.Normalize()
	mock.ExpectBegin()
	mock.ExpectQuery("INSERT INTO usage_billing_dedup").
		WithArgs(cmd.RequestID, cmd.APIKeyID, cmd.RequestFingerprint).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectQuery("SELECT request_fingerprint FROM usage_billing_dedup_archive").
		WithArgs(cmd.RequestID, cmd.APIKeyID).
		WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
	mock.ExpectExec("UPDATE user_subscriptions").
		WithArgs(1.25, subscriptionID).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT remaining_amount::text FROM user_promotion_credit_balances").
		WithArgs(cmd.UserID).
		WillReturnRows(sqlmock.NewRows([]string{"remaining_amount"}))
	mock.ExpectQuery("UPDATE users").
		WithArgs(cmd.BalanceCost, cmd.UserID).
		WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(97.5))
	mock.ExpectQuery("UPDATE accounts SET extra").
		WithArgs(cmd.AccountQuotaCost, cmd.AccountID).
		WillReturnRows(sqlmock.NewRows([]string{"a", "b", "c", "d", "e", "f", "g"}))
	mock.ExpectExec("UPDATE usage_billing_dedup").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	r := &usageBillingRepository{db: db}
	result, err := r.Apply(context.Background(), cmd)
	require.NoError(t, err)
	require.True(t, result.Applied)
	require.Nil(t, result.QuotaState, "a skipped quota increment must not report a state")
	require.NotNil(t, result.NewBalance)
	require.InDelta(t, 97.5, *result.NewBalance, 1e-9)
	require.NoError(t, mock.ExpectationsWereMet())
}

// 对照：账号存在时仍累加配额并返回递增后的状态。
func TestUsageBillingEffects_ExistingServiceAccountAccumulatesQuota(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectBegin()
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)

	cmd := &service.UsageBillingCommand{
		RequestID:        "req-existing-account",
		UserID:           7,
		AccountID:        5,
		AccountType:      service.AccountTypeServiceAccount,
		AccountQuotaCost: 3.0,
	}
	result := &service.UsageBillingApplyResult{Applied: true}

	mock.ExpectQuery("UPDATE accounts SET extra").
		WillReturnRows(sqlmock.NewRows([]string{
			"total_used", "total_limit", "daily_used", "daily_limit",
			"weekly_used", "weekly_limit", "upstream_prepaid",
		}).AddRow(13.0, 100.0, 3.0, 10.0, 3.0, 0.0, 0.0))
	mock.ExpectExec("UPDATE usage_billing_dedup").
		WillReturnResult(sqlmock.NewResult(0, 1))

	r := &usageBillingRepository{}
	require.NoError(t, r.applyUsageBillingEffects(context.Background(), tx, cmd, result))
	require.NotNil(t, result.QuotaState)
	require.InDelta(t, 13.0, result.QuotaState.TotalUsed, 1e-9)
	require.InDelta(t, 3.0, result.QuotaState.DailyUsed, 1e-9)
	require.NoError(t, mock.ExpectationsWereMet())
}

// 重试：同一 request_id 已在 usage_billing_dedup 中且指纹一致，Apply 不再结算任何效果。
func TestUsageBillingApply_RetryAfterMissingAccountAppliesNothingTwice(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	cmd := &service.UsageBillingCommand{
		RequestID:        "req-retry",
		UserID:           7,
		AccountID:        99,
		AccountType:      service.AccountTypeServiceAccount,
		AccountQuotaCost: 3.0,
		BalanceCost:      2.5,
	}
	cmd.Normalize()

	mock.ExpectBegin()
	mock.ExpectQuery("INSERT INTO usage_billing_dedup").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectQuery("SELECT request_fingerprint").
		WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}).AddRow(cmd.RequestFingerprint))
	mock.ExpectRollback()

	r := &usageBillingRepository{db: db}
	result, err := r.Apply(context.Background(), cmd)
	require.NoError(t, err)
	require.False(t, result.Applied)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUsageBillingRepository_HasApplied(t *testing.T) {
	t.Run("returns true when found in active or archive dedup table", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mock.ExpectQuery("SELECT EXISTS").
			WithArgs("gcache:create:abc", int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

		r := &usageBillingRepository{db: db}
		applied, err := r.HasApplied(context.Background(), " gcache:create:abc ", 7)
		require.NoError(t, err)
		require.True(t, applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("returns false when absent from both tables", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mock.ExpectQuery("SELECT EXISTS").
			WithArgs("gcache:create:missing", int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

		r := &usageBillingRepository{db: db}
		applied, err := r.HasApplied(context.Background(), "gcache:create:missing", 7)
		require.NoError(t, err)
		require.False(t, applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("rejects empty request_id", func(t *testing.T) {
		r := &usageBillingRepository{}
		applied, err := r.HasApplied(context.Background(), "   ", 7)
		require.ErrorIs(t, err, service.ErrUsageBillingRequestIDRequired)
		require.False(t, applied)
	})
}

// P1-R5-01 & P1-R5-03: 验证事务级 pg_advisory_xact_lock 互斥、持锁后同事务 SkipIfAppliedRequestID 查重，
// 以及 TxHook 成功同事务提交、失败整笔回滚的 ACID 语义。
func TestUsageBillingRepository_MutexSkipAndTxHook(t *testing.T) {
	t.Run("mutex lock and SkipIfAppliedRequestID skips billing when prerequisite already applied", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		cmd := &service.UsageBillingCommand{
			RequestID:              "gcache:create-input:pub1",
			APIKeyID:               7,
			UserID:                 3,
			AccountID:              900,
			BalanceCost:            1.25,
			MutexKey:               "gcache:create:pub1",
			SkipIfAppliedRequestID: "gcache:create:pub1",
		}
		mock.ExpectBegin()
		mock.ExpectExec("SELECT pg_advisory_xact_lock").
			WithArgs("gcache:create:pub1").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery("SELECT EXISTS").
			WithArgs("gcache:create:pub1", int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectCommit()

		r := &usageBillingRepository{db: db}
		res, err := r.Apply(context.Background(), cmd)
		require.NoError(t, err)
		require.False(t, res.Applied)
		require.True(t, res.Duplicate)
		require.True(t, res.SkippedByPrerequisite)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("mutex lock and SkipIfAppliedRequestID proceeds when prerequisite not applied", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		cmd := &service.UsageBillingCommand{
			RequestID:              "gcache:create-input:pub2",
			APIKeyID:               7,
			UserID:                 3,
			AccountID:              900,
			BalanceCost:            1.25,
			MutexKey:               "gcache:create:pub2",
			SkipIfAppliedRequestID: "gcache:create:pub2",
		}
		cmd.Normalize()
		mock.ExpectBegin()
		mock.ExpectExec("SELECT pg_advisory_xact_lock").
			WithArgs("gcache:create:pub2").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery("SELECT EXISTS").
			WithArgs("gcache:create:pub2", int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
		mock.ExpectQuery("INSERT INTO usage_billing_dedup").
			WithArgs(cmd.RequestID, cmd.APIKeyID, cmd.RequestFingerprint).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		mock.ExpectQuery("SELECT request_fingerprint FROM usage_billing_dedup_archive").
			WithArgs(cmd.RequestID, cmd.APIKeyID).
			WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
		mock.ExpectQuery("SELECT remaining_amount::text FROM user_promotion_credit_balances").
			WithArgs(cmd.UserID).
			WillReturnRows(sqlmock.NewRows([]string{"remaining_amount"}))
		mock.ExpectQuery("UPDATE users").
			WithArgs(cmd.BalanceCost, cmd.UserID).
			WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(98.75))
		mock.ExpectExec("UPDATE usage_billing_dedup").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		r := &usageBillingRepository{db: db}
		res, err := r.Apply(context.Background(), cmd)
		require.NoError(t, err)
		require.True(t, res.Applied)
		require.False(t, res.SkippedByPrerequisite)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("TxHook failure rolls back entire billing transaction atomically", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		hookCalled := false
		hookErr := errors.New("cache binding insert failed")
		cmd := &service.UsageBillingCommand{
			RequestID:   "gcache:create:pub3",
			APIKeyID:    7,
			UserID:      3,
			AccountID:   900,
			BalanceCost: 109.25,
			MutexKey:    "gcache:create:pub3",
			TxHook: func(_ context.Context, tx *sql.Tx) error {
				hookCalled = true
				require.NotNil(t, tx)
				return hookErr
			},
		}
		cmd.Normalize()
		mock.ExpectBegin()
		mock.ExpectExec("SELECT pg_advisory_xact_lock").
			WithArgs("gcache:create:pub3").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery("INSERT INTO usage_billing_dedup").
			WithArgs(cmd.RequestID, cmd.APIKeyID, cmd.RequestFingerprint).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		mock.ExpectQuery("SELECT request_fingerprint FROM usage_billing_dedup_archive").
			WithArgs(cmd.RequestID, cmd.APIKeyID).
			WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
		mock.ExpectQuery("SELECT remaining_amount::text FROM user_promotion_credit_balances").
			WithArgs(cmd.UserID).
			WillReturnRows(sqlmock.NewRows([]string{"remaining_amount"}))
		mock.ExpectQuery("UPDATE users").
			WithArgs(cmd.BalanceCost, cmd.UserID).
			WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(390.75))
		mock.ExpectExec("UPDATE usage_billing_dedup").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectRollback()

		r := &usageBillingRepository{db: db}
		res, err := r.Apply(context.Background(), cmd)
		require.ErrorIs(t, err, hookErr)
		require.Nil(t, res)
		require.True(t, hookCalled)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// 账号不存在时，incrementUsageBillingAccountQuota 必须返回 ErrAccountNotFound，
// 由调用方决定跳过，而不是把它当成事务失败。
func TestIncrementUsageBillingAccountQuota_MissingAccountReturnsNotFound(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectBegin()
	tx, err := db.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	mock.ExpectQuery("UPDATE accounts SET extra").
		WillReturnRows(sqlmock.NewRows([]string{"a"}))

	state, err := incrementUsageBillingAccountQuota(context.Background(), tx, 99, 3.0)
	require.ErrorIs(t, err, service.ErrAccountNotFound)
	require.Nil(t, state)
	require.NoError(t, mock.ExpectationsWereMet())
}
