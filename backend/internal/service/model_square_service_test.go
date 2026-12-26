package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	gocache "github.com/patrickmn/go-cache"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

type modelSquareGroupRepoStub struct {
	GroupRepository
	groups []Group
	byID   map[int64]Group
}

func (s *modelSquareGroupRepoStub) ListActive(context.Context) ([]Group, error) {
	return append([]Group(nil), s.groups...), nil
}

func (s *modelSquareGroupRepoStub) GetByIDLite(_ context.Context, id int64) (*Group, error) {
	if group, ok := s.byID[id]; ok {
		return &group, nil
	}
	for _, group := range s.groups {
		if group.ID == id {
			return &group, nil
		}
	}
	return nil, ErrGroupNotFound
}

type modelSquareSubscriptionRepoStub struct {
	UserSubscriptionRepository
	byUser map[int64][]UserSubscription
}

func (s *modelSquareSubscriptionRepoStub) ListActiveByUserID(_ context.Context, userID int64) ([]UserSubscription, error) {
	var active []UserSubscription
	for _, sub := range s.byUser[userID] {
		if sub.IsActive() {
			active = append(active, sub)
		}
	}
	return active, nil
}

type modelSquareAccountRepoStub struct {
	AccountRepository
	byGroup map[int64][]*Account
}

func (s *modelSquareAccountRepoStub) ListCatalogEligibleByGroupIDs(_ context.Context, ids []int64) (map[int64][]*Account, error) {
	result := make(map[int64][]*Account, len(ids))
	for _, id := range ids {
		result[id] = append([]*Account(nil), s.byGroup[id]...)
	}
	return result, nil
}

type modelSquareUserRepoStub struct {
	UserRepository
	user *User
}

func (s *modelSquareUserRepoStub) GetByID(context.Context, int64) (*User, error) {
	return s.user, nil
}

type modelSquareRateRepoStub struct {
	UserGroupRateRepository
	rates map[int64]float64
}

func (s *modelSquareRateRepoStub) GetByUserID(context.Context, int64) (map[int64]float64, error) {
	return s.rates, nil
}

type modelSquareCatalogStub struct{ snapshot ModelCatalogSnapshot }

func (s modelSquareCatalogStub) SnapshotForPlatform(string) (ModelCatalogSnapshot, error) {
	return s.snapshot, nil
}

type modelSquarePlatformCatalogStub struct {
	snapshots map[string]ModelCatalogSnapshot
	errors    map[string]error
}

func (s modelSquarePlatformCatalogStub) SnapshotForPlatform(platform string) (ModelCatalogSnapshot, error) {
	if err := s.errors[platform]; err != nil {
		return ModelCatalogSnapshot{}, err
	}
	return s.snapshots[platform], nil
}

func newModelSquareServiceForTest() *ModelSquareService {
	group := Group{ID: 10, Name: "OpenAI", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1.2, SortOrder: 1}
	account := &Account{ID: 20, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}
	billing := NewBillingService(&config.Config{}, nil)
	return &ModelSquareService{
		groups:        &modelSquareGroupRepoStub{groups: []Group{group}},
		accounts:      &modelSquareAccountRepoStub{byGroup: map[int64][]*Account{10: {account}}},
		users:         &modelSquareUserRepoStub{user: &User{ID: 1}},
		subscriptions: &modelSquareSubscriptionRepoStub{},
		rates:         &modelSquareRateRepoStub{rates: map[int64]float64{10: 1.1}},
		catalog: modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{
			Provider: "openai", Checksum: "v1", UpdatedAt: time.Date(2026, 7, 26, 0, 0, 0, 0, time.UTC),
			Models: []string{"gpt-5.4", "gpt-5.5"},
		}},
		resolver: NewModelPricingResolver(nil, billing), cursorSecret: []byte("test-secret"),
		cache: gocache.New(modelSquareCacheTTL, 0),
	}
}

func TestModelSquareListsVisibleGroupsAndUsesEffectiveMultiplier(t *testing.T) {
	svc := newModelSquareServiceForTest()
	result, err := svc.ListGroups(context.Background(), 1, "")
	require.NoError(t, err)
	require.Len(t, result.Groups, 1)
	require.Equal(t, "1.2000", result.Groups[0].DefaultMultiplier)
	require.Equal(t, "1.1000", result.Groups[0].EffectiveMultiplier)
	require.True(t, result.Groups[0].HasCustomMultiplier)
	require.Equal(t, 2, result.Groups[0].ModelCount)
}

func TestModelSquareGroupResponseIncludesVideoMultiplierContract(t *testing.T) {
	svc := newModelSquareServiceForTest()
	groups, ok := svc.groups.(*modelSquareGroupRepoStub)
	require.True(t, ok)
	for _, tc := range []struct {
		enabled bool
		rate    float64
	}{{false, 0}, {true, 0.375}, {true, -1}} {
		groups.groups[0].VideoRateIndependent = tc.enabled
		groups.groups[0].VideoRateMultiplier = tc.rate
		result, err := svc.ListGroups(context.Background(), 1, "")
		require.NoError(t, err)
		payload, err := json.Marshal(result)
		require.NoError(t, err)
		var response struct {
			Groups []map[string]any `json:"groups"`
		}
		require.NoError(t, json.Unmarshal(payload, &response))
		require.Len(t, response.Groups, 1)
		require.Equal(t, tc.enabled, response.Groups[0]["video_rate_independent"])
		require.Equal(t, tc.rate, response.Groups[0]["video_rate_multiplier"])
	}
}

func TestModelSquareUsesPublicModelRestrictionBeforeAccountMapping(t *testing.T) {
	svc := newModelSquareServiceForTest()
	accounts, ok := svc.accounts.(*modelSquareAccountRepoStub)
	require.True(t, ok)
	accounts.byGroup[10][0].Credentials = map[string]any{"model_mapping": map[string]any{"gpt-5.4": "gpt-5.4"}}
	result, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 10})
	require.NoError(t, err)
	require.Len(t, result.Items, 1)
	require.Equal(t, "gpt-5.4", result.Items[0].Name)
}

func TestModelSquarePrioritizesAccountModelRestrictionList(t *testing.T) {
	svc := newModelSquareServiceForTest()
	accounts, ok := svc.accounts.(*modelSquareAccountRepoStub)
	require.True(t, ok)
	accounts.byGroup[10][0].Credentials = map[string]any{"model_mapping": map[string]any{"gpt-5.4": "gpt-5.4"}}

	result, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 10})
	require.NoError(t, err)
	require.Len(t, result.Items, 1)
	require.Equal(t, "gpt-5.4", result.Items[0].Name)
}

func TestModelSquareListsForwardedAccountMappingSource(t *testing.T) {
	svc := newModelSquareServiceForTest()
	accounts, ok := svc.accounts.(*modelSquareAccountRepoStub)
	require.True(t, ok)
	accounts.byGroup[10][0].Credentials = map[string]any{"model_mapping": map[string]any{
		"gpt-5.4": "gpt-5.4",
		"gpt-5.5": "provider-gpt-5.5",
	}}

	result, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, []string{"gpt-5.4", "gpt-5.5"}, []string{result.Items[0].Name, result.Items[1].Name})
}

func TestModelSquareRestrictionListDoesNotExpandFromUnrestrictedSibling(t *testing.T) {
	svc := newModelSquareServiceForTest()
	accounts, ok := svc.accounts.(*modelSquareAccountRepoStub)
	require.True(t, ok)
	accounts.byGroup[10] = append(accounts.byGroup[10], &Account{
		ID: 21, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
	})
	accounts.byGroup[10][0].Credentials = map[string]any{"model_mapping": map[string]any{"gpt-5.4": "gpt-5.4"}}

	result, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 10})
	require.NoError(t, err)
	require.Len(t, result.Items, 1)
	require.Equal(t, "gpt-5.4", result.Items[0].Name)
}

func TestModelSquareExactRestrictionTakesPriorityOverWildcardMapping(t *testing.T) {
	svc := newModelSquareServiceForTest()
	accounts, ok := svc.accounts.(*modelSquareAccountRepoStub)
	require.True(t, ok)
	accounts.byGroup[10][0].Credentials = map[string]any{"model_mapping": map[string]any{
		"*":       "provider-gpt-5.4",
		"gpt-5.4": "gpt-5.4",
	}}

	result, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 10})
	require.NoError(t, err)
	require.Len(t, result.Items, 1)
	require.Equal(t, "gpt-5.4", result.Items[0].Name)
}

func TestModelSquareListGroupsEmptyArray(t *testing.T) {
	svc := newModelSquareServiceForTest()
	svc.groups = &modelSquareGroupRepoStub{}
	result, err := svc.ListGroups(context.Background(), 1, "")
	require.NoError(t, err)
	require.NotNil(t, result.Groups)
	require.Empty(t, result.Groups)
	payload, err := json.Marshal(result)
	require.NoError(t, err)
	require.Contains(t, string(payload), `"groups":[]`)
}

func TestModelSquareListModelsEmptyArray(t *testing.T) {
	svc := newModelSquareServiceForTest()
	cursor, err := svc.encodeCursor(modelSquareCursor{GroupID: 10, Offset: 2, Checksum: "v1"})
	require.NoError(t, err)
	emptyGroup := newModelSquareServiceForTest()
	emptyGroup.accounts = &modelSquareAccountRepoStub{}
	for _, tc := range []struct {
		name  string
		svc   *ModelSquareService
		query ModelSquareModelsQuery
	}{
		{"no eligible accounts", emptyGroup, ModelSquareModelsQuery{}},
		{"no search matches", svc, ModelSquareModelsQuery{Search: "no-match"}},
		{"cursor at end", svc, ModelSquareModelsQuery{Cursor: cursor}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := tc.svc.ListModels(context.Background(), 1, 10, tc.query)
			require.NoError(t, err)
			require.NotNil(t, result.Items)
			require.Empty(t, result.Items)
			require.Nil(t, result.NextCursor)
			payload, err := json.Marshal(result)
			require.NoError(t, err)
			require.Contains(t, string(payload), `"items":[]`)
		})
	}
}

func TestModelSquareSignedCursorPaginationAndCatalogChange(t *testing.T) {
	svc := newModelSquareServiceForTest()
	first, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 1})
	require.NoError(t, err)
	require.Len(t, first.Items, 1)
	require.Equal(t, "system", first.Items[0].PricingSource)
	require.NotNil(t, first.NextCursor)
	require.Equal(t, "2.75000000", first.Items[0].Prices.Input.MultiplierPrice.StringFixed(8))

	second, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 1, Cursor: *first.NextCursor})
	require.NoError(t, err)
	require.Len(t, second.Items, 1)
	require.NotEqual(t, first.Items[0].Name, second.Items[0].Name)

	_, err = svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 1, Cursor: *first.NextCursor + "x"})
	require.ErrorIs(t, err, ErrModelSquareInvalidCursor)

	changedAt := first.CatalogUpdatedAt.Add(time.Second)
	_, err = svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 1, CatalogUpdatedAt: &changedAt})
	require.ErrorIs(t, err, ErrModelSquareCatalogChanged)
}

func TestModelSquareOnlyListsPublicGroupsAndKeepsCatalogFailureVisible(t *testing.T) {
	svc := newModelSquareServiceForTest()
	groups, ok := svc.groups.(*modelSquareGroupRepoStub)
	require.True(t, ok)
	accounts, ok := svc.accounts.(*modelSquareAccountRepoStub)
	require.True(t, ok)
	public := groups.groups[0]
	exclusive := public
	exclusive.ID = 11
	exclusive.Name = "Exclusive"
	exclusive.IsExclusive = true
	unsupported := public
	unsupported.ID = 12
	unsupported.Name = "Unsupported"
	unsupported.Platform = "unsupported"
	groups.groups = []Group{public, exclusive, unsupported}
	accounts.byGroup[12] = accounts.byGroup[10]
	catalog, ok := svc.catalog.(modelSquareCatalogStub)
	require.True(t, ok)
	baseSnapshot := catalog.snapshot
	svc.catalog = modelSquarePlatformCatalogStub{
		snapshots: map[string]ModelCatalogSnapshot{PlatformOpenAI: baseSnapshot},
		errors:    map[string]error{"unsupported": errors.New("unsupported platform")},
	}

	result, err := svc.ListGroups(context.Background(), 1, "")
	require.NoError(t, err)
	require.Len(t, result.Groups, 2)
	require.Equal(t, public.ID, result.Groups[0].ID)
	require.Equal(t, unsupported.ID, result.Groups[1].ID)
	require.Zero(t, result.Groups[1].ModelCount)
}

func TestModelSquareIncludesActiveSubscriptionGroupsAndRechecksVisibilityBeforeCache(t *testing.T) {
	ctx := context.Background()
	svc := newModelSquareServiceForTest()
	groups := svc.groups.(*modelSquareGroupRepoStub)
	accounts := svc.accounts.(*modelSquareAccountRepoStub)
	public := groups.groups[0]
	exclusive := Group{ID: 11, Name: "Exclusive", Platform: PlatformOpenAI, Status: StatusActive, IsExclusive: true, SubscriptionType: SubscriptionTypeSubscription, RateMultiplier: 1.5, SortOrder: 2}
	groups.groups = append(groups.groups, exclusive)
	accounts.byGroup[exclusive.ID] = accounts.byGroup[public.ID]
	sub := UserSubscription{GroupID: exclusive.ID, Status: SubscriptionStatusActive, ExpiresAt: time.Now().Add(time.Hour)}
	subs := svc.subscriptions.(*modelSquareSubscriptionRepoStub)
	subs.byUser = map[int64][]UserSubscription{1: {sub}}

	result, err := svc.ListGroups(ctx, 1, "")
	require.NoError(t, err)
	require.Len(t, result.Groups, 2)
	require.Equal(t, public.ID, result.Groups[0].ID)
	require.Equal(t, exclusive.ID, result.Groups[1].ID)
	require.Equal(t, SubscriptionTypeSubscription, result.Groups[1].SubscriptionType)
	require.Equal(t, 2, result.Groups[1].ModelCount)

	models, err := svc.ListModels(ctx, 1, exclusive.ID, ModelSquareModelsQuery{})
	require.NoError(t, err)
	require.Len(t, models.Items, 2)
	other, err := svc.ListGroups(ctx, 2, "")
	require.NoError(t, err)
	require.Len(t, other.Groups, 1)
	require.Equal(t, public.ID, other.Groups[0].ID)
	_, err = svc.ListModels(ctx, 2, exclusive.ID, ModelSquareModelsQuery{})
	require.ErrorIs(t, err, ErrModelSquareGroupNotVisible)

	svc.users.(*modelSquareUserRepoStub).user.RestrictPublicGroups = true
	result, err = svc.ListGroups(ctx, 1, "")
	require.NoError(t, err)
	require.Len(t, result.Groups, 1, "restriction hides public groups without an explicit grant, but not subscriptions")
	require.Equal(t, exclusive.ID, result.Groups[0].ID)
	svc.users.(*modelSquareUserRepoStub).user.AllowedGroups = []int64{public.ID}
	result, err = svc.ListGroups(ctx, 1, "")
	require.NoError(t, err)
	require.Len(t, result.Groups, 2)

	subs.byUser[1][0].ExpiresAt = time.Now().Add(-time.Hour)
	_, err = svc.ListModels(ctx, 1, exclusive.ID, ModelSquareModelsQuery{})
	require.ErrorIs(t, err, ErrModelSquareGroupNotVisible, "a cached model list must not survive loss of authorization")
}

func TestModelSquareVerifiesSubscriptionGroupsMissingFromActiveList(t *testing.T) {
	svc := newModelSquareServiceForTest()
	groups := svc.groups.(*modelSquareGroupRepoStub)
	exclusive := Group{ID: 11, Name: "Subscription", Platform: PlatformOpenAI, Status: StatusActive, IsExclusive: true, SortOrder: 2}
	disabled := Group{ID: 12, Status: StatusDisabled, IsExclusive: true}
	expired := Group{ID: 13, Status: StatusActive, IsExclusive: true}
	groups.groups = append(groups.groups, expired)
	groups.byID = map[int64]Group{11: exclusive, 12: disabled}
	now := time.Now()
	svc.subscriptions.(*modelSquareSubscriptionRepoStub).byUser = map[int64][]UserSubscription{1: {
		{GroupID: 11, Status: SubscriptionStatusActive, ExpiresAt: now.Add(time.Hour)},
		{GroupID: 12, Status: SubscriptionStatusActive, ExpiresAt: now.Add(time.Hour)},
		{GroupID: 13, Status: SubscriptionStatusActive, ExpiresAt: now.Add(-time.Hour)},
		{GroupID: 14, Status: SubscriptionStatusActive, ExpiresAt: now.Add(time.Hour)}, // missing or soft-deleted
	}}

	result, err := svc.ListGroups(context.Background(), 1, "")
	require.NoError(t, err)
	require.Len(t, result.Groups, 2)
	require.Equal(t, int64(10), result.Groups[0].ID)
	require.Equal(t, exclusive.ID, result.Groups[1].ID)
}

func TestModelSquareSubscriptionGroupModelPriceWinsOverImageFallback(t *testing.T) {
	ctx := context.Background()
	svc := newModelSquareServiceForTest()
	groups := svc.groups.(*modelSquareGroupRepoStub)
	accounts := svc.accounts.(*modelSquareAccountRepoStub)
	fallback1K, fallback2K, fallback4K := 0.05, 0.075, 0.15
	group := Group{
		ID: 11, Name: "Images", Platform: PlatformOpenAI, Status: StatusActive, IsExclusive: true,
		SubscriptionType: SubscriptionTypeSubscription, RateMultiplier: 1.5,
		ImagePrice1K: &fallback1K, ImagePrice2K: &fallback2K, ImagePrice4K: &fallback4K,
	}
	groups.groups = append(groups.groups, group)
	accounts.byGroup[group.ID] = accounts.byGroup[10]
	svc.subscriptions.(*modelSquareSubscriptionRepoStub).byUser = map[int64][]UserSubscription{1: {
		{GroupID: group.ID, Status: SubscriptionStatusActive, ExpiresAt: time.Now().Add(time.Hour)},
	}}

	fixed, free := 0.20, 0.0
	channel := Channel{ID: 30, Status: StatusActive, GroupIDs: []int64{group.ID}, ModelPricing: []ChannelModelPricing{
		{Platform: PlatformOpenAI, Models: []string{"gpt-image-1"}, BillingMode: BillingModeImage, PerRequestPrice: &fixed},
		{Platform: PlatformOpenAI, Models: []string{"gpt-image-free"}, BillingMode: BillingModePerRequest, PerRequestPrice: &free},
	}}
	svc.channels = NewChannelService(nil, nil, nil, nil)
	svc.channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{group.ID: PlatformOpenAI}))
	svc.resolver = NewModelPricingResolver(svc.channels, NewBillingService(&config.Config{}, nil), groups)
	svc.catalog = modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{
		Provider: "openai", Checksum: "image-pricing", Models: []string{"gpt-image-1", "gpt-image-2", "gpt-image-free", "gpt-5.4"},
	}}

	result, err := svc.ListModels(ctx, 1, group.ID, ModelSquareModelsQuery{})
	require.NoError(t, err)
	items := make(map[string]ModelSquareModelItem, len(result.Items))
	for _, item := range result.Items {
		items[item.Name] = item
	}
	require.Len(t, items, 4)
	model := items["gpt-image-1"]
	require.Equal(t, BillingModeImage, model.BillingMode)
	require.Equal(t, "channel", model.PricingSource)
	require.NotNil(t, model.Prices.PerRequest)
	require.Equal(t, "0.20000000", model.Prices.PerRequest.Original.StringFixed(8))
	require.Equal(t, "0.30000000", model.Prices.PerRequest.MultiplierPrice.StringFixed(8))
	require.Empty(t, model.Tiers, "the exact model price must not be replaced by group fallback tiers")

	freeModel := items["gpt-image-free"]
	require.Equal(t, BillingModePerRequest, freeModel.BillingMode)
	require.NotNil(t, freeModel.Prices.PerRequest)
	require.True(t, freeModel.Prices.PerRequest.MultiplierPrice.IsZero())
	require.Empty(t, freeModel.Tiers)

	fallback := items["gpt-image-2"]
	require.Equal(t, BillingModeImage, fallback.BillingMode)
	require.Equal(t, "system", fallback.PricingSource)
	require.Nil(t, fallback.Prices.PerRequest)
	require.Len(t, fallback.Tiers, 3)
	for i, want := range []struct{ label, base, effective string }{
		{"1K", "0.05000000", "0.07500000"},
		{"2K", "0.07500000", "0.11250000"},
		{"4K", "0.15000000", "0.22500000"},
	} {
		tier := fallback.Tiers[i]
		require.Equal(t, want.label, tier.TierLabel)
		require.NotNil(t, tier.PerRequest)
		require.Equal(t, want.base, tier.PerRequest.Original.StringFixed(8))
		require.Equal(t, want.effective, tier.PerRequest.MultiplierPrice.StringFixed(8))
	}
	require.Equal(t, BillingModeToken, items["gpt-5.4"].BillingMode)
}

func TestModelSquareSubscriptionOwnModelPricesAndIndependentImageRate(t *testing.T) {
	svc := newModelSquareServiceForTest()
	groups := svc.groups.(*modelSquareGroupRepoStub)
	accounts := svc.accounts.(*modelSquareAccountRepoStub)
	oneK, twoK, fourK := 0.05, 0.075, 0.15
	group := Group{
		ID: 11, Name: "Images", Platform: PlatformOpenAI, Status: StatusActive, IsExclusive: true,
		SubscriptionType: SubscriptionTypeSubscription, RateMultiplier: 1.5,
		ImageRateIndependent: true, ImageRateMultiplier: 2,
		ImagePrice1K: &oneK, ImagePrice2K: &twoK, ImagePrice4K: &fourK,
		ModelPricing: map[string]GroupModelPricing{
			"gpt-image-2":    {Input: "0.000001", Output: "0.000002"},
			"GPT-IMAGE-FREE": {Input: "0", Output: "0", CacheRead: "0"},
			"gpt-image-meta": {ReasoningEffortMultipliers: map[string]string{"low": "1.2"}},
		},
	}
	groups.groups = append(groups.groups, group)
	accounts.byGroup[group.ID] = accounts.byGroup[10]
	svc.subscriptions.(*modelSquareSubscriptionRepoStub).byUser = map[int64][]UserSubscription{1: {
		{GroupID: group.ID, Status: SubscriptionStatusActive, ExpiresAt: time.Now().Add(time.Hour)},
	}}
	fixed := 0.20
	channel := Channel{ID: 30, Status: StatusActive, GroupIDs: []int64{group.ID}, ModelPricing: []ChannelModelPricing{
		{Platform: PlatformOpenAI, Models: []string{"gpt-image-1"}, BillingMode: BillingModeImage, PerRequestPrice: &fixed},
		{Platform: PlatformOpenAI, Models: []string{"gpt-image-free"}, BillingMode: BillingModeImage}, // incomplete
	}}
	svc.channels = NewChannelService(nil, nil, nil, nil)
	svc.channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{group.ID: PlatformOpenAI}))
	svc.resolver = NewModelPricingResolver(svc.channels, NewBillingService(&config.Config{}, nil), groups)
	svc.catalog = modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{
		Provider: "openai", Checksum: "own-image-pricing",
		Models: []string{"gpt-image-1", "gpt-image-2", "gpt-image-free", "gpt-image-3", "gpt-image-meta", "gpt-5.4"},
	}}

	result, err := svc.ListModels(context.Background(), 1, group.ID, ModelSquareModelsQuery{})
	require.NoError(t, err)
	require.Equal(t, "1.5000", result.EffectiveMultiplier)
	items := make(map[string]ModelSquareModelItem, len(result.Items))
	for _, item := range result.Items {
		items[item.Name] = item
	}
	assertPrice := func(t *testing.T, price *DecimalUnitPrice, base, effective string) {
		t.Helper()
		require.NotNil(t, price)
		require.Equal(t, base, price.Original.StringFixed(8))
		require.Equal(t, effective, price.MultiplierPrice.StringFixed(8))
	}
	t.Run("group token prices without channel", func(t *testing.T) {
		item := items["gpt-image-2"]
		require.Equal(t, BillingModeToken, item.BillingMode)
		require.Equal(t, PricingSourceMixed, item.PricingSource)
		require.Empty(t, item.Tiers)
		require.Nil(t, item.Prices.PerRequest)
		assertPrice(t, item.Prices.Input, "1.00000000", "2.00000000")
		assertPrice(t, item.Prices.Output, "2.00000000", "4.00000000")
	})
	t.Run("explicit group zero with incomplete channel", func(t *testing.T) {
		item := items["gpt-image-free"]
		require.Equal(t, BillingModeToken, item.BillingMode)
		require.Equal(t, PricingSourceMixed, item.PricingSource)
		require.Empty(t, item.Tiers)
		require.Nil(t, item.Prices.PerRequest)
		for _, price := range []*DecimalUnitPrice{item.Prices.Input, item.Prices.Output, item.Prices.CacheRead} {
			require.NotNil(t, price)
			require.True(t, price.Original.IsZero())
			require.True(t, price.MultiplierPrice.IsZero())
		}
	})
	for _, name := range []string{"gpt-image-3", "gpt-image-meta"} {
		t.Run("fallback "+name, func(t *testing.T) {
			item := items[name]
			require.Equal(t, BillingModeImage, item.BillingMode)
			require.Len(t, item.Tiers, 3)
			for i, want := range []struct{ label, base, effective string }{
				{"1K", "0.05000000", "0.10000000"},
				{"2K", "0.07500000", "0.15000000"},
				{"4K", "0.15000000", "0.30000000"},
			} {
				require.Equal(t, want.label, item.Tiers[i].TierLabel)
				assertPrice(t, item.Tiers[i].PerRequest, want.base, want.effective)
			}
		})
	}
	t.Run("channel fixed image price", func(t *testing.T) {
		item := items["gpt-image-1"]
		require.Equal(t, BillingModeImage, item.BillingMode)
		require.Empty(t, item.Tiers)
		assertPrice(t, item.Prices.PerRequest, "0.20000000", "0.40000000")
	})
	t.Run("text retains ordinary multiplier", func(t *testing.T) {
		item := items["gpt-5.4"]
		require.Equal(t, BillingModeToken, item.BillingMode)
		assertPrice(t, item.Prices.Input, "2.50000000", "3.75000000")
	})
}

func TestModelSquareImageGroupOverrideDoesNotMutateCatalog(t *testing.T) {
	svc := newModelSquareServiceForTest()
	group := &Group{ModelPricing: map[string]GroupModelPricing{
		"gpt-image-2": {Input: "0", Output: "0.000002"},
	}}
	catalog := &ResolvedPricing{
		Mode: BillingModeToken, Source: PricingSourceLiteLLM,
		BasePricing: &ModelPricing{
			InputPricePerToken: 3e-6, CacheReadPricePerToken: 1e-6,
			Presence: &ModelPricingPresence{Input: true, CacheRead: true},
		},
	}
	display := svc.modelSquareImagePricing(group, "gpt-image-2", catalog, nil)
	require.Zero(t, display.BasePricing.InputPricePerToken)
	require.True(t, display.BasePricing.Presence.Input)
	require.Equal(t, 2e-6, display.BasePricing.OutputPricePerToken)
	require.True(t, display.BasePricing.Presence.Output)
	require.Equal(t, 1e-6, display.BasePricing.CacheReadPricePerToken)
	require.Equal(t, PricingSourceLiteLLM, catalog.Source)
	require.Equal(t, 3e-6, catalog.BasePricing.InputPricePerToken)
	require.Zero(t, catalog.BasePricing.OutputPricePerToken)
	require.False(t, catalog.BasePricing.Presence.Output)
}

func TestModelSquareCustomerResponseDoesNotExposeInternalRoutingFields(t *testing.T) {
	svc := newModelSquareServiceForTest()
	result, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 10})
	require.NoError(t, err)
	payload, err := json.Marshal(result)
	require.NoError(t, err)
	for _, forbidden := range []string{"channel_id", "account_id", "wallet_id", "upstream_model", "price_version_id", "credentials"} {
		require.NotContains(t, string(payload), forbidden)
	}
	require.NotContains(t, string(payload), `"fast":`)
	require.NotContains(t, string(payload), `"billing_mode":{"`)
}

func TestChannelPricingCompleteRequiresFullTokenPrice(t *testing.T) {
	input, output := 1e-6, 2e-6
	require.False(t, IsCompleteChannelSalesPricing(ChannelModelPricing{BillingMode: BillingModeToken, InputPrice: &input}))
	require.True(t, IsCompleteChannelSalesPricing(ChannelModelPricing{BillingMode: BillingModeToken, InputPrice: &input, OutputPrice: &output}))
	require.False(t, IsCompleteChannelSalesPricing(ChannelModelPricing{BillingMode: BillingModeToken, Intervals: []PricingInterval{{InputPrice: &input}}}))
	require.True(t, IsCompleteChannelSalesPricing(ChannelModelPricing{BillingMode: BillingModeToken, Intervals: []PricingInterval{{InputPrice: &input, OutputPrice: &output}}}))
}

func newVideoModelSquareForTest(t *testing.T, platform string, prices ...ChannelModelPricing) (*ModelSquareService, *Group, *BillingService) {
	t.Helper()
	svc := newModelSquareServiceForTest()
	groups, ok := svc.groups.(*modelSquareGroupRepoStub)
	require.True(t, ok)
	group := &groups.groups[0]
	group.Platform = platform
	group.ImageRateIndependent, group.ImageRateMultiplier = true, 9
	group.PeakRateEnabled, group.PeakRateMultiplier = true, 10
	group.PeakStart, group.PeakEnd = "11:00", "13:00"
	group.ProfitControlEnabled = true
	accounts, ok := svc.accounts.(*modelSquareAccountRepoStub)
	require.True(t, ok)
	accounts.byGroup[group.ID][0].Platform = platform
	var models []string
	for i := range prices {
		prices[i].Platform = platform
		models = append(models, prices[i].Models...)
	}
	channel := Channel{ID: 30, Status: StatusActive, GroupIDs: []int64{group.ID}, ModelPricing: prices}
	svc.channels = NewChannelService(nil, nil, nil, nil)
	svc.channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{group.ID: platform}))
	billing := NewBillingService(&config.Config{}, nil)
	svc.resolver = NewModelPricingResolver(svc.channels, billing, groups)
	svc.catalog = modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{Provider: platform, Checksum: "video", Models: models}}
	return svc, group, billing
}

func TestModelSquareVideoPricesMatchGrokBilling(t *testing.T) {
	ctx := context.Background()
	peak := time.Date(2026, 12, 25, 12, 0, 0, 0, timezone.Location())
	base, low, medium, high, image := 0.02, 0.03, 0.04, 0.06, 0.15
	const model, tierModel = "grok-imagine-video", "grok-imagine-video-1.5"
	for _, mode := range []BillingMode{BillingModeVideo, BillingModePerSecond} {
		svc, group, billing := newVideoModelSquareForTest(t, PlatformGrok,
			ChannelModelPricing{Models: []string{model}, BillingMode: mode, PerRequestPrice: &base},
			ChannelModelPricing{Models: []string{tierModel}, BillingMode: mode, Intervals: []PricingInterval{
				{TierLabel: "480p", PerRequestPrice: &low},
				{TierLabel: "720p", PerRequestPrice: &medium, SortOrder: 1},
				{TierLabel: "1080p", PerRequestPrice: &high, SortOrder: 2},
			}},
			ChannelModelPricing{Models: []string{"grok-imagine-image"}, BillingMode: BillingModeImage, PerRequestPrice: &image},
		)
		// Video mode uses group resolution prices; per_second uses channel prices.
		if mode == BillingModeVideo {
			group.VideoModelPrices = map[string]map[string]float64{
				model:     {"720p": base},
				tierModel: {"480p": low, "720p": medium, "1080p": high},
			}
		}
		gateway := &OpenAIGatewayService{billingService: billing, resolver: svc.resolver}
		// Reuse the same service and UpdatedAt across cases to exercise cached results.
		for _, tc := range []struct {
			name       string
			on         bool
			rate, want float64
		}{
			{"independent", true, 0.5, 0.5},
			{"user override", false, 0.5, 1.1},
			{"free", true, 0, 0},
			{"negative", true, -2, 0},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				group.VideoRateIndependent, group.VideoRateMultiplier = tc.on, tc.rate
				result, err := svc.ListModels(ctx, 1, group.ID, ModelSquareModelsQuery{})
				require.NoError(t, err)
				require.Equal(t, "1.1000", result.EffectiveMultiplier)
				items := make(map[string]ModelSquareModelItem)
				for _, item := range result.Items {
					items[item.Name] = item
				}
				require.NotNil(t, items["grok-imagine-image"].Prices.PerRequest)
				require.Equal(t, "1.35000000", items["grok-imagine-image"].Prices.PerRequest.MultiplierPrice.StringFixed(8))
				key := &APIKey{GroupID: &group.ID, Group: group}
				textRate, imageRate := peakAwareMultipliers(key, 1.1, peak)
				require.Equal(t, 11.0, textRate)
				videoRate := resolveVideoRateMultiplier(key, 1.1)
				require.Equal(t, tc.want, videoRate)
				check := func(name, resolution string, unit float64, shown *DecimalUnitPrice) {
					t.Helper()
					require.NotNil(t, shown)
					require.Equal(t, PriceUnitPerSecond, shown.Unit)
					require.Equal(t, unit, shown.Original.InexactFloat64())
					for _, seconds := range []int{1, 5} {
						usage := &OpenAIForwardResult{VideoCount: 1, VideoResolution: resolution, VideoDurationSeconds: seconds}
						cost, err := gateway.calculateOpenAIRecordUsageCost(ctx, usage, key, []string{name}, textRate, imageRate, videoRate, UsageTokens{}, "", true)
						require.NoError(t, err)
						require.InDelta(t, unit*float64(seconds), cost.TotalCost, 1e-12)
						displayed := shown.MultiplierPrice.Mul(decimal.NewFromInt(int64(seconds)))
						require.Equal(t, displayed.StringFixed(8), decimal.NewFromFloat(cost.ActualCost).StringFixed(8), "%s %s %ds", name, resolution, seconds)
					}
				}
				check(model, "720p", base, items[model].Prices.PerSecond)
				tiers := items[tierModel].Tiers
				require.Len(t, tiers, 3)
				for i, label := range []string{"480p", "720p", "1080p"} {
					require.Equal(t, label, tiers[i].TierLabel)
					check(tierModel, label, []float64{low, medium, high}[i], tiers[i].PerRequest)
				}
			})
		}
	}
}

func TestModelSquareVideoPricesMatchSeedanceCreateCost(t *testing.T) {
	ctx := context.Background()
	// The local relay meters resolutions as distinct model names, not channel intervals.
	low, medium, high := 0.014, 0.028, 0.056
	svc, group, billing := newVideoModelSquareForTest(t, PlatformSeedace,
		ChannelModelPricing{Models: []string{"seedance-2.0-480"}, BillingMode: BillingModePerSecond, PerRequestPrice: &low},
		ChannelModelPricing{Models: []string{"seedance-2.0-720"}, BillingMode: BillingModePerSecond, PerRequestPrice: &medium},
		ChannelModelPricing{Models: []string{"seedance-2.0-1080"}, BillingMode: BillingModePerSecond, PerRequestPrice: &high})
	seedance := &SeedaceVideoService{billingService: billing, modelPricingResolver: svc.resolver, channelService: svc.channels}
	key := &APIKey{GroupID: &group.ID, Group: group}
	for _, tc := range []struct {
		name                              string
		enabled                           bool
		videoRate, groupRate, chargedRate float64
	}{
		{"group", false, 0.5, 1.2, 1.2},
		{"independent", true, 0.5, 1.2, 1.2},
		{"zero", true, 0, 1.2, 1.2},
		{"negative", true, -1, 1.2, 1.2},
		{"relay fallback", true, -1, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group.VideoRateIndependent, group.VideoRateMultiplier, group.RateMultiplier = tc.enabled, tc.videoRate, tc.groupRate
			result, err := svc.ListModels(ctx, 1, group.ID, ModelSquareModelsQuery{})
			require.NoError(t, err)
			require.Len(t, result.Items, 3)
			for _, item := range result.Items {
				shown := item.Prices.PerSecond
				require.NotNil(t, shown)
				cost, rate := seedance.createCost(ctx, key, seedaceVideoRequest{Model: item.Name, Duration: 4})
				require.Equal(t, tc.chargedRate, rate)
				require.Positive(t, cost.TotalCost)
				require.Equal(t, shown.MultiplierPrice.Mul(decimal.NewFromInt(4)).StringFixed(8), decimal.NewFromFloat(cost.ActualCost).StringFixed(8), item.Name)
			}
		})
	}
}

func TestModelSquareCacheKeyTracksVideoMultiplierSettings(t *testing.T) {
	group := &Group{ID: 3, Platform: PlatformOpenAI, VideoRateIndependent: true, VideoRateMultiplier: 0.5}
	first, err := modelSquareCacheKey(1, group, nil, nil, decimal.NewFromFloat(2), "catalog", nil)
	require.NoError(t, err)
	group.VideoRateMultiplier = 0.75
	second, err := modelSquareCacheKey(1, group, nil, nil, decimal.NewFromFloat(2), "catalog", nil)
	require.NoError(t, err)
	require.NotEqual(t, first, second)
	group.VideoRateIndependent = false
	third, err := modelSquareCacheKey(1, group, nil, nil, decimal.NewFromFloat(2), "catalog", nil)
	require.NoError(t, err)
	require.NotEqual(t, second, third)
}

func TestModelSquareCacheKeyTracksUserMultiplierAndCatalogVersion(t *testing.T) {
	svc := newModelSquareServiceForTest()
	first, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 10})
	require.NoError(t, err)
	second, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, first.Items, second.Items)
	require.Equal(t, uint64(1), svc.SnapshotMetrics().CacheMisses)
	require.Equal(t, uint64(1), svc.SnapshotMetrics().CacheHits)

	rates, ok := svc.rates.(*modelSquareRateRepoStub)
	require.True(t, ok)
	rates.rates[10] = 1.3
	changedMultiplier, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, "3.25000000", changedMultiplier.Items[0].Prices.Input.MultiplierPrice.StringFixed(8))
	require.Equal(t, uint64(2), svc.SnapshotMetrics().CacheMisses)

	catalog, ok := svc.catalog.(modelSquareCatalogStub)
	require.True(t, ok)
	updatedSnapshot := catalog.snapshot
	updatedSnapshot.Checksum = "v2"
	updatedSnapshot.UpdatedAt = updatedSnapshot.UpdatedAt.Add(time.Second)
	svc.catalog = modelSquareCatalogStub{snapshot: updatedSnapshot}
	_, err = svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, uint64(3), svc.SnapshotMetrics().CacheMisses)

	svc.InvalidateCache()
	_, err = svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, uint64(4), svc.SnapshotMetrics().CacheMisses)
	require.Equal(t, uint64(5), svc.SnapshotMetrics().Requests)
}

func TestModelSquareRoutabilityMatrixMatchesFastEligibilityBaseContract(t *testing.T) {
	future := time.Now().Add(time.Hour)
	tests := []struct {
		name    string
		group   Group
		account *Account
		want    bool
	}{
		{name: "active schedulable supported", group: Group{}, account: &Account{Status: StatusActive, Schedulable: true}, want: true},
		{name: "inactive", group: Group{}, account: &Account{Status: StatusDisabled, Schedulable: true}, want: false},
		{name: "manually unschedulable", group: Group{}, account: &Account{Status: StatusActive, Schedulable: false}, want: false},
		{name: "oauth required rejects api key", group: Group{RequireOAuthOnly: true}, account: &Account{Status: StatusActive, Schedulable: true, Type: AccountTypeAPIKey}, want: false},
		{name: "oauth required accepts oauth", group: Group{RequireOAuthOnly: true}, account: &Account{Status: StatusActive, Schedulable: true, Type: AccountTypeOAuth}, want: true},
		{name: "privacy required rejects unset", group: Group{RequirePrivacySet: true}, account: &Account{Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Extra: map[string]any{}}, want: false},
		{name: "privacy required accepts set", group: Group{Platform: PlatformOpenAI, RequirePrivacySet: true}, account: &Account{Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Extra: map[string]any{"privacy_mode": PrivacyModeTrainingOff}}, want: true},
		{name: "platform mismatch", group: Group{Platform: PlatformOpenAI}, account: &Account{Platform: PlatformAnthropic, Status: StatusActive, Schedulable: true}, want: false},
		{name: "mixed antigravity accepted", group: Group{Platform: PlatformAnthropic}, account: &Account{Platform: PlatformAntigravity, Status: StatusActive, Schedulable: true, Extra: map[string]any{"mixed_scheduling": true}, Credentials: map[string]any{"model_mapping": map[string]any{"gpt-public": "gpt-public"}}}, want: true},
		{name: "mixed antigravity disabled", group: Group{Platform: PlatformAnthropic}, account: &Account{Platform: PlatformAntigravity, Status: StatusActive, Schedulable: true}, want: false},
		{name: "unsupported model", group: Group{}, account: &Account{Status: StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": map[string]any{"other": "other"}}}, want: false},
		{name: "transient rate limit does not hide catalog model", group: Group{}, account: &Account{Status: StatusActive, Schedulable: true, RateLimitResetAt: &future}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, modelSquareAccountRoutable(&tt.group, tt.account, "gpt-public"))
			require.Equal(t, tt.want, modelRoutableForGroup(&tt.group, []*Account{tt.account}, "gpt-public"))
			require.Equal(t, tt.want, modelSquareFastAllowed(DefaultOpenAIFastPolicySettings(), &tt.group, []*Account{tt.account}, "gpt-public"))
		})
	}
}

func TestModelSquareUsesSystemCatalogAndAddsCompleteChannelModels(t *testing.T) {
	input, output := 3e-6, 6e-6
	customInput, customOutput := 9e-6, 12e-6
	incompleteInput := 5e-6
	pricing := NewPricingService(&config.Config{}, nil)
	pricing.pricingData = map[string]*LiteLLMModelPricing{
		"gpt-public": {
			InputCostPerToken: 2e-6, OutputCostPerToken: 4e-6,
			CacheReadInputTokenCost: 0.5e-6, CacheCreationInputTokenCost: 0.75e-6,
			InputCostPerTokenPriority: 4e-6, OutputCostPerTokenPriority: 8e-6,
			CacheReadInputTokenCostPriority: 1e-6, LiteLLMProvider: "openai", SupportsServiceTier: true,
		},
		"gpt-blocked":       {InputCostPerToken: 1e-6, OutputCostPerToken: 2e-6, LiteLLMProvider: "openai"},
		"incomplete-public": {InputCostPerToken: 5e-6, OutputCostPerToken: 10e-6, LiteLLMProvider: "openai"},
	}
	pricing.localHash = "matrix-v1"
	pricing.lastUpdated = time.Date(2026, 7, 28, 0, 0, 0, 0, time.UTC)
	channel := Channel{
		ID: 30, Name: "sales", Status: StatusActive, GroupIDs: []int64{10},
		ModelMapping: map[string]map[string]string{PlatformOpenAI: {
			"gpt-public": "gpt-upstream", "custom-public": "custom-upstream", "incomplete-public": "incomplete-upstream",
		}},
		ModelPricing: []ChannelModelPricing{
			{Platform: PlatformOpenAI, Models: []string{"gpt-public"}, BillingMode: BillingModeToken, InputPrice: &input, OutputPrice: &output},
			{Platform: PlatformOpenAI, Models: []string{"custom-public"}, BillingMode: BillingModeToken, InputPrice: &customInput, OutputPrice: &customOutput},
			{Platform: PlatformOpenAI, Models: []string{"incomplete-public"}, BillingMode: BillingModeToken, InputPrice: &incompleteInput},
		},
	}
	channels := NewChannelService(nil, nil, nil, pricing)
	channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{10: PlatformOpenAI}))
	account := &Account{
		ID: 20, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"model_mapping": map[string]any{
			"gpt-public": "gpt-upstream", "custom-public": "custom-upstream", "incomplete-public": "incomplete-upstream",
		}},
	}
	svc := &ModelSquareService{
		groups:        &modelSquareGroupRepoStub{groups: []Group{{ID: 10, Name: "OpenAI", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1.5}}},
		accounts:      &modelSquareAccountRepoStub{byGroup: map[int64][]*Account{10: {account}}},
		users:         &modelSquareUserRepoStub{user: &User{ID: 1}},
		subscriptions: &modelSquareSubscriptionRepoStub{},
		rates:         &modelSquareRateRepoStub{rates: map[int64]float64{}},
		channels:      channels,
		catalog:       NewPricingServiceModelCatalog(pricing),
		resolver:      NewModelPricingResolver(channels, NewBillingService(&config.Config{}, pricing)),
		cursorSecret:  []byte("matrix-secret"), cache: gocache.New(modelSquareCacheTTL, time.Minute),
	}

	result, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 50})
	require.NoError(t, err)
	require.Len(t, result.Items, 3)
	require.Equal(t, []string{"custom-public", "gpt-public", "incomplete-public"}, []string{result.Items[0].Name, result.Items[1].Name, result.Items[2].Name})
	require.Equal(t, "channel", result.Items[0].PricingSource)
	require.Equal(t, "13.50000000", result.Items[0].Prices.Input.MultiplierPrice.StringFixed(8))
	require.Equal(t, "channel", result.Items[1].PricingSource)
	require.Equal(t, "4.50000000", result.Items[1].Prices.Input.MultiplierPrice.StringFixed(8))
	require.Equal(t, "0.75000000", result.Items[1].Prices.CacheRead.MultiplierPrice.StringFixed(8))
	require.NotNil(t, result.Items[1].FastPrices)
	require.NotNil(t, result.Items[1].FastPrices.CacheRead)
	require.NotNil(t, result.Items[1].FastPrices.CacheWrite5m)
	require.Equal(t, "system", result.Items[2].PricingSource)
	require.Equal(t, "7.50000000", result.Items[2].Prices.Input.MultiplierPrice.StringFixed(8))
	require.NotContains(t, []string{result.Items[0].Name, result.Items[1].Name, result.Items[2].Name}, "gpt-blocked")

	publicAndForwarded := *account
	publicAndForwarded.Credentials = map[string]any{"model_mapping": map[string]any{
		"gpt-public":    "gpt-public",
		"custom-public": "custom-upstream",
	}}
	svc.accounts = &modelSquareAccountRepoStub{byGroup: map[int64][]*Account{10: {&publicAndForwarded}}}
	svc.cache = nil
	result, err = svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 50})
	require.NoError(t, err)
	require.Equal(t, []string{"custom-public", "gpt-public"}, []string{result.Items[0].Name, result.Items[1].Name}, "forwarded mappings must remain visible as their customer-requested model")
}

func TestModelSquareCatalogFallbackRequiresCompleteChannelPricing(t *testing.T) {
	input, output := 3e-6, 6e-6
	complete := Channel{ID: 30, Status: StatusActive, ModelPricing: []ChannelModelPricing{{
		Platform: PlatformOpenAI, Models: []string{"gpt-public"}, BillingMode: BillingModeToken, InputPrice: &input, OutputPrice: &output,
	}}}
	incomplete := complete
	incomplete.ModelPricing = []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"gpt-public"}, BillingMode: BillingModeToken, InputPrice: &input}}
	require.Equal(t, []string{"gpt-public"}, modelSquareCompleteChannelModels(&complete, PlatformOpenAI))
	require.Empty(t, modelSquareCompleteChannelModels(&incomplete, PlatformOpenAI))
}

func TestModelSquareCatalogFallbackExcludesIncompleteChannelModels(t *testing.T) {
	input, output := 3e-6, 6e-6
	channel := Channel{ID: 30, Status: StatusActive, GroupIDs: []int64{10}, ModelPricing: []ChannelModelPricing{
		{Platform: PlatformOpenAI, Models: []string{"complete-model"}, BillingMode: BillingModeToken, InputPrice: &input, OutputPrice: &output},
		{Platform: PlatformOpenAI, Models: []string{"incomplete-model"}, BillingMode: BillingModeToken, InputPrice: &input},
	}}
	channels := NewChannelService(nil, nil, nil, nil)
	channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{10: PlatformOpenAI}))
	svc := &ModelSquareService{
		groups:        &modelSquareGroupRepoStub{groups: []Group{{ID: 10, Name: "OpenAI", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1}}},
		accounts:      &modelSquareAccountRepoStub{byGroup: map[int64][]*Account{10: {{ID: 20, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}}}},
		users:         &modelSquareUserRepoStub{user: &User{ID: 1}},
		subscriptions: &modelSquareSubscriptionRepoStub{},
		rates:         &modelSquareRateRepoStub{rates: map[int64]float64{}},
		channels:      channels,
		catalog:       modelSquarePlatformCatalogStub{errors: map[string]error{PlatformOpenAI: errors.New("system catalog unavailable")}},
		resolver:      NewModelPricingResolver(channels, NewBillingService(&config.Config{}, nil)),
		cursorSecret:  []byte("fallback-secret"),
	}

	result, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 50})
	require.NoError(t, err)
	require.Equal(t, []string{"complete-model"}, []string{result.Items[0].Name})
}

func TestModelSquareUsesChannelMappedModelForRestrictions(t *testing.T) {
	input, output := 3e-6, 6e-6
	channel := Channel{
		ID: 30, Status: StatusActive, GroupIDs: []int64{10}, RestrictModels: true,
		ModelMapping: map[string]map[string]string{PlatformOpenAI: {"public-model": "provider-model"}},
		ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"public-model"}, BillingMode: BillingModeToken, InputPrice: &input, OutputPrice: &output}},
	}
	channels := NewChannelService(nil, nil, nil, nil)
	channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{10: PlatformOpenAI}))
	account := &Account{ID: 20, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": map[string]any{"public-model": "provider-model"}}}
	svc := &ModelSquareService{
		groups:        &modelSquareGroupRepoStub{groups: []Group{{ID: 10, Name: "OpenAI", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1}}},
		accounts:      &modelSquareAccountRepoStub{byGroup: map[int64][]*Account{10: {account}}},
		users:         &modelSquareUserRepoStub{user: &User{ID: 1}},
		subscriptions: &modelSquareSubscriptionRepoStub{},
		rates:         &modelSquareRateRepoStub{rates: map[int64]float64{}},
		channels:      channels,
		catalog:       modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{Provider: "system", Checksum: "restriction-v1", UpdatedAt: time.Now(), Models: []string{"public-model"}}},
		resolver:      NewModelPricingResolver(channels, NewBillingService(&config.Config{}, nil)),
		cursorSecret:  []byte("restriction-secret"),
	}

	result, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 50})
	require.NoError(t, err)
	require.Empty(t, result.Items, "the gateway restricts the mapped billing model, so it must not be advertised")
}

func TestModelSquareUsesAccountUpstreamModelForRestrictions(t *testing.T) {
	input, output := 3e-6, 6e-6
	channel := Channel{
		ID: 31, Status: StatusActive, GroupIDs: []int64{10}, RestrictModels: true,
		BillingModelSource: BillingModelSourceUpstream,
		ModelPricing:       []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"other-provider-model"}, BillingMode: BillingModeToken, InputPrice: &input, OutputPrice: &output}},
	}
	channels := NewChannelService(nil, nil, nil, nil)
	channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{10: PlatformOpenAI}))
	pricing := NewPricingService(&config.Config{}, nil)
	pricing.pricingData = map[string]*LiteLLMModelPricing{
		"public-model": {InputCostPerToken: input, OutputCostPerToken: output, LiteLLMProvider: "openai"},
	}
	pricing.localHash = "upstream-restriction-v1"
	svc := &ModelSquareService{
		groups: &modelSquareGroupRepoStub{groups: []Group{{ID: 10, Name: "OpenAI", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1}}},
		accounts: &modelSquareAccountRepoStub{byGroup: map[int64][]*Account{10: {{
			ID: 21, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
			Credentials: map[string]any{"model_mapping": map[string]any{"public-model": "blocked-provider-model"}},
		}}}},
		users:         &modelSquareUserRepoStub{user: &User{ID: 1}},
		subscriptions: &modelSquareSubscriptionRepoStub{},
		rates:         &modelSquareRateRepoStub{rates: map[int64]float64{}},
		channels:      channels,
		catalog:       NewPricingServiceModelCatalog(pricing),
		resolver:      NewModelPricingResolver(channels, NewBillingService(&config.Config{}, pricing)),
		cursorSecret:  []byte("upstream-restriction-secret"),
	}

	result, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{PageSize: 50})
	require.NoError(t, err)
	require.Empty(t, result.Items, "upstream billing restrictions must use the account's mapped provider model")
}
