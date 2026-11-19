package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestGrokT27TextPricingAmounts(t *testing.T) {
	billing := NewBillingService(&config.Config{}, nil)
	tokens := UsageTokens{InputTokens: 1_000, CacheReadTokens: 500, OutputTokens: 250}
	for _, tc := range []struct {
		model                 string
		input, cacheRead, out float64
	}{
		{"X-AI/GROK-4.5-LATEST", .002, .00015, .0015},
		{"grok-latest", .002, .00025, .0015},
		{"xai/grok-9-custom", .002, .00025, .0015},
		{"grok-3-mini", .0003, .0000375, .000125},
		{"grok-3-mini-fast", .0006, .000075, .001},
		{"grok-4.3", .00125, .0001, .000625},
		{"grok-4.20-reasoning", .00125, .0001, .000625},
		{"grok-4.20-0309-non-reasoning", .00125, .0001, .000625},
		{"grok-4.20-multi-agent-latest", .00125, .0001, .000625},
		{"grok-build-latest", .001, .0001, .0005},
		{"grok-composer", .001, .0001, .0005},
		{"grok-composer-2.5-fast", .001, .0001, .0005},
		{"composer-2.5", .001, .0001, .0005},
	} {
		t.Run(tc.model, func(t *testing.T) {
			cost, err := billing.CalculateCost(tc.model, tokens, 1)
			require.NoError(t, err)
			require.InDelta(t, tc.input, cost.InputCost, 1e-12)
			require.InDelta(t, tc.cacheRead, cost.CacheReadCost, 1e-12)
			require.InDelta(t, tc.out, cost.OutputCost, 1e-12)
			require.InDelta(t, tc.input+tc.cacheRead+tc.out, cost.ActualCost, 1e-12)
		})
	}
}

func TestGrokT27PricingOverrideAndMediaIsolation(t *testing.T) {
	catalog := &PricingService{pricingData: map[string]*LiteLLMModelPricing{
		"grok-4.6":                 {InputCostPerToken: 8e-6},
		"grok-4.20-0309-reasoning": {InputCostPerToken: 9e-6},
		"grok-composer-2.5-fast":   {InputCostPerToken: 10e-6},
		"xai/grok-composer":        {InputCostPerToken: 11e-6},
		"grok-4.6-audio-1234":      {InputCostPerToken: 12e-6},
		"grok-4.6-image-1212":      {OutputCostPerImageToken: 13e-6},
	}}
	billing := NewBillingService(&config.Config{}, catalog)
	for model, input := range map[string]float64{
		"grok-latest":         8e-6,
		"grok-4.20-reasoning": 9e-6,
		"composer-2.5":        10e-6,
		"XAI/GROK-COMPOSER":   11e-6,
		"grok-4.6-audio-1234": 12e-6,
		"grok-4.6-20261119":   2e-6,
		"grok-4.6-image-1212": 0,
	} {
		price, err := billing.GetModelPricing(model)
		require.NoError(t, err, model)
		require.Equal(t, input, price.InputPricePerToken, model)
	}
	for _, model := range []string{"xai/grok-4.6-image-1010", "grok-5-video", "grok-4.6-audio-5678", "grok-5-transcribe", "grok-imagine-image-2.0", "grok-4.6-image-claude"} {
		_, err := billing.GetModelPricing(model)
		require.ErrorIs(t, err, ErrModelPricingUnavailable, model)
	}

	// An override of a fallback price, including an explicit zero, must not
	// mutate or leak into a later request using another alias of the same card.
	zero := 0.0
	price, err := billing.GetModelPricingWithChannel("grok-build-latest", &ChannelModelPricing{InputPrice: &zero})
	require.NoError(t, err)
	require.Zero(t, price.InputPricePerToken)
	price, err = billing.GetModelPricing("grok-build-0.1")
	require.NoError(t, err)
	require.Equal(t, 1e-6, price.InputPricePerToken)
}

func TestGrokT27LongContextGroupGate(t *testing.T) {
	billing := NewBillingService(&config.Config{}, nil)
	repo := &longContextGroupRepo{groups: map[int64]*Group{
		1: {ID: 1, LongContextPricingEnabled: true},
		2: {ID: 2, LongContextPricingEnabled: false},
	}}
	resolver := NewModelPricingResolver(nil, billing, repo)
	cost := func(groupID int64, input int) *CostBreakdown {
		c, err := billing.CalculateCostUnified(CostInput{
			Ctx: context.Background(), Model: "grok-build-latest", GroupID: &groupID,
			Tokens:         UsageTokens{InputTokens: input, CacheReadTokens: 50_000, OutputTokens: 1_000},
			RateMultiplier: 1, Resolver: resolver,
		})
		require.NoError(t, err)
		return c
	}
	on := cost(1, 150_000)
	require.InDelta(t, .3, on.InputCost, 1e-12)
	require.InDelta(t, .02, on.CacheReadCost, 1e-12)
	require.InDelta(t, .004, on.OutputCost, 1e-12)
	require.InDelta(t, .162, cost(2, 150_000).ActualCost, 1e-12)
	require.InDelta(t, .161999, cost(1, 149_999).ActualCost, 1e-12)
}
