package repository

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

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

// P1: 验证升级前以 VARCHAR(255) 65..255-rune 原始 request_id 落账的记录在重试/HasApplied/SkipIfAppliedRequestID
// 路径下均能被兼容识别，不重复扣费；而新落库写入仍统一使用 64-rune 规范键。
func TestUsageBillingRepository_LegacyDedupLookup(t *testing.T) {
	t.Parallel()

	raw80 := "client:" + strings.Repeat("legacy-dedup-id-", 4) + "012345678" // 80 runes
	require.Equal(t, 80, utf8.RuneCountInString(raw80))
	norm64, legacy80 := service.NormalizeUsageBillingRequestID(raw80)
	require.Equal(t, service.MaxUsageLogRequestIDRunes, utf8.RuneCountInString(norm64))
	require.Equal(t, raw80, legacy80)

	const legacyLookupSQLPattern = `(?s)FROM usage_billing_dedup\s+WHERE \(request_id = \$1 OR request_id = \$3\) AND api_key_id = \$2.*UNION ALL.*FROM usage_billing_dedup_archive\s+WHERE \(request_id = \$1 OR request_id = \$3\) AND api_key_id = \$2`
	const legacyLookupExactSQLPattern = `(?s)^\s*SELECT request_fingerprint\s+FROM usage_billing_dedup\s+WHERE \(request_id = \$1 OR request_id = \$3\) AND api_key_id = \$2\s+UNION ALL\s+SELECT request_fingerprint\s+FROM usage_billing_dedup_archive\s+WHERE \(request_id = \$1 OR request_id = \$3\) AND api_key_id = \$2\s*$`

	t.Run("Apply skips charge when legacy 80-rune key already exists in active or archive dedup table", func(t *testing.T) {
		for _, preNormalize := range []bool{false, true} {
			name := "raw_command"
			if preNormalize {
				name = "pre_normalized_command"
			}
			t.Run(name, func(t *testing.T) {
				db, mock, err := sqlmock.New()
				require.NoError(t, err)
				defer func() { _ = db.Close() }()

				cmd := &service.UsageBillingCommand{
					RequestID:   raw80,
					APIKeyID:    7,
					UserID:      3,
					AccountID:   99,
					BalanceCost: 2.5,
				}
				expected := *cmd
				expected.Normalize()
				if preNormalize {
					cmd.Normalize()
				}

				mock.ExpectBegin()
				mock.ExpectQuery(legacyLookupSQLPattern).
					WithArgs(norm64, int64(7), raw80).
					WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}).AddRow(expected.RequestFingerprint))
				mock.ExpectRollback()

				r := &usageBillingRepository{db: db}
				res, err := r.Apply(context.Background(), cmd)
				require.NoError(t, err)
				require.NotNil(t, res)
				require.False(t, res.Applied)
				require.True(t, res.Duplicate)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("Apply returns conflict when legacy 80-rune key exists with a different fingerprint", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		cmd := &service.UsageBillingCommand{
			RequestID:   raw80,
			APIKeyID:    7,
			UserID:      3,
			AccountID:   99,
			BalanceCost: 9.99,
		}

		mock.ExpectBegin()
		mock.ExpectQuery(legacyLookupSQLPattern).
			WithArgs(norm64, int64(7), raw80).
			WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}).AddRow(strings.Repeat("f", 64)))
		mock.ExpectRollback()

		r := &usageBillingRepository{db: db}
		res, err := r.Apply(context.Background(), cmd)
		require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
		require.Nil(t, res)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Apply checks all active and archive rows and returns conflict when any fingerprint differs", func(t *testing.T) {
		cmdBase := service.UsageBillingCommand{
			RequestID:   raw80,
			APIKeyID:    7,
			UserID:      3,
			AccountID:   99,
			BalanceCost: 4.5,
		}
		expected := cmdBase
		expected.Normalize()
		conflictFP := strings.Repeat("e", 64)
		require.NotEqual(t, expected.RequestFingerprint, conflictFP)

		cases := []struct {
			name         string
			fingerprints []string
		}{
			{
				name:         "active_canonical_matches_but_archive_legacy_conflicts",
				fingerprints: []string{expected.RequestFingerprint, conflictFP},
			},
			{
				name:         "active_legacy_conflicts_and_archive_canonical_matches",
				fingerprints: []string{conflictFP, expected.RequestFingerprint},
			},
			{
				name:         "multiple_matching_rows_before_conflicting_archive_row",
				fingerprints: []string{expected.RequestFingerprint, expected.RequestFingerprint, conflictFP},
			},
			{
				name:         "matching_row_paired_with_empty_fingerprint_row",
				fingerprints: []string{expected.RequestFingerprint, ""},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				db, mock, err := sqlmock.New()
				require.NoError(t, err)
				defer func() { _ = db.Close() }()

				rows := sqlmock.NewRows([]string{"request_fingerprint"})
				for _, fp := range tc.fingerprints {
					rows.AddRow(fp)
				}

				mock.ExpectBegin()
				mock.ExpectQuery(legacyLookupExactSQLPattern).
					WithArgs(norm64, int64(7), raw80).
					WillReturnRows(rows)
				mock.ExpectRollback()

				cmd := cmdBase
				r := &usageBillingRepository{db: db}
				res, err := r.Apply(context.Background(), &cmd)
				require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
				require.Nil(t, res)
				require.NoError(t, mock.ExpectationsWereMet())
			})
		}
	})

	t.Run("Apply returns idempotent Duplicate when all active and archive rows match fingerprint", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		cmd := &service.UsageBillingCommand{
			RequestID:   raw80,
			APIKeyID:    7,
			UserID:      3,
			AccountID:   99,
			BalanceCost: 4.5,
		}
		expected := *cmd
		expected.Normalize()

		mock.ExpectBegin()
		mock.ExpectQuery(legacyLookupExactSQLPattern).
			WithArgs(norm64, int64(7), raw80).
			WillReturnRows(
				sqlmock.NewRows([]string{"request_fingerprint"}).
					AddRow(expected.RequestFingerprint).
					AddRow(expected.RequestFingerprint),
			)
		mock.ExpectRollback()

		r := &usageBillingRepository{db: db}
		res, err := r.Apply(context.Background(), cmd)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.False(t, res.Applied)
		require.True(t, res.Duplicate)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Apply stores 64-rune normalized key on new write when legacy key is absent", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		cmd := &service.UsageBillingCommand{
			RequestID:   raw80,
			APIKeyID:    7,
			UserID:      3,
			AccountID:   99,
			BalanceCost: 1.25,
		}
		expected := *cmd
		expected.Normalize()

		mock.ExpectBegin()
		mock.ExpectQuery(legacyLookupSQLPattern).
			WithArgs(norm64, int64(7), raw80).
			WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
		mock.ExpectQuery("INSERT INTO usage_billing_dedup").
			WithArgs(norm64, int64(7), expected.RequestFingerprint).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		mock.ExpectQuery("SELECT request_fingerprint FROM usage_billing_dedup_archive").
			WithArgs(norm64, int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
		mock.ExpectQuery("SELECT remaining_amount::text FROM user_promotion_credit_balances").
			WithArgs(int64(3)).
			WillReturnRows(sqlmock.NewRows([]string{"remaining_amount"}))
		mock.ExpectQuery("UPDATE users").
			WithArgs(1.25, int64(3)).
			WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(98.75))
		mock.ExpectExec("UPDATE usage_billing_dedup").
			WithArgs(norm64, int64(7), "balance", sqlmock.AnyArg(), false, "").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		r := &usageBillingRepository{db: db}
		res, err := r.Apply(context.Background(), cmd)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.True(t, res.Applied)
		require.Equal(t, norm64, cmd.RequestID)
		require.Equal(t, raw80, cmd.LegacyRequestID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("Apply skips legacy lookup for >255-rune raw key that could never fit in VARCHAR(255)", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		raw260 := "client:" + strings.Repeat("x", 253)
		require.Equal(t, 260, utf8.RuneCountInString(raw260))
		norm260, legacy260 := service.NormalizeUsageBillingRequestID(raw260)
		require.Empty(t, legacy260)

		cmd := &service.UsageBillingCommand{
			RequestID:   raw260,
			APIKeyID:    7,
			UserID:      3,
			BalanceCost: 1.0,
		}
		expected := *cmd
		expected.Normalize()

		mock.ExpectBegin()
		mock.ExpectQuery("INSERT INTO usage_billing_dedup").
			WithArgs(norm260, int64(7), expected.RequestFingerprint).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		mock.ExpectQuery("SELECT request_fingerprint FROM usage_billing_dedup_archive").
			WithArgs(norm260, int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
		mock.ExpectQuery("SELECT remaining_amount::text FROM user_promotion_credit_balances").
			WithArgs(int64(3)).
			WillReturnRows(sqlmock.NewRows([]string{"remaining_amount"}))
		mock.ExpectQuery("UPDATE users").
			WithArgs(1.0, int64(3)).
			WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(99.0))
		mock.ExpectExec("UPDATE usage_billing_dedup").
			WithArgs(norm260, int64(7), "balance", sqlmock.AnyArg(), false, "").
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()

		r := &usageBillingRepository{db: db}
		res, err := r.Apply(context.Background(), cmd)
		require.NoError(t, err)
		require.True(t, res.Applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("HasApplied matches both normalized and legacy 80-rune keys across active and archive tables", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		mock.ExpectQuery(`(?s)SELECT EXISTS.*` + legacyLookupSQLPattern).
			WithArgs(norm64, int64(7), raw80).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

		r := &usageBillingRepository{db: db}
		applied, err := r.HasApplied(context.Background(), "  "+raw80+"  ", 7)
		require.NoError(t, err)
		require.True(t, applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("HasApplied uses normalized-only lookup for >255-rune raw key", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		raw260 := strings.Repeat("q", 260)
		norm260 := normalizeUsageLogRequestID(raw260, usageLogRequestIDMaxRunes)
		mock.ExpectQuery(`(?s)SELECT EXISTS.*FROM usage_billing_dedup WHERE request_id = \$1 AND api_key_id = \$2.*FROM usage_billing_dedup_archive WHERE request_id = \$1 AND api_key_id = \$2`).
			WithArgs(norm260, int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

		r := &usageBillingRepository{db: db}
		applied, err := r.HasApplied(context.Background(), raw260, 7)
		require.NoError(t, err)
		require.False(t, applied)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("SkipIfAppliedRequestID checks both normalized and legacy 80-rune prerequisite keys", func(t *testing.T) {
		rawSkip80 := "gcache:create:" + strings.Repeat("pub-", 16) + "ab" // 80 runes
		require.Equal(t, 80, utf8.RuneCountInString(rawSkip80))
		normSkip64, legacySkip80 := service.NormalizeUsageBillingRequestID(rawSkip80)
		require.Equal(t, rawSkip80, legacySkip80)

		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		cmd := &service.UsageBillingCommand{
			RequestID:              "gcache:create-input:pub-short",
			APIKeyID:               7,
			UserID:                 3,
			AccountID:              900,
			BalanceCost:            1.25,
			MutexKey:               rawSkip80,
			SkipIfAppliedRequestID: rawSkip80,
		}
		// Pre-normalize to also verify LegacySkipIfAppliedRequestID survives repeated Normalize().
		cmd.Normalize()

		mock.ExpectBegin()
		mock.ExpectExec("SELECT pg_advisory_xact_lock").
			WithArgs(rawSkip80).
			WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`(?s)SELECT EXISTS.*` + legacyLookupSQLPattern).
			WithArgs(normSkip64, int64(7), rawSkip80).
			WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		mock.ExpectCommit()

		r := &usageBillingRepository{db: db}
		res, err := r.Apply(context.Background(), cmd)
		require.NoError(t, err)
		require.NotNil(t, res)
		require.False(t, res.Applied)
		require.True(t, res.Duplicate)
		require.True(t, res.SkippedByPrerequisite)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}
