//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
)

type redeemRejectRepo struct {
	code      RedeemCode
	useCalled bool
}

func (r *redeemRejectRepo) Create(ctx context.Context, code *RedeemCode) error {
	panic("unexpected Create call")
}

func (r *redeemRejectRepo) CreateBatch(ctx context.Context, codes []RedeemCode) error {
	panic("unexpected CreateBatch call")
}

func (r *redeemRejectRepo) GetByID(ctx context.Context, id int64) (*RedeemCode, error) {
	if r.code.ID != id {
		return nil, ErrRedeemCodeNotFound
	}
	clone := r.code
	return &clone, nil
}

func (r *redeemRejectRepo) GetByCode(ctx context.Context, code string) (*RedeemCode, error) {
	if r.code.Code != code {
		return nil, ErrRedeemCodeNotFound
	}
	clone := r.code
	return &clone, nil
}

func (r *redeemRejectRepo) Update(ctx context.Context, code *RedeemCode) error {
	panic("unexpected Update call")
}

func (r *redeemRejectRepo) BatchUpdate(ctx context.Context, ids []int64, fields RedeemCodeBatchUpdateFields) (int64, error) {
	panic("unexpected BatchUpdate call")
}

func (r *redeemRejectRepo) Delete(ctx context.Context, id int64) error {
	panic("unexpected Delete call")
}

func (r *redeemRejectRepo) Use(ctx context.Context, id, userID int64) error {
	r.useCalled = true
	r.code.Status = StatusUsed
	r.code.UsedBy = &userID
	return nil
}

func (r *redeemRejectRepo) List(ctx context.Context, params pagination.PaginationParams) ([]RedeemCode, *pagination.PaginationResult, error) {
	panic("unexpected List call")
}

func (r *redeemRejectRepo) ListWithFilters(ctx context.Context, params pagination.PaginationParams, codeType, status, search string) ([]RedeemCode, *pagination.PaginationResult, error) {
	panic("unexpected ListWithFilters call")
}

func (r *redeemRejectRepo) ListByUser(ctx context.Context, userID int64, limit int) ([]RedeemCode, error) {
	panic("unexpected ListByUser call")
}

func (r *redeemRejectRepo) ListByUserPaginated(ctx context.Context, userID int64, params pagination.PaginationParams, codeType string) ([]RedeemCode, *pagination.PaginationResult, error) {
	panic("unexpected ListByUserPaginated call")
}

func (r *redeemRejectRepo) SumPositiveBalanceByUser(ctx context.Context, userID int64) (float64, error) {
	panic("unexpected SumPositiveBalanceByUser call")
}

func TestRedeemRejectsInvitationCodeBeforeTransaction(t *testing.T) {
	ctx := context.Background()
	redeemRepo := &redeemRejectRepo{
		code: RedeemCode{
			ID:     1,
			Code:   "INVITE-001",
			Type:   RedeemTypeInvitation,
			Status: StatusUnused,
		},
	}
	redeemService := NewRedeemService(redeemRepo, nil, nil, nil, nil, nil, nil, nil)

	// Repeated submissions are idempotent: code remains unused and always returns 400.
	for range 2 {
		got, err := redeemService.Redeem(ctx, 2, redeemRepo.code.Code)
		require.Nil(t, got)
		require.Error(t, err)
		require.True(t, infraerrors.IsBadRequest(err))
		require.Equal(t, "REDEEM_CODE_UNSUPPORTED_TYPE", infraerrors.Reason(err))
		require.Equal(t, "invitation codes can only be used during registration", infraerrors.Message(err))
		require.False(t, redeemRepo.useCalled)
		require.Equal(t, StatusUnused, redeemRepo.code.Status)
		require.Nil(t, redeemRepo.code.UsedBy)
	}
}

type atomicRedeemUserRepoStub struct {
	mockUserRepo
	balanceAdjDelta     float64
	balanceAdjCalls     int
	concurrencyAdjDelta int
	concurrencyAdjCalls int
}

func (r *atomicRedeemUserRepoStub) ApplyRedeemBalanceAdjustment(_ context.Context, _ int64, delta float64) error {
	r.balanceAdjCalls++
	r.balanceAdjDelta = delta
	return nil
}

func (r *atomicRedeemUserRepoStub) ApplyRedeemConcurrencyAdjustment(_ context.Context, _ int64, delta int) error {
	r.concurrencyAdjCalls++
	r.concurrencyAdjDelta = delta
	return nil
}

func TestRedeemNegativeAdjustmentsUseAtomicFloorRepository(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)

	t.Run("negative balance", func(t *testing.T) {
		code := &RedeemCode{ID: 1, Code: "NEG-BAL", Type: RedeemTypeBalance, Value: -15.5, Status: StatusUnused}
		redeemRepo := &paymentOrderLifecycleRedeemRepo{codesByCode: map[string]*RedeemCode{code.Code: code}}
		userRepo := &atomicRedeemUserRepoStub{mockUserRepo: mockUserRepo{getByIDUser: &User{ID: 7, Balance: 10}}}
		svc := NewRedeemService(redeemRepo, userRepo, nil, nil, nil, client, nil, nil)

		got, err := svc.Redeem(ctx, 7, code.Code)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Equal(t, 1, userRepo.balanceAdjCalls)
		require.InDelta(t, -15.5, userRepo.balanceAdjDelta, 1e-9)
	})

	t.Run("negative concurrency", func(t *testing.T) {
		code := &RedeemCode{ID: 2, Code: "NEG-CONC", Type: RedeemTypeConcurrency, Value: -5, Status: StatusUnused}
		redeemRepo := &paymentOrderLifecycleRedeemRepo{codesByCode: map[string]*RedeemCode{code.Code: code}}
		userRepo := &atomicRedeemUserRepoStub{mockUserRepo: mockUserRepo{getByIDUser: &User{ID: 8, Concurrency: 2}}}
		svc := NewRedeemService(redeemRepo, userRepo, nil, nil, nil, client, nil, nil)

		got, err := svc.Redeem(ctx, 8, code.Code)
		require.NoError(t, err)
		require.NotNil(t, got)
		require.Equal(t, 1, userRepo.concurrencyAdjCalls)
		require.Equal(t, -5, userRepo.concurrencyAdjDelta)
	})
}

type adminRedeemGenRepoStub struct {
	RedeemCodeRepository
	created []RedeemCode
}

func (r *adminRedeemGenRepoStub) Create(_ context.Context, code *RedeemCode) error {
	r.created = append(r.created, *code)
	return nil
}

func TestAdminGenerateRedeemCodes_EnforcesMaxValidityDays(t *testing.T) {
	groupID := int64(5)
	groupRepo := &subscriptionGroupRepoStub{group: &Group{ID: groupID, SubscriptionType: SubscriptionTypeSubscription}}
	redeemRepo := &adminRedeemGenRepoStub{}
	svc := &adminServiceImpl{
		groupRepo:      groupRepo,
		redeemCodeRepo: redeemRepo,
	}

	codes, err := svc.GenerateRedeemCodes(context.Background(), &GenerateRedeemCodesInput{
		Count:        1,
		Type:         RedeemTypeSubscription,
		GroupID:      &groupID,
		ValidityDays: MaxValidityDays,
	})
	require.NoError(t, err)
	require.Len(t, codes, 1)
	require.Equal(t, MaxValidityDays, codes[0].ValidityDays)

	_, err = svc.GenerateRedeemCodes(context.Background(), &GenerateRedeemCodesInput{
		Count:        1,
		Type:         RedeemTypeSubscription,
		GroupID:      &groupID,
		ValidityDays: MaxValidityDays + 1,
	})
	require.Error(t, err)
	require.True(t, infraerrors.IsBadRequest(err))
	require.Equal(t, "REDEEM_CODE_VALIDITY_DAYS_INVALID", infraerrors.Reason(err))
}

func TestAdminGenerateRedeemCodes_PreservesNegativeAndDefaultsZero(t *testing.T) {
	groupID := int64(5)
	groupRepo := &subscriptionGroupRepoStub{group: &Group{ID: groupID, SubscriptionType: SubscriptionTypeSubscription}}
	redeemRepo := &adminRedeemGenRepoStub{}
	svc := &adminServiceImpl{
		groupRepo:      groupRepo,
		redeemCodeRepo: redeemRepo,
	}

	// Negative refund days must be preserved, never silently converted to +30.
	negCodes, err := svc.GenerateRedeemCodes(context.Background(), &GenerateRedeemCodesInput{
		Count:        1,
		Type:         RedeemTypeSubscription,
		GroupID:      &groupID,
		ValidityDays: -5,
	})
	require.NoError(t, err)
	require.Len(t, negCodes, 1)
	require.Equal(t, -5, negCodes[0].ValidityDays)

	// Zero defaults to 30 days.
	defaultCodes, err := svc.GenerateRedeemCodes(context.Background(), &GenerateRedeemCodesInput{
		Count:        1,
		Type:         RedeemTypeSubscription,
		GroupID:      &groupID,
		ValidityDays: 0,
	})
	require.NoError(t, err)
	require.Len(t, defaultCodes, 1)
	require.Equal(t, 30, defaultCodes[0].ValidityDays)

	// Lower boundary -MaxValidityDays allowed; below -MaxValidityDays rejected.
	minCodes, err := svc.GenerateRedeemCodes(context.Background(), &GenerateRedeemCodesInput{
		Count:        1,
		Type:         RedeemTypeSubscription,
		GroupID:      &groupID,
		ValidityDays: -MaxValidityDays,
	})
	require.NoError(t, err)
	require.Equal(t, -MaxValidityDays, minCodes[0].ValidityDays)

	_, err = svc.GenerateRedeemCodes(context.Background(), &GenerateRedeemCodesInput{
		Count:        1,
		Type:         RedeemTypeSubscription,
		GroupID:      &groupID,
		ValidityDays: -MaxValidityDays - 1,
	})
	require.Error(t, err)
	require.True(t, infraerrors.IsBadRequest(err))
	require.Equal(t, "REDEEM_CODE_VALIDITY_DAYS_INVALID", infraerrors.Reason(err))
}

type promoUpdateRepoStub struct {
	PromoCodeRepository
	stored  *PromoCode
	updated *PromoCode
}

func (r *promoUpdateRepoStub) GetByID(_ context.Context, id int64) (*PromoCode, error) {
	if r.stored == nil || r.stored.ID != id {
		return nil, ErrPromoCodeNotFound
	}
	cp := *r.stored
	return &cp, nil
}

func (r *promoUpdateRepoStub) Update(_ context.Context, code *PromoCode) error {
	cp := *code
	r.stored = &cp
	r.updated = &cp
	return nil
}

func TestPromoServiceUpdate_ClearAndPreserveExpiry(t *testing.T) {
	origExpiry := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	repo := &promoUpdateRepoStub{
		stored: &PromoCode{
			ID:        1,
			Code:      "PROMO1",
			Status:    PromoCodeStatusActive,
			ExpiresAt: &origExpiry,
		},
	}
	svc := NewPromoService(repo, nil, nil, nil, nil)

	// Omitted ExpiresAt preserves existing expiry.
	notes := "keep expiry"
	updated, err := svc.Update(context.Background(), 1, &UpdatePromoCodeInput{Notes: &notes})
	require.NoError(t, err)
	require.NotNil(t, updated.ExpiresAt)
	require.True(t, origExpiry.Equal(*updated.ExpiresAt))

	// Zero sentinel clears ExpiresAt to nil (DB NULL).
	zero := time.Time{}
	cleared, err := svc.Update(context.Background(), 1, &UpdatePromoCodeInput{ExpiresAt: &zero})
	require.NoError(t, err)
	require.Nil(t, cleared.ExpiresAt)
	require.Nil(t, repo.updated.ExpiresAt)
}
