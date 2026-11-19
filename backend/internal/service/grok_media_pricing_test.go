package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestGrokT27UnpricedMediaDoesNotSettle(t *testing.T) {
	for _, tt := range []struct {
		model          string
		images, videos int
	}{
		{"grok-imagine-image-next", 2, 0},
		{"grok-imagine-video-2.0", 0, 1},
		{"grok-imagine-video-1.5-unknown", 0, 1},
		{"grok-5-audio-preview", 0, 0},
		{"custom-video", 0, 1},
	} {
		t.Run(tt.model, func(t *testing.T) {
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
			svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
				Result: &OpenAIForwardResult{
					Model: tt.model, BillingModel: tt.model, RequestID: "media_fixture",
					ImageCount: tt.images, VideoCount: tt.videos, VideoDurationSeconds: 5,
					Usage: OpenAIUsage{InputTokens: 12, OutputTokens: 3},
				},
				// Even a priced text candidate must not rescue missing media pricing.
				OriginalModel: "grok-4.6",
				APIKey:        &APIKey{ID: 1, Group: &Group{RateMultiplier: 1}},
				User:          &User{ID: 2}, Account: &Account{ID: 3, Platform: PlatformGrok, Type: AccountTypeAPIKey},
			})
			require.ErrorIs(t, err, errGrokMediaPricingUnavailable)
			require.ErrorIs(t, err, ErrModelPricingUnavailable)
			require.Zero(t, usageRepo.calls)
			require.Zero(t, billingRepo.calls)
		})
	}
}

func TestGrokT27MediaBuiltInAndConfiguredAmounts(t *testing.T) {
	billing := NewBillingService(&config.Config{}, &PricingService{pricingData: map[string]*LiteLLMModelPricing{
		"grok-imagine-image-fixture": {OutputCostPerImage: .11},
	}})
	svc := &OpenAIGatewayService{billingService: billing}
	zero := 0.0
	for _, tt := range []struct {
		model, tier string
		cost        float64
		group       *Group
	}{
		{"grok-imagine-image-2.0", "1K", .12, nil},
		{"X-AI/GROK-IMAGINE-IMAGE-2.0", "2K", .16, nil},
		{"grok-imagine-image-quality", "2K", .14, nil},
		{"grok-imagine-image", "1K", .04, nil},
		{"grok-imagine-image-fixture", "2K", .33, nil},
		{"grok-imagine-image-unknown", "1K", 0, &Group{ImagePrice1K: &zero}},
		{"gpt-image-fixture", "1K", .268, nil}, // Non-Grok still uses the generic unit fallback.
	} {
		t.Run(tt.model+"/"+tt.tier, func(t *testing.T) {
			cost, err := svc.calculateOpenAIRecordUsageCost(context.Background(), &OpenAIForwardResult{ImageCount: 2, ImageSize: tt.tier}, &APIKey{Group: tt.group}, []string{tt.model}, 1, 1, 1, UsageTokens{}, "", false)
			require.NoError(t, err)
			require.Equal(t, string(BillingModeImage), cost.BillingMode)
			require.InDelta(t, tt.cost, cost.ActualCost, 1e-12)
		})
	}
	_, err := svc.calculateOpenAIRecordUsageCost(context.Background(), &OpenAIForwardResult{ImageCount: 1, ImageSize: "4K"}, &APIKey{}, []string{"grok-imagine-image-2.0"}, 1, 1, 1, UsageTokens{}, "", true)
	require.ErrorIs(t, err, errGrokMediaPricingUnavailable, "the 2.0 card has no documented 4K rate")

	video, err := svc.calculateOpenAIVideoCost(context.Background(), "XAI/GROK-IMAGINE-VIDEO-1.5-PREVIEW", &APIKey{}, &OpenAIForwardResult{VideoCount: 2, VideoResolution: "720p", VideoDurationSeconds: 5}, 1.5)
	require.NoError(t, err)
	require.InDelta(t, 1.4, video.TotalCost, 1e-12)
	require.InDelta(t, 2.1, video.ActualCost, 1e-12)
}

func TestGrokT27MediaChannelPricingRequiresApplicableUnit(t *testing.T) {
	const model = "grok-imagine-image-unknown"
	const groupID int64 = 503
	zero, one := 0.0, 1.0
	for _, tt := range []struct {
		name         string
		mode         BillingMode
		tiers        []PricingInterval
		defaultPrice *float64
		wantErr      bool
	}{
		{"missing all prices", BillingModeImage, nil, nil, true},
		{"only another tier", BillingModeImage, []PricingInterval{{TierLabel: "2K", PerRequestPrice: &one}}, nil, true},
		{"explicit zero tier", BillingModeImage, []PricingInterval{{TierLabel: "1K", PerRequestPrice: &zero}}, &one, false},
		{"explicit zero default", BillingModeImage, nil, &zero, false},
		{"empty token rule", BillingModeToken, nil, nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cache := newEmptyChannelCache()
			cache.pricingByGroupModel[channelModelKey{groupID: groupID, model: model}] = &ChannelModelPricing{BillingMode: tt.mode, PerRequestPrice: tt.defaultPrice, Intervals: tt.tiers}
			cache.channelByGroupID[groupID] = &Channel{ID: groupID, Status: StatusActive}
			cache.loadedAt = time.Now()
			channels := &ChannelService{}
			channels.cache.Store(cache)
			billing := NewBillingService(&config.Config{}, nil)
			svc := &OpenAIGatewayService{billingService: billing, resolver: NewModelPricingResolver(channels, billing)}
			cost, err := svc.calculateOpenAIRecordUsageCost(context.Background(), &OpenAIForwardResult{ImageCount: 2, ImageSize: "1K"}, &APIKey{Group: &Group{ID: groupID}}, []string{model}, 1, 1, 1, UsageTokens{}, "", true)
			if tt.wantErr {
				require.ErrorIs(t, err, errGrokMediaPricingUnavailable)
				require.Nil(t, cost)
			} else {
				require.NoError(t, err)
				require.Zero(t, cost.ActualCost)
			}
		})
	}
}
