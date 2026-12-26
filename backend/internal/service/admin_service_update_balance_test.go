//go:build unit

package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type balanceUserRepoStub struct {
	*userRepoStub
	adjustErr  error
	getByIDErr error
	// changes 记录每次原子余额变更，顺序与调用顺序一致。
	changes []BalanceChange
}

func (s *balanceUserRepoStub) GetByID(ctx context.Context, id int64) (*User, error) {
	if s.getByIDErr != nil {
		return nil, s.getByIDErr
	}
	return s.userRepoStub.GetByID(ctx, id)
}

func (s *balanceUserRepoStub) AdjustBalance(ctx context.Context, id int64, delta float64) (BalanceChange, error) {
	return s.apply(func(current float64) float64 { return current + delta })
}

func (s *balanceUserRepoStub) SetBalance(ctx context.Context, id int64, value float64) (BalanceChange, error) {
	return s.apply(func(float64) float64 { return value })
}

func (s *balanceUserRepoStub) apply(next func(current float64) float64) (BalanceChange, error) {
	if s.adjustErr != nil {
		return BalanceChange{}, s.adjustErr
	}
	if s.userRepoStub == nil || s.userRepoStub.user == nil {
		return BalanceChange{}, ErrUserNotFound
	}
	change := BalanceChange{Old: s.userRepoStub.user.Balance}
	change.New = next(change.Old)
	if change.New < 0 {
		return change, ErrBalanceNegative
	}
	s.userRepoStub.user.Balance = change.New
	s.changes = append(s.changes, change)
	return change, nil
}

type balanceRedeemRepoStub struct {
	*redeemRepoStub
	created []*RedeemCode
}

func (s *balanceRedeemRepoStub) Create(ctx context.Context, code *RedeemCode) error {
	if code == nil {
		return nil
	}
	clone := *code
	s.created = append(s.created, &clone)
	return nil
}

type authCacheInvalidatorStub struct {
	userIDs  []int64
	groupIDs []int64
	keys     []string
}

func (s *authCacheInvalidatorStub) InvalidateAuthCacheByKey(ctx context.Context, key string) {
	s.keys = append(s.keys, key)
}

func (s *authCacheInvalidatorStub) InvalidateAuthCacheByUserID(ctx context.Context, userID int64) {
	s.userIDs = append(s.userIDs, userID)
}

func (s *authCacheInvalidatorStub) InvalidateAuthCacheByGroupID(ctx context.Context, groupID int64) {
	s.groupIDs = append(s.groupIDs, groupID)
}

// 管理员调账必须走原子的 AdjustBalance/SetBalance，而不是"读余额→算新值→整行写回"，
// 后者会把并发的计费扣款覆盖掉。
func TestAdminService_UpdateUserBalance_UsesAtomicPrimitives(t *testing.T) {
	tests := []struct {
		name      string
		operation string
		amount    float64
		want      BalanceChange
	}{
		{name: "add", operation: "add", amount: 5, want: BalanceChange{Old: 10, New: 15}},
		{name: "subtract", operation: "subtract", amount: 4, want: BalanceChange{Old: 10, New: 6}},
		{name: "set", operation: "set", amount: 2, want: BalanceChange{Old: 10, New: 2}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &balanceUserRepoStub{userRepoStub: &userRepoStub{user: &User{ID: 7, Balance: 10}}}
			svc := &adminServiceImpl{
				userRepo:       repo,
				redeemCodeRepo: &balanceRedeemRepoStub{redeemRepoStub: &redeemRepoStub{}},
			}

			user, err := svc.UpdateUserBalance(context.Background(), 7, tt.amount, tt.operation, "")
			require.NoError(t, err)
			require.Equal(t, []BalanceChange{tt.want}, repo.changes)
			require.Equal(t, tt.want.New, user.Balance)
			require.Empty(t, repo.userRepoStub.updated, "Update must not be called for balance adjustment")
		})
	}
}

func TestAdminService_UpdateUserBalance_RejectsNegativeResult(t *testing.T) {
	repo := &balanceUserRepoStub{userRepoStub: &userRepoStub{user: &User{ID: 7, Balance: 3}}}
	svc := &adminServiceImpl{
		userRepo:       repo,
		redeemCodeRepo: &balanceRedeemRepoStub{redeemRepoStub: &redeemRepoStub{}},
	}

	_, err := svc.UpdateUserBalance(context.Background(), 7, 4, "subtract", "")
	require.Error(t, err)
	require.ErrorIs(t, err, ErrBalanceNegative)
	require.True(t, infraerrors.IsBadRequest(err), "negative balance must return HTTP 400, not 500")
	require.Equal(t, int32(http.StatusBadRequest), infraerrors.FromError(err).Code)
	require.Equal(t, "BALANCE_NEGATIVE", infraerrors.FromError(err).Reason)
	require.Contains(t, err.Error(), "balance cannot be negative")
	require.Empty(t, repo.changes, "refused adjustment must not be applied")
	require.Equal(t, 3.0, repo.userRepoStub.user.Balance)
}

func TestAdminService_UpdateUserBalance_RejectsUnknownOperation(t *testing.T) {
	repo := &balanceUserRepoStub{userRepoStub: &userRepoStub{user: &User{ID: 7, Balance: 10}}}
	svc := &adminServiceImpl{
		userRepo:       repo,
		redeemCodeRepo: &balanceRedeemRepoStub{redeemRepoStub: &redeemRepoStub{}},
	}

	_, err := svc.UpdateUserBalance(context.Background(), 7, 1, "multiply", "")
	require.Error(t, err)
	require.True(t, infraerrors.IsBadRequest(err))
	require.Empty(t, repo.changes)
}

// Post-commit read failure without an enclosing tx must NOT return a retryable error
// after balance mutation has already been persisted (prevents double-charge on retry).
func TestAdminService_UpdateUserBalance_PostCommitReloadFailureDoesNotReturnRetryableError(t *testing.T) {
	baseRepo := &userRepoStub{user: &User{ID: 7, Balance: 10}}
	repo := &balanceUserRepoStub{userRepoStub: baseRepo, getByIDErr: errors.New("transient read failure")}
	redeemRepo := &balanceRedeemRepoStub{redeemRepoStub: &redeemRepoStub{}}
	invalidator := &authCacheInvalidatorStub{}
	svc := &adminServiceImpl{
		userRepo:             repo,
		redeemCodeRepo:       redeemRepo,
		authCacheInvalidator: invalidator,
	}

	user, err := svc.UpdateUserBalance(context.Background(), 7, 5, "add", "manual")
	require.NoError(t, err)
	require.NotNil(t, user)
	require.Equal(t, int64(7), user.ID)
	require.InDelta(t, 15.0, user.Balance, 1e-9)
	require.Equal(t, []BalanceChange{{Old: 10, New: 15}}, repo.changes)
	require.Equal(t, []int64{7}, invalidator.userIDs)
	require.Len(t, redeemRepo.created, 1)
}

func TestAdminService_UpdateUserBalance_InvalidatesAuthCache(t *testing.T) {
	baseRepo := &userRepoStub{user: &User{ID: 7, Balance: 10}}
	repo := &balanceUserRepoStub{userRepoStub: baseRepo}
	redeemRepo := &balanceRedeemRepoStub{redeemRepoStub: &redeemRepoStub{}}
	invalidator := &authCacheInvalidatorStub{}
	svc := &adminServiceImpl{
		userRepo:             repo,
		redeemCodeRepo:       redeemRepo,
		authCacheInvalidator: invalidator,
	}

	_, err := svc.UpdateUserBalance(context.Background(), 7, 5, "add", "")
	require.NoError(t, err)
	require.Equal(t, []int64{7}, invalidator.userIDs)
	require.Len(t, redeemRepo.created, 1)
}

func TestAdminService_UpdateUserBalance_NoChangeNoInvalidate(t *testing.T) {
	baseRepo := &userRepoStub{user: &User{ID: 7, Balance: 10}}
	repo := &balanceUserRepoStub{userRepoStub: baseRepo}
	redeemRepo := &balanceRedeemRepoStub{redeemRepoStub: &redeemRepoStub{}}
	invalidator := &authCacheInvalidatorStub{}
	svc := &adminServiceImpl{
		userRepo:             repo,
		redeemCodeRepo:       redeemRepo,
		authCacheInvalidator: invalidator,
	}

	_, err := svc.UpdateUserBalance(context.Background(), 7, 10, "set", "")
	require.NoError(t, err)
	require.Empty(t, invalidator.userIDs)
	require.Empty(t, redeemRepo.created)
}

type adminRechargeAffiliateAccruerStub struct {
	calls  []struct{ userID int64; amount float64 }
	rebate float64
	err    error
}

func (s *adminRechargeAffiliateAccruerStub) AccrueInviteRebate(_ context.Context, userID int64, amount float64) (float64, error) {
	s.calls = append(s.calls, struct{ userID int64; amount float64 }{userID, amount})
	return s.rebate, s.err
}

func adminRechargeSettingService(enabled bool) *SettingService {
	values := map[string]string{}
	if enabled {
		values[SettingKeyAffiliateAdminRechargeEnabled] = "true"
	}
	return NewSettingService(&settingRepoStub{values: values}, nil)
}

func TestAdminService_UpdateUserBalance_AdminRechargeAffiliateRebate(t *testing.T) {
	tests := []struct {
		name      string
		enabled   bool
		operation string
		amount    float64
		wantCount int
	}{
		{name: "disabled by default", enabled: false, operation: "add", amount: 5, wantCount: 0},
		{name: "enabled add accrues", enabled: true, operation: "add", amount: 0.1, wantCount: 1},
		{name: "enabled set does not accrue", enabled: true, operation: "set", amount: 15, wantCount: 0},
		{name: "enabled subtract does not accrue", enabled: true, operation: "subtract", amount: 5, wantCount: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseRepo := &userRepoStub{user: &User{ID: 7, Balance: 10}}
			repo := &balanceUserRepoStub{userRepoStub: baseRepo}
			redeemRepo := &balanceRedeemRepoStub{redeemRepoStub: &redeemRepoStub{}}
			affiliate := &adminRechargeAffiliateAccruerStub{}
			svc := &adminServiceImpl{
				userRepo:         repo,
				redeemCodeRepo:   redeemRepo,
				settingService:   adminRechargeSettingService(tt.enabled),
				affiliateService: affiliate,
			}

			_, err := svc.UpdateUserBalance(context.Background(), 7, tt.amount, tt.operation, "")
			require.NoError(t, err)
			require.Len(t, affiliate.calls, tt.wantCount)
		})
	}
}

func TestAdminService_UpdateUserBalance_AffiliateFailureDoesNotRollbackRecharge(t *testing.T) {
	baseRepo := &userRepoStub{user: &User{ID: 7, Balance: 10}}
	repo := &balanceUserRepoStub{userRepoStub: baseRepo}
	redeemRepo := &balanceRedeemRepoStub{redeemRepoStub: &redeemRepoStub{}}
	affiliate := &adminRechargeAffiliateAccruerStub{err: errors.New("affiliate unavailable")}
	svc := &adminServiceImpl{
		userRepo:         repo,
		redeemCodeRepo:   redeemRepo,
		settingService:   adminRechargeSettingService(true),
		affiliateService: affiliate,
	}

	user, err := svc.UpdateUserBalance(context.Background(), 7, 5, "add", "")
	require.NoError(t, err)
	require.InDelta(t, 15.0, user.Balance, 1e-8)
	require.Len(t, affiliate.calls, 1)
	require.Len(t, redeemRepo.created, 1)
}

type txBalanceUserRepoStub struct {
	*userRepoStub
	client             *dbent.Client
	adjustSawTx        bool
	getByIDSawTx       bool
	failGetByIDWithErr error
}

func (s *txBalanceUserRepoStub) AdjustBalance(ctx context.Context, id int64, delta float64) (BalanceChange, error) {
	tx := dbent.TxFromContext(ctx)
	s.adjustSawTx = tx != nil
	c := s.client
	if tx != nil {
		c = tx.Client()
	}
	u, err := c.User.Get(ctx, id)
	if err != nil {
		return BalanceChange{}, err
	}
	updated, err := c.User.UpdateOneID(id).SetBalance(u.Balance + delta).Save(ctx)
	if err != nil {
		return BalanceChange{}, err
	}
	return BalanceChange{Old: u.Balance, New: updated.Balance}, nil
}

func (s *txBalanceUserRepoStub) GetByID(ctx context.Context, id int64) (*User, error) {
	s.getByIDSawTx = dbent.TxFromContext(ctx) != nil
	if s.failGetByIDWithErr != nil {
		return nil, s.failGetByIDWithErr
	}
	return s.userRepoStub.GetByID(ctx, id)
}

type txBalanceRedeemRepoStub struct {
	*redeemRepoStub
	createSawTx bool
	createErr   error
}

func (s *txBalanceRedeemRepoStub) Create(ctx context.Context, code *RedeemCode) error {
	s.createSawTx = dbent.TxFromContext(ctx) != nil
	if s.createErr != nil {
		return s.createErr
	}
	return nil
}

// P1-01: With entClient configured, AdjustBalance + redeem record + GetByID share one DB tx;
// any failure before Commit rolls back the balance mutation so retries never double-charge.
func TestAdminService_UpdateUserBalance_TxRollsBackOnReloadFailure(t *testing.T) {
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	created := client.User.Create().
		SetEmail("tx-rollback-balance@example.com").
		SetPasswordHash("hash").
		SetRole(RoleUser).
		SetStatus(StatusActive).
		SetBalance(10.0).
		SaveX(ctx)

	reloadErr := errors.New("reload failed inside tx")
	repo := &txBalanceUserRepoStub{
		userRepoStub:       &userRepoStub{},
		client:             client,
		failGetByIDWithErr: reloadErr,
	}
	redeemRepo := &txBalanceRedeemRepoStub{redeemRepoStub: &redeemRepoStub{}}
	invalidator := &authCacheInvalidatorStub{}
	svc := &adminServiceImpl{
		entClient:            client,
		userRepo:             repo,
		redeemCodeRepo:       redeemRepo,
		authCacheInvalidator: invalidator,
	}

	_, err = svc.UpdateUserBalance(ctx, created.ID, 5.0, "add", "rollback-test")
	require.ErrorIs(t, err, reloadErr)
	require.True(t, repo.adjustSawTx, "AdjustBalance must execute inside the transaction")
	require.True(t, redeemRepo.createSawTx, "redeem adjustment record must execute inside the transaction")
	require.True(t, repo.getByIDSawTx, "GetByID must execute inside the transaction")
	require.Empty(t, invalidator.userIDs, "auth cache must not be invalidated when tx rolls back")

	stored := client.User.GetX(ctx, created.ID)
	require.InDelta(t, 10.0, stored.Balance, 1e-9, "balance mutation must be rolled back on tx failure")
}

// P1-01 outer-tx (a): audit creation failure inside an outer transaction must return error,
// not downgrade to a log, and must not invalidate cache.
func TestAdminService_UpdateUserBalance_OuterTxAuditFailurePropagatesError(t *testing.T) {
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })

	ctx := context.Background()
	created := client.User.Create().
		SetEmail("outer-tx-audit-fail@example.com").
		SetPasswordHash("hash").
		SetRole(RoleUser).
		SetStatus(StatusActive).
		SetBalance(20.0).
		SaveX(ctx)

	outerTx, err := client.Tx(ctx)
	require.NoError(t, err)
	defer func() { _ = outerTx.Rollback() }()
	txCtx := dbent.NewTxContext(ctx, outerTx)

	auditErr := errors.New("audit insert failed")
	repo := &txBalanceUserRepoStub{
		userRepoStub: &userRepoStub{user: &User{ID: created.ID, Balance: 25.0}},
		client:       client,
	}
	redeemRepo := &txBalanceRedeemRepoStub{
		redeemRepoStub: &redeemRepoStub{},
		createErr:      auditErr,
	}
	invalidator := &authCacheInvalidatorStub{}
	svc := &adminServiceImpl{
		entClient:            client,
		userRepo:             repo,
		redeemCodeRepo:       redeemRepo,
		authCacheInvalidator: invalidator,
	}

	_, err = svc.UpdateUserBalance(txCtx, created.ID, 5.0, "add", "outer-tx-audit")
	require.ErrorIs(t, err, auditErr)
	require.True(t, repo.adjustSawTx)
	require.True(t, redeemRepo.createSawTx)
	require.Empty(t, invalidator.userIDs, "cache must not be invalidated when audit insert fails")

	require.NoError(t, outerTx.Rollback())
	stored := client.User.GetX(ctx, created.ID)
	require.InDelta(t, 20.0, stored.Balance, 1e-9, "rolling back outer tx must revert balance")
}

// P1-01 outer-tx (b, c, d): cache invalidation must not run before outer tx commit,
// must not run on outer tx rollback, and must run strictly after outer tx commit.
func TestAdminService_UpdateUserBalance_OuterTxDeferCacheInvalidationUntilCommit(t *testing.T) {
	newClient := func(t *testing.T) (*dbent.Client, int64) {
		t.Helper()
		db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name()))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		_, err = db.Exec("PRAGMA foreign_keys = ON")
		require.NoError(t, err)
		drv := entsql.OpenDB(dialect.SQLite, db)
		client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
		t.Cleanup(func() { _ = client.Close() })
		u := client.User.Create().
			SetEmail(t.Name() + "@example.com").
			SetPasswordHash("hash").
			SetRole(RoleUser).
			SetStatus(StatusActive).
			SetBalance(10.0).
			SaveX(context.Background())
		return client, u.ID
	}

	t.Run("rollback suppresses cache invalidation", func(t *testing.T) {
		client, userID := newClient(t)
		ctx := context.Background()
		outerTx, err := client.Tx(ctx)
		require.NoError(t, err)
		txCtx := dbent.NewTxContext(ctx, outerTx)

		repo := &txBalanceUserRepoStub{
			userRepoStub: &userRepoStub{user: &User{ID: userID, Balance: 15.0}},
			client:       client,
		}
		invalidator := &authCacheInvalidatorStub{}
		svc := &adminServiceImpl{
			entClient:            client,
			userRepo:             repo,
			redeemCodeRepo:       &txBalanceRedeemRepoStub{redeemRepoStub: &redeemRepoStub{}},
			authCacheInvalidator: invalidator,
		}

		_, err = svc.UpdateUserBalance(txCtx, userID, 5.0, "add", "outer-rollback")
		require.NoError(t, err)
		require.Empty(t, invalidator.userIDs, "cache must not be invalidated before outer tx commits")

		require.NoError(t, outerTx.Rollback())
		require.Empty(t, invalidator.userIDs, "cache must not be invalidated when outer tx rolls back")
	})

	t.Run("commit triggers cache invalidation strictly after Commit", func(t *testing.T) {
		client, userID := newClient(t)
		ctx := context.Background()
		outerTx, err := client.Tx(ctx)
		require.NoError(t, err)
		txCtx := dbent.NewTxContext(ctx, outerTx)

		repo := &txBalanceUserRepoStub{
			userRepoStub: &userRepoStub{user: &User{ID: userID, Balance: 15.0}},
			client:       client,
		}
		invalidator := &authCacheInvalidatorStub{}
		svc := &adminServiceImpl{
			entClient:            client,
			userRepo:             repo,
			redeemCodeRepo:       &txBalanceRedeemRepoStub{redeemRepoStub: &redeemRepoStub{}},
			authCacheInvalidator: invalidator,
		}

		_, err = svc.UpdateUserBalance(txCtx, userID, 5.0, "add", "outer-commit")
		require.NoError(t, err)
		require.Empty(t, invalidator.userIDs, "cache must not be invalidated before outer tx commits")

		require.NoError(t, outerTx.Commit())
		require.Equal(t, []int64{userID}, invalidator.userIDs, "cache must be invalidated strictly after outer tx commits")
	})
}
