package service

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

// V09-T14 acceptance gap: interval multipliers for input/output/cache-write/cache-read,
// explicit absolute zero override, NULL fallback, 1h cache-write multiplier, and validation.
// Fake in-process fixtures only; no network access.
//
// Note: interval matching uses totalContext = InputTokens + CacheReadTokens and requires
// totalContext > MinTokens. Fixtures therefore need non-zero input tokens, otherwise the
// interval silently does not match and the catalog base price is used.

func intervalMultCost(t *testing.T, pricing ChannelModelPricing, tokens UsageTokens) float64 {
	t.Helper()
	billing, resolver := cacheWrite1hTestResolver(t, pricing)
	gid := int64(1)
	resolved := resolver.Resolve(context.Background(), PricingInput{Model: "claude-sonnet-4-6", GroupID: &gid})
	require.Equal(t, PricingSourceChannel, resolved.Source)
	cost, err := billing.CalculateCostUnified(CostInput{
		Ctx: context.Background(), Model: "claude-sonnet-4-6", GroupID: &gid,
		Tokens: tokens, RateMultiplier: 1, Resolver: resolver, Resolved: resolved,
	})
	require.NoError(t, err)
	return cost.ActualCost
}

// Catalog base (claude-sonnet-4-6 fixture): input 3e-6, output 1.5e-5, cache write 5m 3.75e-6,
// cache write 1h 6e-6, cache read 3e-7.
func TestIntervalMultipliers_AllFourApplyToCatalogBase(t *testing.T) {
	pricing := ChannelModelPricing{Intervals: []PricingInterval{{
		MinTokens:            0,
		InputMultiplier:      f64(3),
		OutputMultiplier:     f64(0.5),
		CacheWriteMultiplier: f64(1.5),
		CacheReadMultiplier:  f64(4),
	}}}
	tokens := UsageTokens{
		InputTokens:           1000,
		OutputTokens:          100,
		CacheCreationTokens:   20000,
		CacheCreation5mTokens: 10000,
		CacheCreation1hTokens: 10000,
		CacheReadTokens:       5000,
	}
	want := 1000*3e-6*3 + 100*1.5e-5*0.5 + 10000*3.75e-6*1.5 + 10000*6e-6*1.5 + 5000*3e-7*4
	require.InDelta(t, want, intervalMultCost(t, pricing, tokens), 1e-12)
}

// Explicit absolute price, including zero, wins over a configured multiplier.
func TestIntervalMultiplier_ExplicitZeroAbsolutePriceWins(t *testing.T) {
	pricing := ChannelModelPricing{Intervals: []PricingInterval{{
		MinTokens:       0,
		InputPrice:      f64(0),
		InputMultiplier: f64(2),
		OutputPrice:     f64(1.5e-5),
	}}}
	tokens := UsageTokens{InputTokens: 1000, OutputTokens: 100}
	require.InDelta(t, 100*1.5e-5, intervalMultCost(t, pricing, tokens), 1e-12, "input price 0 must not be replaced by 2x base")
}

// NULL multiplier keeps prior behavior: no derived price is produced for the missing component.
func TestIntervalMultiplier_NullFallbackPreservesPriorBehavior(t *testing.T) {
	pricing := ChannelModelPricing{Intervals: []PricingInterval{{
		MinTokens:   0,
		OutputPrice: f64(1.5e-5),
	}}}
	tokens := UsageTokens{InputTokens: 1000, OutputTokens: 100}
	require.InDelta(t, 100*1.5e-5, intervalMultCost(t, pricing, tokens), 1e-12, "no input_multiplier means no derived input price")
}

// CacheWriteMultiplier without an absolute 1h price applies to both 5m and 1h cache writes.
func TestIntervalMultiplier_CacheWriteAppliesToOneHour(t *testing.T) {
	pricing := ChannelModelPricing{Intervals: []PricingInterval{{
		MinTokens:            0,
		InputPrice:           f64(3e-6),
		OutputPrice:          f64(1.5e-5),
		CacheWriteMultiplier: f64(2),
	}}}
	tokens := UsageTokens{
		InputTokens:           1000,
		OutputTokens:          100,
		CacheCreationTokens:   20000,
		CacheCreation5mTokens: 10000,
		CacheCreation1hTokens: 10000,
	}
	want := 1000*3e-6 + 10000*3.75e-6*2 + 10000*6e-6*2 + 100*1.5e-5
	require.InDelta(t, want, intervalMultCost(t, pricing, tokens), 1e-12)
}

// An explicit 1h absolute price of zero wins over CacheWriteMultiplier for the 1h tier only.
func TestIntervalMultiplier_ExplicitZeroOneHourWinsOverMultiplier(t *testing.T) {
	pricing := ChannelModelPricing{Intervals: []PricingInterval{{
		MinTokens:            0,
		InputPrice:           f64(3e-6),
		OutputPrice:          f64(1.5e-5),
		CacheWriteMultiplier: f64(2),
		CacheWrite1hPrice:    f64(0),
	}}}
	tokens := UsageTokens{
		InputTokens:           1000,
		OutputTokens:          100,
		CacheCreationTokens:   20000,
		CacheCreation5mTokens: 10000,
		CacheCreation1hTokens: 10000,
	}
	want := 1000*3e-6 + 10000*3.75e-6*2 + 0 + 100*1.5e-5
	require.InDelta(t, want, intervalMultCost(t, pricing, tokens), 1e-12)
}

// validateIntervalMultiplier: finite, > 0, <= 999999.999999, at most 6 decimal places.
func TestValidateIntervalMultiplier(t *testing.T) {
	cases := []struct {
		name    string
		value   *float64
		wantErr bool
	}{
		{"nil allowed", nil, false},
		{"six decimals allowed", f64(1.123456), false},
		{"upper bound allowed", f64(999999.999999), false},
		{"zero rejected", f64(0), true},
		{"negative rejected", f64(-1), true},
		{"NaN rejected", f64(math.NaN()), true},
		{"Inf rejected", f64(math.Inf(1)), true},
		{"above upper bound rejected", f64(1000000), true},
		{"seven decimals rejected", f64(0.0000001), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateIntervalMultiplier(tc.value, "cache_write_multiplier")
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TimePricingConfig.Validate rejects missing or unknown IANA timezones.
func TestTimePricingConfigValidate_Timezone(t *testing.T) {
	periods := []TimePricingPeriod{{StartMinute: 540, EndMinute: 1080, Multiplier: 2}}
	require.NoError(t, (&TimePricingConfig{Timezone: "Asia/Shanghai", Periods: periods}).Validate())
	require.Error(t, (&TimePricingConfig{Timezone: "", Periods: periods}).Validate())
	require.Error(t, (&TimePricingConfig{Timezone: "Not/AZone", Periods: periods}).Validate())
}
