//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

const ac126Fix3Model = "gpt-image-mixed-priority"

func ac126Fix3Fixture(t *testing.T) (Group, *ChannelService, *ModelPricingResolver, *BillingService, float64) {
	t.Helper()
	group := Group{
		ID: 5160, Name: "Mixed image", Platform: PlatformOpenAI, Status: StatusActive,
		RateMultiplier: 1.5, ImageRateIndependent: true, ImageRateMultiplier: 2,
		ImagePrice1K: f64(0.05), ImagePrice2K: f64(0.075), ImagePrice4K: f64(0.15),
	}
	defaultPrice, tier2K, tier4K := 0.20, 0.25, 0.30
	channel := Channel{
		ID: 5161, Status: StatusActive, GroupIDs: []int64{group.ID},
		ModelPricing: []ChannelModelPricing{{
			Platform: PlatformOpenAI, Models: []string{ac126Fix3Model}, BillingMode: BillingModeImage,
			PerRequestPrice: &defaultPrice,
			Intervals: []PricingInterval{
				{TierLabel: "4K", PerRequestPrice: &tier4K, SortOrder: 2},
				{TierLabel: "2K", PerRequestPrice: &tier2K, SortOrder: 1},
			},
		}},
	}
	channels := NewChannelService(nil, nil, nil, nil)
	channels.cache.Store(populateChannelCache([]Channel{channel}, map[int64]string{group.ID: PlatformOpenAI}))
	billing := NewBillingService(&config.Config{}, nil)
	groups := &modelSquareGroupRepoStub{groups: []Group{group}, byID: map[int64]Group{group.ID: group}}
	resolver := NewModelPricingResolver(channels, billing, groups)
	return group, channels, resolver, billing, 1.5
}

func ac126Fix3ModelSquareItem(t *testing.T, group Group, channels *ChannelService, resolver *ModelPricingResolver) ModelSquareModelItem {
	t.Helper()
	svc := newModelSquareServiceForTest()
	svc.groups = &modelSquareGroupRepoStub{groups: []Group{group}, byID: map[int64]Group{group.ID: group}}
	svc.accounts = &modelSquareAccountRepoStub{byGroup: map[int64][]*Account{group.ID: {{ID: 5162, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}}}}
	svc.rates = &modelSquareRateRepoStub{rates: map[int64]float64{group.ID: group.RateMultiplier}}
	svc.channels, svc.resolver = channels, resolver
	svc.catalog = modelSquareCatalogStub{snapshot: ModelCatalogSnapshot{Provider: "openai", Checksum: "mixed-priority", Models: []string{ac126Fix3Model}}}
	result, err := svc.ListModels(context.Background(), 1, group.ID, ModelSquareModelsQuery{})
	require.NoError(t, err)
	return findModelSquareItem(t, result.Items, ac126Fix3Model)
}

func TestAC126Fix3MixedImageSourcesPreferChannelAcrossDisplayLegacyAndV2(t *testing.T) {
	group, channels, resolver, billing, ordinaryMultiplier := ac126Fix3Fixture(t)
	item := ac126Fix3ModelSquareItem(t, group, channels, resolver)
	require.Equal(t, PricingSourceChannel, item.PricingSource)
	require.Len(t, item.Tiers, 2, "channel intervals remain visible alongside the default per-request price")
	require.NotNil(t, item.Prices.PerRequest)
	key := &APIKey{ID: 5163, GroupID: i64p(group.ID), Group: &group}
	imageMultiplier := resolveImageRateMultiplier(key, ordinaryMultiplier)
	require.Equal(t, 2.0, imageMultiplier)

	wants := []struct {
		size       string
		base, show float64
	}{
		{"1K", 0.20, 0.40},
		{"2K", 0.25, 0.50},
		{"4K", 0.30, 0.60},
	}
	for _, tc := range wants {
		t.Run(tc.size, func(t *testing.T) {
			display := tc.show
			if tier := findTierPrice(item.Tiers, tc.size); tier != nil {
				display = tier.MultiplierPrice.InexactFloat64()
			} else if item.Prices.PerRequest != nil {
				display = item.Prices.PerRequest.MultiplierPrice.InexactFloat64()
			}
			// In this implementation the channel default is the displayed value; channel
			// intervals are passed to customer billing by exact image size label.
			if tc.size == "1K" {
				require.NotNil(t, item.Prices.PerRequest)
				display = item.Prices.PerRequest.MultiplierPrice.InexactFloat64()
			}
			legacy, err := billing.CalculateCostUnified(CostInput{
				Ctx: context.Background(), Model: ac126Fix3Model, GroupID: &group.ID,
				RequestCount: 1, SizeTier: tc.size, RateMultiplier: imageMultiplier, Resolver: resolver,
			})
			require.NoError(t, err)
			require.InDelta(t, tc.base, legacy.TotalCost, 1e-9)
			require.InDelta(t, tc.show, legacy.ActualCost, 1e-9)
			require.InDelta(t, tc.show, display, 1e-9)

			log := &UsageLog{ImageCount: 1, ImageSize: testPtrString(tc.size), RateMultiplier: imageMultiplier, BillingMode: testPtrString(string(BillingModeImage))}
			groupID := group.ID
			legacyContext, err := ResolveLegacySalesPricingContext(context.Background(), resolver, billing, ac126Fix3Model, ac126Fix3Model, PricingSourceChannel, &groupID, BillingModeImage, 1, 0, legacy, decimal.NewFromFloat(imageMultiplier))
			require.NoError(t, err)
			settings := NewSettingService(&salesPricingSettingRepoStub{values: map[string]string{SettingKeySalesPricingResolverEnabled: "true", SettingKeySalesPricingVersion: string(SalesPricingVersionV2)}}, nil)
			v2, err := ApplyConfiguredSalesPricing(context.Background(), settings, resolver, channels, billing, &groupID, ac126Fix3Model, log, legacyContext, legacy, decimal.NewFromFloat(log.RateMultiplier))
			require.NoError(t, err)
			require.InDelta(t, tc.base, v2.TotalCost, 1e-9)
			require.InDelta(t, tc.show, v2.ActualCost, 1e-9)
		})
	}
}

func TestAC126Fix3OpenAIGatewayV2UsesSettledImageMultiplier(t *testing.T) {
	for _, version := range []SalesPricingVersion{SalesPricingVersionLegacy, SalesPricingVersionShadow, SalesPricingVersionV2} {
		t.Run(string(version), func(t *testing.T) {
			group, channels, resolver, billing, _ := ac126Fix3Fixture(t)
			groupID := group.ID
			group.ID = groupID
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			userRepo := &openAIRecordUsageUserRepoStub{}
			svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{}, nil)
			svc.billingService, svc.resolver, svc.channelService = billing, resolver, channels
			svc.settingService = NewSettingService(&salesPricingSettingRepoStub{values: map[string]string{
				SettingKeySalesPricingResolverEnabled: "true", SettingKeySalesPricingVersion: string(version),
			}}, nil)
			key := &APIKey{ID: 5163, GroupID: &groupID, Group: &group}
			input := &OpenAIRecordUsageInput{
				Result: &OpenAIForwardResult{RequestID: "ac126-fix3-openai-" + string(version), Model: ac126Fix3Model, ImageCount: 1, ImageSize: "4K", Duration: time.Second},
				APIKey: key, User: &User{ID: 5164}, Account: &Account{ID: 5165, Platform: PlatformOpenAI},
			}
			require.NoError(t, svc.RecordUsage(context.Background(), input))
			log := usageRepo.lastLog
			require.NotNil(t, log)
			require.Equal(t, 2.0, log.RateMultiplier)
			require.InDelta(t, 0.30, log.TotalCost, 1e-9)
			require.InDelta(t, 0.60, log.ActualCost, 1e-9)
			require.NotNil(t, log.SalesPricingVersion)
			require.Equal(t, string(version), *log.SalesPricingVersion)
			require.Equal(t, "2.0000", log.SalesPricingSnapshot["multiplier"], "legacy sales snapshot uses the settled image multiplier")
			if version == SalesPricingVersionShadow {
				require.NotNil(t, log.SalesPricingShadowDelta)
				require.True(t, log.SalesPricingShadowDelta.IsZero())
				require.Equal(t, "2.0000", log.SalesPricingSnapshot["multiplier"])
				require.Equal(t, "2.0000", log.SalesPricingShadowSnapshot["multiplier"])
				require.NotEmpty(t, log.SalesPricingShadowSnapshot)
			}
		})
	}
}

func TestAC126Fix3GatewayV2UsesSettledImageMultiplier(t *testing.T) {
	group, channels, resolver, billing, _ := ac126Fix3Fixture(t)
	groupID := group.ID
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	userRepo := &openAIRecordUsageUserRepoStub{}
	svc := newGatewayRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{})
	svc.billingService, svc.resolver, svc.channelService = billing, resolver, channels
	svc.settingService = NewSettingService(&salesPricingSettingRepoStub{values: map[string]string{
		SettingKeySalesPricingResolverEnabled: "true", SettingKeySalesPricingVersion: string(SalesPricingVersionV2),
	}}, nil)
	key := &APIKey{ID: 5163, GroupID: &groupID, Group: &group}
	input := &RecordUsageInput{
		Result: &ForwardResult{RequestID: "ac126-fix3-gateway-v2", Model: ac126Fix3Model, ImageCount: 1, ImageSize: "4K"},
		APIKey: key, User: &User{ID: 5164}, Account: &Account{ID: 5165, Platform: PlatformOpenAI},
	}
	require.NoError(t, svc.RecordUsage(context.Background(), input))
	log := usageRepo.lastLog
	require.NotNil(t, log)
	require.Equal(t, 2.0, log.RateMultiplier)
	require.InDelta(t, 0.30, log.TotalCost, 1e-9)
	require.InDelta(t, 0.60, log.ActualCost, 1e-9)
	require.NotNil(t, log.SalesPricingVersion)
	require.Equal(t, string(SalesPricingVersionV2), *log.SalesPricingVersion)
}

func TestAC126Fix3V2SalesPricingUsesMultiplierArgumentForImages(t *testing.T) {
	// Regression guard for the former call-site behavior: passing the ordinary 1.5x
	// multiplier would produce 0.45 ActualCost from the same 0.30 4K channel tier.
	group, channels, resolver, billing, _ := ac126Fix3Fixture(t)
	groupID := group.ID
	ordinaryMultiplier := group.RateMultiplier
	key := &APIKey{ID: 5163, GroupID: &groupID, Group: &group}
	log := &UsageLog{ImageCount: 1, ImageSize: testPtrString("4K"), RateMultiplier: 2, BillingMode: testPtrString(string(BillingModeImage))}
	legacy := &CostBreakdown{TotalCost: 0.30, ActualCost: 0.60, BillingMode: string(BillingModeImage)}
	_, wrongRateCost, err := ResolveV2SalesPricingContextAndCost(context.Background(), resolver, channels, billing, &groupID, ac126Fix3Model, log, decimal.NewFromFloat(ordinaryMultiplier))
	require.NoError(t, err)
	require.InDelta(t, 0.45, wrongRateCost.ActualCost, 1e-9, "regression fixture reproduces the former ordinary-rate override")
	legacyContext, err := ResolveLegacySalesPricingContext(context.Background(), resolver, billing, ac126Fix3Model, ac126Fix3Model, PricingSourceChannel, &groupID, BillingModeImage, 1, 0, legacy, decimal.NewFromFloat(2))
	require.NoError(t, err)
	settings := NewSettingService(&salesPricingSettingRepoStub{values: map[string]string{SettingKeySalesPricingResolverEnabled: "true", SettingKeySalesPricingVersion: string(SalesPricingVersionV2)}}, nil)
	v2, err := ApplyConfiguredSalesPricing(context.Background(), settings, resolver, channels, billing, key.GroupID, ac126Fix3Model, log, legacyContext, legacy, decimal.NewFromFloat(log.RateMultiplier))
	require.NoError(t, err)
	require.InDelta(t, 0.60, v2.ActualCost, 1e-9)
	require.InDelta(t, 0.30, v2.TotalCost, 1e-9)
}
