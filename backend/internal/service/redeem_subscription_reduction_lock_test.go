//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestRedeemReductionUsesLockedSubscription(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	stale := UserSubscription{ID: 7, UserID: 11, GroupID: 13, ExpiresAt: now.Add(10 * 24 * time.Hour), Status: SubscriptionStatusActive, Notes: "old"}
	current := stale
	current.ExpiresAt = now.Add(20 * 24 * time.Hour)
	current.Notes = "renewed"
	repo := &lockingRenewalRepo{stale: stale, current: current}
	subSvc := NewSubscriptionService(nil, repo, nil, nil, nil)
	subSvc.now = func() time.Time { return now }
	svc := &RedeemService{subscriptionService: subSvc}
	require.NoError(t, svc.reduceOrCancelSubscription(context.Background(), 11, 13, 1, "minus-one-day"))
	require.Equal(t, current.ExpiresAt.Add(-24*time.Hour), repo.current.ExpiresAt)
	require.Contains(t, repo.current.Notes, "renewed")
	require.Equal(t, 1, repo.lockReads)
}

type failingReductionLockRepo struct {
	*lockingRenewalRepo
	err error
}

func (r *failingReductionLockRepo) GetByIDForUpdate(context.Context, int64) (*UserSubscription, error) {
	return nil, r.err
}

func TestRedeemReductionLockFailureDoesNotWrite(t *testing.T) {
	sub := UserSubscription{ID: 7, ExpiresAt: time.Now().AddDate(0, 0, 10), Status: SubscriptionStatusActive, Notes: "unchanged"}
	repo := &failingReductionLockRepo{lockingRenewalRepo: &lockingRenewalRepo{stale: sub, current: sub}, err: errors.New("lock failed")}
	svc := &RedeemService{subscriptionService: NewSubscriptionService(nil, repo, nil, nil, nil)}
	require.ErrorIs(t, svc.reduceOrCancelSubscription(context.Background(), 11, 13, 1, "deduct"), repo.err)
	require.Equal(t, sub, repo.current)
}

func TestRedeemReduction_PartialRemainingHoursDoesNotCancel(t *testing.T) {
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)

	t.Run("36h_remaining_minus_1_day_keeps_12h_active", func(t *testing.T) {
		sub := UserSubscription{
			ID:        10,
			UserID:    11,
			GroupID:   13,
			ExpiresAt: now.Add(36 * time.Hour),
			Status:    SubscriptionStatusActive,
		}
		repo := &lockingRenewalRepo{stale: sub, current: sub}
		subSvc := NewSubscriptionService(nil, repo, nil, nil, nil)
		subSvc.now = func() time.Time { return now }
		svc := &RedeemService{subscriptionService: subSvc}

		require.NoError(t, svc.reduceOrCancelSubscription(context.Background(), 11, 13, 1, "REFUND-1D"))
		require.Equal(t, SubscriptionStatusActive, repo.current.Status)
		require.Equal(t, now.Add(12*time.Hour), repo.current.ExpiresAt)
	})

	t.Run("24h_or_less_remaining_minus_1_day_cancels", func(t *testing.T) {
		sub := UserSubscription{
			ID:        11,
			UserID:    11,
			GroupID:   13,
			ExpiresAt: now.Add(24 * time.Hour),
			Status:    SubscriptionStatusActive,
		}
		repo := &lockingRenewalRepo{stale: sub, current: sub}
		subSvc := NewSubscriptionService(nil, repo, nil, nil, nil)
		subSvc.now = func() time.Time { return now }
		svc := &RedeemService{subscriptionService: subSvc}

		require.NoError(t, svc.reduceOrCancelSubscription(context.Background(), 11, 13, 1, "REFUND-1D"))
		require.Equal(t, SubscriptionStatusExpired, repo.current.Status)
		require.Equal(t, now, repo.current.ExpiresAt)
	})
}

func TestRedeemReduction_RejectsInvalidStatusesAndRollsBackRedeem(t *testing.T) {
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	deletedAt := now.Add(-time.Hour)

	tests := []struct {
		name       string
		sub        UserSubscription
		wantErr    error
		wantReason string
	}{
		{
			name: "expired_status",
			sub: UserSubscription{
				ID:        20,
				UserID:    11,
				GroupID:   13,
				Status:    SubscriptionStatusExpired,
				ExpiresAt: now.Add(-time.Hour),
				Notes:     "orig",
			},
			wantReason: "CANNOT_SHORTEN_EXPIRED",
		},
		{
			name: "active_status_past_expiry",
			sub: UserSubscription{
				ID:        21,
				UserID:    11,
				GroupID:   13,
				Status:    SubscriptionStatusActive,
				ExpiresAt: now,
				Notes:     "orig",
			},
			wantReason: "CANNOT_SHORTEN_EXPIRED",
		},
		{
			name: "suspended_status",
			sub: UserSubscription{
				ID:        22,
				UserID:    11,
				GroupID:   13,
				Status:    SubscriptionStatusSuspended,
				ExpiresAt: now.Add(48 * time.Hour),
				Notes:     "orig",
			},
			wantErr: ErrSubscriptionSuspended,
		},
		{
			name: "revoked_deleted_at",
			sub: UserSubscription{
				ID:        23,
				UserID:    11,
				GroupID:   13,
				Status:    SubscriptionStatusActive,
				ExpiresAt: now.Add(48 * time.Hour),
				DeletedAt: &deletedAt,
				Notes:     "orig",
			},
			wantReason: "SUBSCRIPTION_INVALID_STATUS",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &lockingRenewalRepo{stale: tt.sub, current: tt.sub}
			subSvc := NewSubscriptionService(nil, repo, nil, nil, nil)
			subSvc.now = func() time.Time { return now }
			svc := &RedeemService{subscriptionService: subSvc}

			err := svc.reduceOrCancelSubscription(context.Background(), 11, 13, 1, "NEG-CODE")
			require.Error(t, err)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			}
			if tt.wantReason != "" {
				require.Equal(t, tt.wantReason, infraerrors.Reason(err))
			}
			require.Equal(t, tt.sub, repo.current, "rejected reduction must not mutate subscription")
		})
	}
}

type failingLookupUserSubRepo struct {
	userSubRepoNoop
	err error
}

func (r *failingLookupUserSubRepo) GetByUserIDAndGroupID(context.Context, int64, int64) (*UserSubscription, error) {
	return nil, r.err
}

func TestRedeemReduction_PropagatesNonNotFoundDBError(t *testing.T) {
	dbErr := errors.New("postgres connection reset")
	subSvc := NewSubscriptionService(nil, &failingLookupUserSubRepo{err: dbErr}, nil, nil, nil)
	svc := &RedeemService{subscriptionService: subSvc}

	err := svc.reduceOrCancelSubscription(context.Background(), 11, 13, 1, "NEG-DBERR")
	require.ErrorIs(t, err, dbErr)
	require.False(t, errors.Is(err, ErrSubscriptionNotFound), "non-NotFound DB error must not be translated to ErrSubscriptionNotFound")
}

func TestRedeemNegativeSubscription_RollsBackTxOnInvalidStatus(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)

	group, err := client.Group.Create().
		SetName("sub-rollback-group").
		SetPlatform(PlatformAnthropic).
		SetSubscriptionType(SubscriptionTypeSubscription).
		Save(ctx)
	require.NoError(t, err)
	user, err := client.User.Create().
		SetEmail("rollback-neg@test.com").
		SetPasswordHash("hash").
		Save(ctx)
	require.NoError(t, err)
	rcEntity, err := client.RedeemCode.Create().
		SetCode("NEG-ROLLBACK-1").
		SetType(RedeemTypeSubscription).
		SetValue(0).
		SetStatus(StatusUnused).
		SetGroupID(group.ID).
		SetValidityDays(-2).
		Save(ctx)
	require.NoError(t, err)

	// Use real Ent-backed transactional Use so tx rollback reverts code status back to unused.
	txAwareRedeemRepo := &entBackedRedeemUseRepo{client: client, entityID: rcEntity.ID, code: rcEntity.Code, groupID: group.ID, validityDays: -2}
	suspendedSub := UserSubscription{
		ID:        301,
		UserID:    user.ID,
		GroupID:   group.ID,
		Status:    SubscriptionStatusSuspended,
		ExpiresAt: now.Add(5 * 24 * time.Hour),
	}
	subRepo := &lockingRenewalRepo{stale: suspendedSub, current: suspendedSub}
	subSvc := NewSubscriptionService(nil, subRepo, nil, client, nil)
	subSvc.now = func() time.Time { return now }

	redeemSvc := NewRedeemService(
		txAwareRedeemRepo,
		&mockUserRepo{getByIDUser: &User{ID: user.ID}},
		subSvc,
		nil,
		nil,
		client,
		nil,
		nil,
	)

	got, err := redeemSvc.Redeem(ctx, user.ID, rcEntity.Code)
	require.Nil(t, got)
	require.ErrorIs(t, err, ErrSubscriptionSuspended)

	// Verify DB transaction rolled back: redeem code must still be unused!
	reloaded, err := client.RedeemCode.Get(ctx, rcEntity.ID)
	require.NoError(t, err)
	require.Equal(t, StatusUnused, reloaded.Status, "failed negative subscription redeem must roll back code usage")
	require.Nil(t, reloaded.UsedBy)
}

type entBackedRedeemUseRepo struct {
	RedeemCodeRepository
	client       *dbent.Client
	entityID     int64
	code         string
	groupID      int64
	validityDays int
}

func (r *entBackedRedeemUseRepo) GetByCode(_ context.Context, code string) (*RedeemCode, error) {
	if code != r.code {
		return nil, ErrRedeemCodeNotFound
	}
	gid := r.groupID
	return &RedeemCode{
		ID:           r.entityID,
		Code:         r.code,
		Type:         RedeemTypeSubscription,
		Status:       StatusUnused,
		GroupID:      &gid,
		ValidityDays: r.validityDays,
	}, nil
}

func (r *entBackedRedeemUseRepo) Use(ctx context.Context, id, userID int64) error {
	c := r.client
	if tx := dbent.TxFromContext(ctx); tx != nil {
		c = tx.Client()
	}
	return c.RedeemCode.UpdateOneID(id).
		SetStatus(StatusUsed).
		SetUsedBy(userID).
		Exec(ctx)
}
