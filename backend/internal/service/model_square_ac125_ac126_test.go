//go:build unit

package service

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	gocache "github.com/patrickmn/go-cache"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestAC125ModelSquareCacheTTLUsesOneMinuteAndExpires(t *testing.T) {
	require.Equal(t, time.Minute, modelSquareCacheTTL)
	synctest.Test(t, func(t *testing.T) {
		svc := newModelSquareServiceForTest()
		// A zero cleanup interval keeps go-cache's janitor out of the synctest bubble;
		// explicit Set TTL expiration still uses the bubble's time.Now.
		svc.cache = gocache.New(modelSquareCacheTTL, 0)
		first, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.Equal(t, uint64(1), svc.SnapshotMetrics().CacheMisses)

		time.Sleep(30 * time.Second)
		sameMinute, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.Equal(t, first.Items, sameMinute.Items)
		require.Equal(t, uint64(1), svc.SnapshotMetrics().CacheHits)
		require.Equal(t, uint64(1), svc.SnapshotMetrics().CacheMisses)

		time.Sleep(31 * time.Second)
		expired, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.Equal(t, first.Items, expired.Items)
		require.Equal(t, uint64(2), svc.SnapshotMetrics().CacheMisses)
	})
}

func TestAC125ModelSquareCacheKeyTracksGroupImageChannelAndAccountChanges(t *testing.T) {
	t.Run("group model pricing and image multiplier", func(t *testing.T) {
		svc := newModelSquareServiceForTest()
		svc.catalog = modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{Provider: "openai", Checksum: "group-image", UpdatedAt: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), Models: []string{"gpt-image-2"}}}
		groups := svc.groups.(*modelSquareGroupRepoStub)
		groups.groups[0].ModelPricing = map[string]GroupModelPricing{
			"gpt-image-2": {Input: "0.000003", Output: "0.000004"},
		}
		groups.groups[0].UpdatedAt = time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
		first, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		firstInput := findModelSquareItem(t, first.Items, "gpt-image-2").Prices.Input.MultiplierPrice

		groups.groups[0].ModelPricing["gpt-image-2"] = GroupModelPricing{Input: "0.000005", Output: "0.000006"}
		groups.groups[0].UpdatedAt = groups.groups[0].UpdatedAt.Add(time.Second)
		changed, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.Equal(t, "5.00000000", findModelSquareItem(t, changed.Items, "gpt-image-2").Prices.Input.Original.StringFixed(8))
		require.NotEqual(t, firstInput, findModelSquareItem(t, changed.Items, "gpt-image-2").Prices.Input.MultiplierPrice)
		require.Equal(t, uint64(2), svc.SnapshotMetrics().CacheMisses)

		groups.groups[0].ModelPricing = nil
		imageBase := 0.05
		groups.groups[0].ImagePrice1K = &imageBase
		groups.groups[0].ImageRateIndependent = true
		groups.groups[0].ImageRateMultiplier = 1.7
		groups.groups[0].UpdatedAt = groups.groups[0].UpdatedAt.Add(time.Second)
		changedAgain, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.Equal(t, "1.1000", changedAgain.EffectiveMultiplier)
		tier := findTierPrice(findModelSquareItem(t, changedAgain.Items, "gpt-image-2").Tiers, "1K")
		require.NotNil(t, tier)
		require.Equal(t, "0.08500000", tier.MultiplierPrice.StringFixed(8))
		require.Equal(t, uint64(3), svc.SnapshotMetrics().CacheMisses)
	})

	t.Run("channel pricing and account mapping", func(t *testing.T) {
		svc := newModelSquareServiceForTest()
		channelSvc := NewChannelService(nil, nil, nil, nil)
		price := 0.2
		channel := Channel{ID: 99, Status: StatusActive, GroupIDs: []int64{10}, UpdatedAt: time.Date(2026, 8, 2, 0, 0, 0, 0, time.UTC), ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"gpt-image-2"}, BillingMode: BillingModePerRequest, PerRequestPrice: &price}}}
		channelSvc.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{10: PlatformOpenAI}))
		svc.channels = channelSvc
		svc.resolver = NewModelPricingResolver(channelSvc, NewBillingService(&config.Config{}, nil), svc.groups)
		first, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.Equal(t, "0.20000000", findModelSquareItem(t, first.Items, "gpt-image-2").Prices.PerRequest.Original.StringFixed(8))

		price = 0.35
		channel.UpdatedAt = channel.UpdatedAt.Add(time.Second)
		channelSvc.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{10: PlatformOpenAI}))
		changed, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.Equal(t, "0.35000000", findModelSquareItem(t, changed.Items, "gpt-image-2").Prices.PerRequest.Original.StringFixed(8))
		require.Equal(t, uint64(2), svc.SnapshotMetrics().CacheMisses)

		account := svc.accounts.(*modelSquareAccountRepoStub).byGroup[10][0]
		beforeMapping, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		beforeNames := modelSquareItemNames(beforeMapping.Items)
		require.Contains(t, beforeNames, "gpt-5.4")
		account.Credentials = map[string]any{"model_mapping": map[string]any{"gpt-image-2": "gpt-image-2", "gpt-5.4": "gpt-5.4"}}
		account.UpdatedAt = account.UpdatedAt.Add(time.Second)
		mapped, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.Equal(t, []string{"gpt-5.4", "gpt-image-2"}, modelSquareItemNames(mapped.Items))
		require.NotEqual(t, beforeNames, modelSquareItemNames(mapped.Items), "mapping must change the visible model set")
		require.Equal(t, uint64(3), svc.SnapshotMetrics().CacheMisses)
	})
}

func TestAC125ModelSquarePermissionLanguageAndMultiInstanceIsolation(t *testing.T) {
	t.Run("language context does not share localized names", func(t *testing.T) {
		svc := newModelSquareServiceForTest()
		groups := svc.groups.(*modelSquareGroupRepoStub)
		groups.groups[0].I18n = GroupI18n{
			"en": {"name": "English Models"},
			"fr": {"name": "Modèles français"},
		}
		en, err := svc.ListGroups(context.Background(), 1, "en-US")
		require.NoError(t, err)
		fr, err := svc.ListGroups(context.Background(), 1, "fr-FR")
		require.NoError(t, err)
		require.Equal(t, "English Models", en.Groups[0].Name)
		require.Equal(t, "Modèles français", fr.Groups[0].Name)
	})

	t.Run("permission changes are checked before model cache", func(t *testing.T) {
		svc := newModelSquareServiceForTest()
		user := svc.users.(*modelSquareUserRepoStub).user
		user.RestrictPublicGroups = true
		groups, err := svc.ListGroups(context.Background(), 1, "en-US")
		require.NoError(t, err)
		require.Empty(t, groups.Groups)
		_, err = svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.ErrorIs(t, err, ErrModelSquareGroupNotVisible)

		user.AllowedGroups = []int64{10}
		groups, err = svc.ListGroups(context.Background(), 1, "en-US")
		require.NoError(t, err)
		require.Len(t, groups.Groups, 1)
		models, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.NotEmpty(t, models.Items)
	})

	t.Run("updated group key invalidates independent instances", func(t *testing.T) {
		base := newModelSquareServiceForTest()
		base.catalog = modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{Provider: "openai", Checksum: "multi-image", UpdatedAt: time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC), Models: []string{"gpt-image-2"}}}
		groups := base.groups.(*modelSquareGroupRepoStub)
		groups.groups[0].ModelPricing = map[string]GroupModelPricing{"gpt-image-2": {Input: "0.000003", Output: "0.000004"}}
		groups.groups[0].UpdatedAt = time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
		second := &ModelSquareService{
			groups: base.groups, accounts: base.accounts, users: base.users, subscriptions: base.subscriptions,
			rates: base.rates, channels: base.channels, catalog: base.catalog, resolver: NewModelPricingResolver(nil, NewBillingService(&config.Config{}, nil), base.groups),
			cursorSecret: []byte("test-secret"), cache: gocache.New(modelSquareCacheTTL, time.Minute),
		}
		first, err := base.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.Equal(t, "3.00000000", findModelSquareItem(t, first.Items, "gpt-image-2").Prices.Input.Original.StringFixed(8))

		groups.groups[0].ModelPricing["gpt-image-2"] = GroupModelPricing{Input: "0.000007", Output: "0.000008"}
		groups.groups[0].UpdatedAt = groups.groups[0].UpdatedAt.Add(time.Second)
		newFromSecond, err := second.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.Equal(t, "7.00000000", findModelSquareItem(t, newFromSecond.Items, "gpt-image-2").Prices.Input.Original.StringFixed(8))
		newFromFirst, err := base.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
		require.NoError(t, err)
		require.Equal(t, "7.00000000", findModelSquareItem(t, newFromFirst.Items, "gpt-image-2").Prices.Input.Original.StringFixed(8))
		require.Equal(t, uint64(2), base.SnapshotMetrics().CacheMisses)
		require.Equal(t, uint64(1), second.SnapshotMetrics().CacheMisses)
	})
}

func TestAC126ModelSquareImagePricesReconcileWithBilling(t *testing.T) {
	t.Run("A channel tiers and independent image multiplier", func(t *testing.T) {
		group := Group{ID: 10, Name: "Images A", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1.5, ImageRateIndependent: true, ImageRateMultiplier: 2}
		defaultPrice, tier4K := 0.2, 0.3
		results := reconcileModelSquareImageFixture(t, group, "gpt-image-a", &ChannelModelPricing{Platform: PlatformOpenAI, Models: []string{"gpt-image-a"}, BillingMode: BillingModeImage, PerRequestPrice: &defaultPrice, Intervals: []PricingInterval{{TierLabel: "4K", PerRequestPrice: &tier4K}}}, nil, 1.5)
		require.Equal(t, []float64{0.4, 0.4, 0.6}, results)
	})

	t.Run("B group image fallback and independent image multiplier", func(t *testing.T) {
		oneK, twoK, fourK := 0.05, 0.075, 0.15
		group := Group{ID: 10, Name: "Images B", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1.5, ImageRateIndependent: true, ImageRateMultiplier: 2, ImagePrice1K: &oneK, ImagePrice2K: &twoK, ImagePrice4K: &fourK}
		results := reconcileModelSquareImageFixture(t, group, "gpt-image-b", nil, []float64{0.1, 0.15, 0.3}, 1.5)
		require.Equal(t, []float64{0.1, 0.15, 0.3}, results)
	})

	t.Run("C channel tiers and user group multiplier", func(t *testing.T) {
		defaultPrice, tier4K := 0.2, 0.3
		group := Group{ID: 10, Name: "Images C", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1.5}
		results := reconcileModelSquareImageFixture(t, group, "gpt-image-c", &ChannelModelPricing{Platform: PlatformOpenAI, Models: []string{"gpt-image-c"}, BillingMode: BillingModeImage, PerRequestPrice: &defaultPrice, Intervals: []PricingInterval{{TierLabel: "4K", PerRequestPrice: &tier4K}}}, nil, 1.3)
		require.Equal(t, []float64{0.26, 0.26, 0.39}, results)
	})
}

func reconcileModelSquareImageFixture(t *testing.T, group Group, model string, channelPricing *ChannelModelPricing, fallback []float64, effectiveMultiplier float64) []float64 {
	t.Helper()
	svc := newModelSquareServiceForTest()
	svc.groups = &modelSquareGroupRepoStub{groups: []Group{group}, byID: map[int64]Group{group.ID: group}}
	svc.accounts = &modelSquareAccountRepoStub{byGroup: map[int64][]*Account{group.ID: {{ID: 20, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}}}}
	svc.rates = &modelSquareRateRepoStub{rates: map[int64]float64{group.ID: effectiveMultiplier}}
	svc.catalog = modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{Provider: "openai", Checksum: model, UpdatedAt: time.Date(2026, 8, 4, 0, 0, 0, 0, time.UTC), Models: []string{model}}}
	billing := NewBillingService(&config.Config{}, nil)
	channels := NewChannelService(nil, nil, nil, nil)
	if channelPricing != nil {
		channel := Channel{ID: 50, Status: StatusActive, GroupIDs: []int64{group.ID}, ModelPricing: []ChannelModelPricing{*channelPricing}}
		channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{group.ID: PlatformOpenAI}))
	} else {
		channels.cache.Store(populateChannelCache(nil, map[int64]string{group.ID: PlatformOpenAI}))
	}
	svc.channels = channels
	svc.resolver = NewModelPricingResolver(channels, billing, svc.groups)
	result, err := svc.ListModels(context.Background(), 1, group.ID, ModelSquareModelsQuery{})
	require.NoError(t, err)
	item := findModelSquareItem(t, result.Items, model)

	apiKey := &APIKey{Group: &group}
	imageMultiplier := resolveImageRateMultiplier(apiKey, effectiveMultiplier)
	sizes := []string{"1K", "2K", "4K"}
	actual := make([]float64, 0, len(sizes))
	want := fallback
	if channelPricing != nil {
		defaultPrice := *channelPricing.PerRequestPrice * imageMultiplier
		tier4K := *channelPricing.Intervals[0].PerRequestPrice * imageMultiplier
		want = []float64{defaultPrice, defaultPrice, tier4K}
	}
	for i, size := range sizes {
		var display float64
		if tier := findTierPrice(item.Tiers, size); tier != nil {
			display = tier.MultiplierPrice.InexactFloat64()
		} else {
			require.NotNil(t, item.Prices.PerRequest, "missing default per-request display price for %s", size)
			display = item.Prices.PerRequest.MultiplierPrice.InexactFloat64()
		}
		var cost *CostBreakdown
		if channelPricing != nil {
			gid := group.ID
			resolved := svc.resolver.Resolve(context.Background(), PricingInput{Model: model, GroupID: &gid})
			cost, err = billing.CalculateCostUnified(CostInput{Ctx: context.Background(), Model: model, GroupID: &gid, RequestCount: 1, SizeTier: size, RateMultiplier: imageMultiplier, Resolver: svc.resolver, Resolved: resolved})
		} else {
			prices := &ImagePriceConfig{Price1K: group.ImagePrice1K, Price2K: group.ImagePrice2K, Price4K: group.ImagePrice4K}
			cost = billing.CalculateImageCost(model, size, 1, prices, imageMultiplier)
		}
		require.NoError(t, err)
		require.InDelta(t, display, cost.ActualCost, 1e-9, "display and billing differ for %s", size)
		require.InDelta(t, want[i], display, 1e-9, "unexpected effective display price for %s", size)
		actual = append(actual, cost.ActualCost)
	}
	return actual
}

func TestAC125ModelSquareTokenTierLabelsAndCacheWrite1h(t *testing.T) {
	svc := newModelSquareServiceForTest()
	model := "gpt-5.4"
	svc.catalog = modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{Provider: "openai", Checksum: "tiered", Models: []string{model}}}
	upper100k, upper200k := 100_000, 200_000
	inputBase, outputBase, cache5mBase, cache1hBase := 2e-6, 4e-6, 3e-6, 5e-6
	lowInput, lowOutput, low5m, low1h := 1e-6, 2e-6, 2e-6, 3e-6
	highInput, highOutput, high5m, high1h := 6e-6, 8e-6, 7e-6, 9e-6
	midInput, midOutput := 4e-6, 8e-6
	inputMultiplier, cacheMultiplier := 2.0, 3.0
	channel := Channel{ID: 77, Status: StatusActive, GroupIDs: []int64{10}, ModelPricing: []ChannelModelPricing{{
		Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModeToken,
		InputPrice: &inputBase, OutputPrice: &outputBase, CacheWritePrice: &cache5mBase, CacheWrite1hPrice: &cache1hBase,
		Intervals: []PricingInterval{
			{MinTokens: 200_000, TierLabel: "", InputPrice: &highInput, OutputPrice: &highOutput, CacheWritePrice: &high5m, CacheWrite1hPrice: &high1h, SortOrder: 3},
			{MinTokens: 100_000, MaxTokens: &upper200k, InputPrice: &midInput, OutputPrice: &midOutput, InputMultiplier: &inputMultiplier, CacheWriteMultiplier: &cacheMultiplier, SortOrder: 2},
			{MinTokens: 0, MaxTokens: &upper100k, InputPrice: &lowInput, OutputPrice: &lowOutput, CacheWritePrice: &low5m, CacheWrite1hPrice: &low1h, SortOrder: 1},
		},
	}}}
	channels := NewChannelService(nil, nil, nil, nil)
	channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{10: PlatformOpenAI}))
	svc.channels = channels
	svc.catalog = modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{Provider: "openai", Checksum: "context-tiers", Models: []string{model}}}
	svc.resolver = NewModelPricingResolver(channels, NewBillingService(&config.Config{}, nil), svc.groups)
	result, err := svc.ListModels(context.Background(), 1, 10, ModelSquareModelsQuery{})
	require.NoError(t, err)
	item := findModelSquareItem(t, result.Items, model)
	require.Len(t, item.Tiers, 3)
	for i, label := range []string{"≤100K", "≤200K", ">200K"} {
		require.Equal(t, label, item.Tiers[i].TierLabel)
	}
	require.Equal(t, []int{0, 100_000, 200_000}, []int{item.Tiers[0].MinTokens, item.Tiers[1].MinTokens, item.Tiers[2].MinTokens})
	require.Equal(t, "1.00000000", item.Tiers[0].Input.Original.StringFixed(8))
	require.Equal(t, "4.00000000", item.Tiers[1].Input.Original.StringFixed(8), "middle tier falls back to base input price times interval multiplier")
	require.Equal(t, "6.00000000", item.Tiers[2].Input.Original.StringFixed(8))
	require.Equal(t, "2.00000000", item.Tiers[0].CacheWrite.Original.StringFixed(8))
	require.Equal(t, "3.00000000", item.Tiers[0].CacheWrite1h.Original.StringFixed(8))
	require.Equal(t, "9.00000000", item.Tiers[1].CacheWrite.Original.StringFixed(8))
	require.Equal(t, "15.00000000", item.Tiers[1].CacheWrite1h.Original.StringFixed(8), "cache_write_1h uses base 1h price times interval multiplier")
	require.NotEqual(t, item.Tiers[1].CacheWrite.MultiplierPrice, item.Tiers[1].CacheWrite1h.MultiplierPrice)
	require.Equal(t, "7.00000000", item.Tiers[2].CacheWrite.Original.StringFixed(8))
	require.Equal(t, "9.00000000", item.Tiers[2].CacheWrite1h.Original.StringFixed(8))
	resolved := &ResolvedPricing{Mode: BillingModeToken, IntervalBasePricing: &ModelPricing{
		InputPricePerToken: 2e-6, CacheCreation5mPrice: 3e-6, CacheCreation1hPrice: 5e-6,
		Presence: &ModelPricingPresence{Input: true, CacheWrite5m: true, CacheWrite1h: true},
	}}
	derived := intervalWithMultipliers(&PricingInterval{InputMultiplier: &inputMultiplier, CacheWriteMultiplier: &cacheMultiplier}, resolved.IntervalBasePricing)
	require.InDelta(t, 4e-6, *derived.InputPrice, 1e-15)
	require.InDelta(t, 9e-6, *derived.CacheWritePrice, 1e-15)
	require.InDelta(t, 15e-6, *derived.CacheWrite1hPrice, 1e-15)
	upper := 100_000
	resolved.Intervals = []PricingInterval{
		{MinTokens: 0, MaxTokens: &upper, InputMultiplier: &inputMultiplier, CacheWriteMultiplier: &cacheMultiplier},
		{MinTokens: upper, InputPrice: &highInput, OutputPrice: &highOutput},
	}
	view, err := BuildModelPriceView(resolved, decimal.NewFromInt(1))
	require.NoError(t, err)
	applyModelSquareTokenTierLabels(view.Tiers)
	require.Equal(t, "≤100K", view.Tiers[0].TierLabel)
	require.Equal(t, ">100K", view.Tiers[1].TierLabel)
	require.Equal(t, "4.00000000", view.Tiers[0].Input.Original.StringFixed(8))
	require.Equal(t, "9.00000000", view.Tiers[0].CacheWrite.Original.StringFixed(8))
	require.Equal(t, "15.00000000", view.Tiers[0].CacheWrite1h.Original.StringFixed(8), "Builder retains multiplier-based 1h interval fallback")
	configuredLabel := []TierPriceView{{MinTokens: 0, MaxTokens: &upper100k, TierLabel: "custom tier"}, {MinTokens: upper100k}}
	applyModelSquareTokenTierLabels(configuredLabel)
	require.Equal(t, "custom tier", configuredLabel[0].TierLabel, "configured labels pass through unchanged")
	require.Equal(t, ">100K", configuredLabel[1].TierLabel)
}

func TestAC126AccountStatsImagePricingReconcilesThroughGateway(t *testing.T) {
	const groupID, accountID = int64(10), int64(20)
	model := "gpt-image-account-stats"
	group := Group{ID: groupID, Name: "Image Stats", Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: 1.5, ImageRateIndependent: true, ImageRateMultiplier: 2}
	defaultPrice, tier4k := 0.2, 0.3
	makeFixture := func(channel Channel) (*ModelSquareModelItem, *OpenAIGatewayService, *ChannelService, *BillingService) {
		t.Helper()
		channel.ID, channel.Status, channel.GroupIDs = 90, StatusActive, []int64{groupID}
		channel.ModelPricing = []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModeImage, PerRequestPrice: &defaultPrice, Intervals: []PricingInterval{{TierLabel: "4K", PerRequestPrice: &tier4k}}}}
		channels := NewChannelService(nil, nil, nil, nil)
		channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{groupID: PlatformOpenAI}))
		billing := NewBillingService(&config.Config{}, nil)
		resolver := NewModelPricingResolver(channels, billing, &modelSquareGroupRepoStub{groups: []Group{group}, byID: map[int64]Group{groupID: group}})
		square := newModelSquareServiceForTest()
		square.groups = &modelSquareGroupRepoStub{groups: []Group{group}, byID: map[int64]Group{groupID: group}}
		square.accounts = &modelSquareAccountRepoStub{byGroup: map[int64][]*Account{groupID: {{ID: accountID, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}}}}
		square.rates = &modelSquareRateRepoStub{rates: map[int64]float64{groupID: group.RateMultiplier}}
		square.catalog = modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{Provider: "openai", Checksum: "account-stats", Models: []string{model}}}
		square.channels, square.resolver = channels, resolver
		listed, err := square.ListModels(context.Background(), 1, groupID, ModelSquareModelsQuery{})
		require.NoError(t, err)
		item := findModelSquareItem(t, listed.Items, model)
		gateway := &OpenAIGatewayService{billingService: billing, resolver: resolver, channelService: channels}
		return &item, gateway, channels, billing
	}
	key := &APIKey{Group: &group}
	imageMultiplier := resolveImageRateMultiplier(key, group.RateMultiplier)
	getDisplay := func(t *testing.T, item *ModelSquareModelItem) float64 {
		t.Helper()
		tier := findTierPrice(item.Tiers, "4K")
		require.NotNil(t, tier)
		return tier.MultiplierPrice.InexactFloat64()
	}
	getCustomerCost := func(t *testing.T, gateway *OpenAIGatewayService) *CostBreakdown {
		t.Helper()
		cost, err := gateway.calculateOpenAIImageCost(context.Background(), model, key, &OpenAIForwardResult{ImageCount: 1, ImageSize: "4K"}, imageMultiplier, false)
		require.NoError(t, err)
		require.NotNil(t, cost)
		return cost
	}

	t.Run("D custom account stats rule takes priority", func(t *testing.T) {
		rulePrice := 0.6
		item, gateway, channels, billing := makeFixture(Channel{ApplyPricingToAccountStats: true, AccountStatsPricingRules: []AccountStatsPricingRule{{GroupIDs: []int64{groupID}, Pricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModeImage, PerRequestPrice: &rulePrice}}}}})
		cost := getCustomerCost(t, gateway)
		display := getDisplay(t, item)
		require.InDelta(t, 0.6, display, 1e-9)
		require.InDelta(t, display, cost.ActualCost, 1e-9)
		stats := resolveAccountStatsCost(context.Background(), channels, billing, accountID, groupID, model, UsageTokens{}, 1, cost.TotalCost)
		require.NotNil(t, stats)
		require.InDelta(t, display, *stats, 1e-9, "admin rule price can be configured to equal the displayed effective price")
		statsTwoRequests := resolveAccountStatsCost(context.Background(), channels, billing, accountID, groupID, model, UsageTokens{}, 2, cost.TotalCost)
		require.NotNil(t, statsTwoRequests)
		require.InDelta(t, rulePrice*2, *statsTwoRequests, 1e-9, "custom account stats rule is rule PerRequestPrice times request count")
		require.InDelta(t, 1.2, *statsTwoRequests, 1e-9, "custom rule takes priority over ApplyPricingToAccountStats")
	})

	t.Run("E apply customer pricing uses total cost before multiplier", func(t *testing.T) {
		item, gateway, channels, billing := makeFixture(Channel{ApplyPricingToAccountStats: true})
		cost := getCustomerCost(t, gateway)
		display := getDisplay(t, item)
		require.InDelta(t, 0.6, display, 1e-9)
		require.InDelta(t, display, cost.ActualCost, 1e-9)
		require.InDelta(t, display/imageMultiplier, cost.TotalCost, 1e-9)
		stats := resolveAccountStatsCost(context.Background(), channels, billing, accountID, groupID, model, UsageTokens{}, 1, cost.TotalCost)
		require.NotNil(t, stats)
		require.InDelta(t, cost.TotalCost, *stats, 1e-9)
		require.InDelta(t, 0.3, *stats, 1e-9)
	})

	t.Run("F account stats image interval is ignored", func(t *testing.T) {
		ruleDefault, rule4k := 0.4, 0.9
		item, gateway, channels, billing := makeFixture(Channel{AccountStatsPricingRules: []AccountStatsPricingRule{{GroupIDs: []int64{groupID}, Pricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModeImage, PerRequestPrice: &ruleDefault, Intervals: []PricingInterval{{TierLabel: "4K", PerRequestPrice: &rule4k}}}}}}})
		cost := getCustomerCost(t, gateway)
		display := getDisplay(t, item)
		require.InDelta(t, 0.6, display, 1e-9)
		require.InDelta(t, display, cost.ActualCost, 1e-9)
		stats := resolveAccountStatsCost(context.Background(), channels, billing, accountID, groupID, model, UsageTokens{}, 1, cost.TotalCost)
		require.NotNil(t, stats)
		require.InDelta(t, 0.4, *stats, 1e-9, "account stats uses PerRequestPrice and ignores the 4K interval")
		require.NotEqual(t, rule4k, *stats)

		nilRuleChannel := &Channel{Status: StatusActive, AccountStatsPricingRules: []AccountStatsPricingRule{{GroupIDs: []int64{groupID}, Pricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModeImage, Intervals: []PricingInterval{{TierLabel: "4K", PerRequestPrice: &rule4k}}}}}}}
		nilRuleChannels := newTestChannelServiceForStats(t, nilRuleChannel, groupID, PlatformOpenAI)
		nilPrice := resolveAccountStatsCost(context.Background(), nilRuleChannels, nil, accountID, groupID, model, UsageTokens{}, 1, cost.TotalCost)
		require.Nil(t, nilPrice, "nil PerRequestPrice ignores Intervals and falls through to nil when no model-file price exists")
	})
}

func modelSquareItemNames(items []ModelSquareModelItem) []string {
	names := make([]string, 0, len(items))
	for _, item := range items {
		names = append(names, item.Name)
	}
	return names
}

func findTierPrice(tiers []TierPriceView, label string) *DecimalUnitPrice {
	for _, tier := range tiers {
		if tier.TierLabel == label {
			return tier.PerRequest
		}
	}
	return nil
}

func findModelSquareItem(t *testing.T, items []ModelSquareModelItem, name string) ModelSquareModelItem {
	t.Helper()
	for _, item := range items {
		if item.Name == name {
			return item
		}
	}
	require.FailNow(t, "model not found", name)
	return ModelSquareModelItem{}
}
