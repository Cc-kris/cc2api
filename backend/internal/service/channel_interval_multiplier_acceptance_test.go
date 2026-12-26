package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestIntervalMultiplierAccountStatsMatchesBillingContext(t *testing.T) {
	upper := 2000
	pricing := ChannelModelPricing{
		Platform: PlatformAnthropic, Models: []string{"claude-sonnet-4-6"}, BillingMode: BillingModeToken,
		Intervals: []PricingInterval{
			{MaxTokens: &upper, InputMultiplier: f64(2), OutputMultiplier: f64(3), CacheWriteMultiplier: f64(4), CacheReadMultiplier: f64(5)},
			{MinTokens: upper, InputMultiplier: f64(20), OutputMultiplier: f64(30), CacheWriteMultiplier: f64(40), CacheReadMultiplier: f64(50)},
		},
	}
	billing, _ := cacheWrite1hTestResolver(t, pricing)
	channel := Channel{
		ID: 1, Status: StatusActive, GroupIDs: []int64{1},
		AccountStatsPricingRules: []AccountStatsPricingRule{{GroupIDs: []int64{1}, Pricing: []ChannelModelPricing{pricing}}},
	}
	channels := NewChannelService(&cacheWrite1hChannelRepo{channel: channel}, nil, nil, nil)
	tokens := UsageTokens{
		InputTokens: 1000, CacheReadTokens: 1000, OutputTokens: 3000,
		CacheCreationTokens: 2000, CacheCreation5mTokens: 1000, CacheCreation1hTokens: 1000,
	}
	cost := resolveAccountStatsCost(context.Background(), channels, billing, 1, 1, "claude-sonnet-4-6", tokens, 1, 123)
	require.NotNil(t, cost)
	require.InDelta(t, intervalMultCost(t, pricing, tokens), *cost, 1e-12)
	require.InDelta(t, 1000*3e-6*2+3000*1.5e-5*3+1000*3.75e-6*4+1000*6e-6*4+1000*3e-7*5, *cost, 1e-12)
}

func TestT14ModelSquareScheduleSerialization(t *testing.T) {
	config := &TimePricingConfig{Timezone: "Asia/Shanghai", WeekdaysOnly: true,
		Periods: []TimePricingPeriod{
			{StartMinute: 1080, EndMinute: 1200, Multiplier: 1.5},
			{StartMinute: 540, EndMinute: 1080, Multiplier: 2},
		}}
	view := modelSquareTimePricing(config)
	require.Equal(t, 540, view.Periods[0].StartMinute)
	require.Equal(t, 1080, config.Periods[0].StartMinute, "disclosure sorting must preserve cached configuration")
	encoded, err := json.Marshal(view)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"weekdays_only":true`)
	config.WeekdaysOnly = false
	encoded, err = json.Marshal(modelSquareTimePricing(config))
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "weekdays_only")
	require.Nil(t, modelSquareTimePricing(nil))
	require.Nil(t, modelSquareTimePricing(&TimePricingConfig{Timezone: "UTC"}))
}

func TestT14ModelSquareIntervalPricesExcludeTimeMultiplier(t *testing.T) {
	pricing := ChannelModelPricing{
		Intervals: []PricingInterval{{InputMultiplier: f64(2), OutputPrice: f64(0), CacheWriteMultiplier: f64(3), CacheReadMultiplier: f64(4)}},
		TimePricing: &TimePricingConfig{Timezone: "Asia/Shanghai", WeekdaysOnly: true,
			Periods: []TimePricingPeriod{{StartMinute: 540, EndMinute: 1080, Multiplier: 2}}},
	}
	_, resolver := cacheWrite1hTestResolver(t, pricing)
	groupID := int64(1)
	at, err := time.Parse(time.RFC3339, "2026-01-05T02:00:00Z")
	require.NoError(t, err)
	resolved := resolver.Resolve(context.Background(), PricingInput{
		Model: "claude-sonnet-4-6", GroupID: &groupID, RequestStartedAt: at,
	})
	require.Equal(t, 2.0, resolved.TimeMultiplier)
	display := modelSquarePricingWithoutTimeMultiplier(resolved)
	view, err := BuildModelPriceView(display, decimal.NewFromInt(1))
	require.NoError(t, err)
	require.Len(t, view.Tiers, 1)
	tier := view.Tiers[0]
	for _, tc := range []struct {
		price *DecimalUnitPrice
		want  string
	}{
		{tier.Input, "6"}, {tier.Output, "0"}, {tier.CacheWrite, "11.25"},
		{tier.CacheWrite1h, "18"}, {tier.CacheRead, "1.2"},
	} {
		require.NotNil(t, tc.price)
		require.True(t, tc.price.Original.Equal(decimal.RequireFromString(tc.want)), "got %s, want %s", tc.price.Original, tc.want)
	}
	require.Equal(t, 2.0, resolved.TimeMultiplier, "display conversion must preserve billing resolution")
	require.Equal(t, f64(2), tier.InputMultiplier)
	require.Equal(t, f64(3), tier.CacheWriteMultiplier)
	require.Equal(t, f64(4), tier.CacheReadMultiplier)
}

func TestIntervalMultiplierAccountStatsExplicitZeroWins(t *testing.T) {
	pricing := &ChannelModelPricing{
		InputPrice: f64(3e-6),
		Intervals:  []PricingInterval{{InputPrice: f64(0), InputMultiplier: f64(2)}},
	}
	cost := calculateTokenStatsCost(pricing, UsageTokens{InputTokens: 1000})
	require.NotNil(t, cost)
	require.Zero(t, *cost)
}

func TestIntervalMultiplierWeekdayTierComposesInBilling(t *testing.T) {
	pricing := ChannelModelPricing{
		InputPrice: f64(3e-6),
		Intervals:  []PricingInterval{{InputMultiplier: f64(2)}},
		TimePricing: &TimePricingConfig{Timezone: "Asia/Shanghai", WeekdaysOnly: true,
			Periods: []TimePricingPeriod{{StartMinute: 540, EndMinute: 1080, Multiplier: 2}}},
		FastMultiplier: f64(1.5), FlexMultiplier: f64(0.5),
	}
	billing, resolver := cacheWrite1hTestResolver(t, pricing)
	groupID := int64(1)
	for _, tc := range []struct {
		name, at, tier string
		factor         float64
	}{
		{"weekday fast", "2026-01-05T02:00:00Z", "priority", 3},
		{"weekend fast", "2026-01-03T02:00:00Z", "priority", 1.5},
		{"weekday flex", "2026-01-05T02:00:00Z", "flex", 1},
		{"weekend flex", "2026-01-03T02:00:00Z", "flex", 0.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, tc.at)
			require.NoError(t, err)
			cost, err := billing.CalculateCostUnified(CostInput{
				Ctx: context.Background(), Model: "claude-sonnet-4-6", GroupID: &groupID,
				Tokens: UsageTokens{InputTokens: 1000}, RateMultiplier: 1,
				ServiceTier: tc.tier, RequestStartedAt: at, Resolver: resolver,
			})
			require.NoError(t, err)
			require.InDelta(t, 1000*3e-6*2*tc.factor, cost.ActualCost, 1e-12)
		})
	}
}
