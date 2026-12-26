package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

// Synthetic fixtures only: 2026-12-12 is a Saturday, 2026-12-14 is a Monday (UTC).
func TestTimePricingWeekdaysOnlyGate(t *testing.T) {
	saturday := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	monday := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	periods := []TimePricingPeriod{{StartMinute: 540, EndMinute: 1080, Multiplier: 2}}

	weekdaysOnly := &ChannelModelPricing{TimePricing: &TimePricingConfig{Timezone: "UTC", WeekdaysOnly: true, Periods: periods}}
	if got := weekdaysOnly.MultiplierAt(saturday, ""); got != 1 {
		t.Fatalf("weekdays_only Saturday multiplier = %v, want 1", got)
	}
	if got := weekdaysOnly.MultiplierAt(monday, ""); got != 2 {
		t.Fatalf("weekdays_only Monday multiplier = %v, want 2", got)
	}

	allDays := &ChannelModelPricing{TimePricing: &TimePricingConfig{Timezone: "UTC", WeekdaysOnly: false, Periods: periods}}
	if got := allDays.MultiplierAt(saturday, ""); got != 2 {
		t.Fatalf("weekdays_only=false Saturday multiplier = %v, want 2", got)
	}
}

func TestTimePricingFastTierComposesWithPeriod(t *testing.T) {
	monday := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	fast := 1.5
	p := &ChannelModelPricing{
		TimePricing:    &TimePricingConfig{Timezone: "UTC", Periods: []TimePricingPeriod{{StartMinute: 540, EndMinute: 1080, Multiplier: 2}}},
		FastMultiplier: &fast,
	}
	if got := p.MultiplierAt(monday, "fast"); got != 3 {
		t.Fatalf("period 2x * fast 1.5x = %v, want 3", got)
	}
}

func TestTimePricingLegacyJSONCompatible(t *testing.T) {
	legacy := `{"timezone":"UTC","periods":[{"start_minute":540,"end_minute":1080,"multiplier":2}]}`
	var cfg TimePricingConfig
	if err := json.Unmarshal([]byte(legacy), &cfg); err != nil {
		t.Fatalf("unmarshal legacy: %v", err)
	}
	if cfg.WeekdaysOnly {
		t.Fatalf("legacy JSON without key must decode weekdays_only=false")
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(out), "weekdays_only") {
		t.Fatalf("weekdays_only must be omitted when false, got %s", out)
	}
	p := &ChannelModelPricing{TimePricing: &cfg}
	monday := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	saturday := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	if got := p.MultiplierAt(monday, ""); got != 2 {
		t.Fatalf("legacy Monday multiplier = %v, want 2", got)
	}
	if got := p.MultiplierAt(saturday, ""); got != 2 {
		t.Fatalf("legacy Saturday multiplier = %v, want 2 (no weekday gate)", got)
	}
}

// V09-AC27 disclosure probe: a Saturday billing turn must still disclose the
// weekdays_only schedule and show standard (undoubled) display prices.
func TestT14ModelSquareWeekendDisclosureKeepsScheduleAndStandardPrice(t *testing.T) {
	pricing := ChannelModelPricing{
		Intervals: []PricingInterval{{InputMultiplier: f64(2), OutputPrice: f64(0), CacheWriteMultiplier: f64(3), CacheReadMultiplier: f64(4)}},
		TimePricing: &TimePricingConfig{Timezone: "Asia/Shanghai", WeekdaysOnly: true,
			Periods: []TimePricingPeriod{{StartMinute: 540, EndMinute: 1080, Multiplier: 2}}},
	}
	_, resolver := cacheWrite1hTestResolver(t, pricing)
	groupID := int64(1)
	saturday, err := time.Parse(time.RFC3339, "2026-01-03T02:00:00Z") // Saturday 10:00 Asia/Shanghai
	require.NoError(t, err)
	resolved := resolver.Resolve(context.Background(), PricingInput{
		Model: "claude-sonnet-4-6", GroupID: &groupID, RequestStartedAt: saturday,
	})
	require.Equal(t, 1.0, resolved.TimeMultiplier, "weekend billing multiplier must be 1")

	schedule := modelSquareTimePricing(resolved.TimePricing)
	require.NotNil(t, schedule, "weekend turn must still disclose the schedule")
	require.True(t, schedule.WeekdaysOnly)
	require.Len(t, schedule.Periods, 1)
	require.Equal(t, 540, schedule.Periods[0].StartMinute)

	view, err := BuildModelPriceView(modelSquarePricingWithoutTimeMultiplier(resolved), decimal.NewFromInt(1))
	require.NoError(t, err)
	require.Len(t, view.Tiers, 1)
	require.True(t, view.Tiers[0].Input.Original.Equal(decimal.RequireFromString("6")), "display stays at base×interval multiplier, got %s", view.Tiers[0].Input.Original)
}
