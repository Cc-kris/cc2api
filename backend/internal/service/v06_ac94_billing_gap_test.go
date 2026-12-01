//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// Test-only gap coverage for AC94 (V06 backend billing). Adds no product code.
// Covers stale group price reload through the auth cache and Seedance legacy
// video pricing with a missing versus an explicit zero group price.

func TestAC94StaleGroupVideoPriceReloadsAfterGroupInvalidation(t *testing.T) {
	groupIDValue := int64(77)
	groupID := groupIDValue
	const keyValue = "k-ac94-stale"
	oldPrice, newPrice := 0.01, 0.02
	currentPrice := newPrice

	cache := &authCacheStub{}
	repo := &authRepoStub{
		listKeysByGroupID: func(ctx context.Context, gid int64) ([]string, error) {
			require.Equal(t, groupID, gid)
			return []string{keyValue}, nil
		},
		getByKeyForAuth: func(ctx context.Context, key string) (*APIKey, error) {
			price := currentPrice
			return &APIKey{
				ID: 5, Key: key, Status: StatusActive, UserID: 6, GroupID: &groupID,
				User:  &User{ID: 6, Status: StatusActive, Role: RoleUser, Balance: 10, Concurrency: 3},
				Group: &Group{ID: groupID, Platform: PlatformSeedace, Status: StatusActive, RateMultiplier: 1, VideoPrice720P: &price},
			}, nil
		},
	}
	cfg := &config.Config{APIKeyAuth: config.APIKeyAuthCacheConfig{L2TTLSeconds: 60, NegativeTTLSeconds: 30}}
	svc := NewAPIKeyService(repo, nil, nil, nil, nil, cache, cfg)

	stalePrice := oldPrice
	cache.getAuthCache = func(ctx context.Context, key string) (*APIKeyAuthCacheEntry, error) {
		return &APIKeyAuthCacheEntry{Snapshot: &APIKeyAuthSnapshot{
			Version: apiKeyAuthSnapshotVersion, APIKeyID: 5, UserID: 6, GroupID: &groupID, Status: StatusActive,
			User:  APIKeyAuthUserSnapshot{ID: 6, Status: StatusActive, Role: RoleUser, Balance: 10, Concurrency: 3},
			Group: &APIKeyAuthGroupSnapshot{ID: groupID, Name: "g", Platform: PlatformSeedace, Status: StatusActive, RateMultiplier: 1, VideoPrice720P: &stalePrice},
		}}, nil
	}

	before, err := svc.GetByKey(context.Background(), keyValue)
	require.NoError(t, err)
	require.NotNil(t, before.Group.VideoPrice720P)
	require.InDelta(t, oldPrice, *before.Group.VideoPrice720P, 1e-12, "cached snapshot is stale before invalidation")

	// Admin changes the group price, then the group invalidation runs.
	currentPrice = newPrice
	svc.InvalidateAuthCacheByGroupID(context.Background(), groupID)
	require.Contains(t, cache.deleteAuthKeys, svc.authCacheKey(keyValue))

	// The invalidated entry is gone, so the next auth loads the new group price.
	cache.getAuthCache = nil
	after, err := svc.GetByKey(context.Background(), keyValue)
	require.NoError(t, err)
	require.NotNil(t, after.Group.VideoPrice720P)
	require.InDelta(t, newPrice, *after.Group.VideoPrice720P, 1e-12)
}

func TestAC94SeedanceLegacyVideoPriceMissingVersusExplicitZero(t *testing.T) {
	const model = "seedance-2.0-720"
	zero := 0.0
	for _, tt := range []struct {
		name  string
		price *float64
	}{
		{"missing group price", nil},
		{"explicit zero group price", &zero},
	} {
		t.Run(tt.name, func(t *testing.T) {
			account := seedaceAccountForTest(404, "https://seedace.example/v1", "seedace-key")
			usageRepo := &seedaceUsageLogRepoStub{}
			groupID := int64(8)
			group := &Group{ID: groupID, Platform: PlatformSeedace, RateMultiplier: 2, VideoPrice720P: tt.price}
			settings := NewSettingService(&settingUpdateRepoStub{values: map[string]string{SettingKeySalesPricingResolverEnabled: "false"}}, nil)
			svc := &SeedaceVideoService{accountRepo: &seedaceAccountRepoStub{list: []Account{account}}, usageLogRepo: usageRepo, usageBillingRepo: &seedaceBillingRepoStub{}, billingService: NewBillingService(&config.Config{}, nil), modelPricingResolver: &ModelPricingResolver{}, settingService: settings, billingCacheService: NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{}, nil), deferredService: NewDeferredService(nil, nil, time.Second), httpUpstream: &seedaceUpstreamStub{}}

			_, err := svc.Create(context.Background(), SeedaceVideoCreateInput{APIKey: &APIKey{ID: 23, User: &User{ID: 34}, GroupID: &groupID, Group: group}, Body: []byte(`{"model":"` + model + `","duration":4}`)})
			if tt.price == nil {
				// Missing price fails closed: no Grok or image default is borrowed and nothing is billed.
				require.ErrorContains(t, err, "seedace legacy video pricing is not configured")
				require.Nil(t, usageRepo.lastLog)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, usageRepo.lastLog, "usage must be recorded so the explicit zero charge is observable")
			require.Zero(t, usageRepo.lastLog.TotalCost)
			require.Zero(t, usageRepo.lastLog.ActualCost)
		})
	}
}

func TestAC94ReloadedGroupPriceFeedsSeedanceCharge(t *testing.T) {
	groupID := int64(78)
	const keyValue = "k-ac94-charge"
	oldPrice, newPrice := 0.01, 0.02
	currentPrice := newPrice

	cache := &authCacheStub{}
	repo := &authRepoStub{
		listKeysByGroupID: func(ctx context.Context, gid int64) ([]string, error) {
			require.Equal(t, groupID, gid)
			return []string{keyValue}, nil
		},
		getByKeyForAuth: func(ctx context.Context, key string) (*APIKey, error) {
			price := currentPrice
			return &APIKey{
				ID: 25, Key: key, Status: StatusActive, UserID: 36, GroupID: &groupID,
				User:  &User{ID: 36, Status: StatusActive, Role: RoleUser, Balance: 10, Concurrency: 3},
				Group: &Group{ID: groupID, Platform: PlatformSeedace, Status: StatusActive, RateMultiplier: 2, VideoPrice720P: &price},
			}, nil
		},
	}
	cfg := &config.Config{APIKeyAuth: config.APIKeyAuthCacheConfig{L2TTLSeconds: 60, NegativeTTLSeconds: 30}}
	svc := NewAPIKeyService(repo, nil, nil, nil, nil, cache, cfg)

	stalePrice := oldPrice
	cache.getAuthCache = func(ctx context.Context, key string) (*APIKeyAuthCacheEntry, error) {
		return &APIKeyAuthCacheEntry{Snapshot: &APIKeyAuthSnapshot{
			Version: apiKeyAuthSnapshotVersion, APIKeyID: 25, UserID: 36, GroupID: &groupID, Status: StatusActive,
			User:  APIKeyAuthUserSnapshot{ID: 36, Status: StatusActive, Role: RoleUser, Balance: 10, Concurrency: 3},
			Group: &APIKeyAuthGroupSnapshot{ID: groupID, Name: "g", Platform: PlatformSeedace, Status: StatusActive, RateMultiplier: 2, VideoPrice720P: &stalePrice},
		}}, nil
	}
	stale, err := svc.GetByKey(context.Background(), keyValue)
	require.NoError(t, err)
	require.NotNil(t, stale.Group.VideoPrice720P)
	require.InDelta(t, oldPrice, *stale.Group.VideoPrice720P, 1e-12)

	// Admin raises the group price and the group invalidation drops the cached entry.
	currentPrice = newPrice
	svc.InvalidateAuthCacheByGroupID(context.Background(), groupID)
	require.Contains(t, cache.deleteAuthKeys, svc.authCacheKey(keyValue))
	cache.getAuthCache = nil
	reloaded, err := svc.GetByKey(context.Background(), keyValue)
	require.NoError(t, err)
	require.NotNil(t, reloaded.Group.VideoPrice720P)
	require.InDelta(t, newPrice, *reloaded.Group.VideoPrice720P, 1e-12)

	// Charge the reloaded key through the legacy Seedance 720P path (sales resolver off).
	account := seedaceAccountForTest(405, "https://seedace.example/v1", "seedace-key")
	usageRepo := &seedaceUsageLogRepoStub{}
	billingRepo := &openAIRecordUsageBillingRepoStub{}
	settings := NewSettingService(&settingUpdateRepoStub{values: map[string]string{SettingKeySalesPricingResolverEnabled: "false"}}, nil)
	billingCache := NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{}, nil)
	t.Cleanup(billingCache.Stop)
	seedance := &SeedaceVideoService{accountRepo: &seedaceAccountRepoStub{list: []Account{account}}, usageLogRepo: usageRepo, usageBillingRepo: billingRepo, billingService: NewBillingService(&config.Config{}, nil), modelPricingResolver: &ModelPricingResolver{}, settingService: settings, billingCacheService: billingCache, deferredService: NewDeferredService(nil, nil, time.Second), httpUpstream: &seedaceUpstreamStub{}}

	_, err = seedance.Create(context.Background(), SeedaceVideoCreateInput{APIKey: reloaded, Body: []byte(`{"model":"seedance-2.0-720","duration":4}`)})
	require.NoError(t, err)
	require.Equal(t, 1, usageRepo.bestEffortCalls)
	require.NotNil(t, usageRepo.lastLog)

	// Hand-written oracle, not computed by billing code: 4 s x 0.02 USD/s = 0.08 total, x rate 2 = 0.16 actual.
	require.InDelta(t, 0.08, usageRepo.lastLog.TotalCost, 1e-12)
	require.InDelta(t, 0.16, usageRepo.lastLog.ActualCost, 1e-12)
	require.Equal(t, 1, billingRepo.calls)
	require.NotNil(t, billingRepo.lastCmd)
	require.InDelta(t, 0.16, billingRepo.lastCmd.BalanceCost, 1e-12)
}
