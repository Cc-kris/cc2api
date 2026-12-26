//go:build integration || t14acceptance

package repository

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Both opt-in entrypoints use a disposable database. Integration allocates an
// isolated database on the harness fixture; t14acceptance owns a local cluster.
func TestT14IntervalMultiplierPersistenceAndMigrationReplay(t *testing.T) {
	db := t14MigrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, ApplyMigrations(ctx, db), "migration runner must support a second pass")

	ptr := func(value float64) *float64 { return &value }
	interval := service.PricingInterval{InputMultiplier: ptr(1.123456), OutputMultiplier: ptr(2), CacheWriteMultiplier: ptr(3), CacheReadMultiplier: ptr(999999.999999)}
	pricing := service.ChannelModelPricing{
		Platform: service.PlatformAnthropic, Models: []string{"t14-synthetic-model"}, BillingMode: service.BillingModeToken,
		InputPrice: ptr(0.001), OutputPrice: ptr(0.002), CacheWritePrice: ptr(0.003), CacheWrite1hPrice: ptr(0.004), CacheReadPrice: ptr(0.0001),
		TimePricing:    &service.TimePricingConfig{Timezone: "UTC", WeekdaysOnly: true, Periods: []service.TimePricingPeriod{{StartMinute: 540, EndMinute: 1080, Multiplier: 2}}},
		FastMultiplier: ptr(1.5), FlexMultiplier: ptr(0.5), Intervals: []service.PricingInterval{interval},
	}
	channel := &service.Channel{
		Name: "T14 synthetic acceptance", Status: service.StatusActive, BillingModelSource: "requested",
		ModelPricing:             []service.ChannelModelPricing{pricing},
		AccountStatsPricingRules: []service.AccountStatsPricingRule{{Name: "synthetic", GroupIDs: []int64{}, AccountIDs: []int64{}, Pricing: []service.ChannelModelPricing{pricing}}},
	}
	repo := NewChannelRepository(db)
	require.NoError(t, repo.Create(ctx, channel))
	assertInterval := func(actual service.PricingInterval, want service.PricingInterval) {
		t.Helper()
		require.Equal(t, want.InputMultiplier, actual.InputMultiplier)
		require.Equal(t, want.OutputMultiplier, actual.OutputMultiplier)
		require.Equal(t, want.CacheWriteMultiplier, actual.CacheWriteMultiplier)
		require.Equal(t, want.CacheReadMultiplier, actual.CacheReadMultiplier)
	}
	loaded, err := repo.GetByID(ctx, channel.ID)
	require.NoError(t, err)
	require.Len(t, loaded.ModelPricing, 1)
	require.Len(t, loaded.AccountStatsPricingRules, 1)
	assertInterval(loaded.ModelPricing[0].Intervals[0], interval)
	assertInterval(loaded.AccountStatsPricingRules[0].Pricing[0].Intervals[0], interval)
	require.Equal(t, pricing.TimePricing, loaded.ModelPricing[0].TimePricing)
	require.Equal(t, pricing.FastMultiplier, loaded.ModelPricing[0].FastMultiplier)
	require.Equal(t, pricing.FlexMultiplier, loaded.ModelPricing[0].FlexMultiplier)

	migration, err := os.ReadFile("../../migrations/334_channel_pricing_interval_multipliers.sql")
	require.NoError(t, err)
	for range 2 {
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, string(migration))
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	}
	for _, table := range []string{"channel_pricing_intervals", "channel_account_stats_pricing_intervals"} {
		for _, column := range []string{"input_multiplier", "output_multiplier", "cache_write_multiplier", "cache_read_multiplier"} {
			for _, invalid := range []string{"0", "-1", "'NaN'", "'Infinity'", "'-Infinity'", "1000000"} {
				_, err := db.ExecContext(ctx, "UPDATE "+table+" SET "+column+" = "+invalid)
				require.Error(t, err, "%s.%s must reject %s", table, column, invalid)
			}
		}
	}
	loaded, err = repo.GetByID(ctx, channel.ID)
	require.NoError(t, err)
	assertInterval(loaded.ModelPricing[0].Intervals[0], interval)
	assertInterval(loaded.AccountStatsPricingRules[0].Pricing[0].Intervals[0], interval)

	// Updates replace nested rows transactionally. NULL must also survive reload.
	updated := service.PricingInterval{InputMultiplier: ptr(4), CacheReadMultiplier: ptr(0.000001)}
	loaded.ModelPricing[0].Intervals = []service.PricingInterval{updated}
	loaded.AccountStatsPricingRules[0].Pricing[0].Intervals = []service.PricingInterval{updated}
	require.NoError(t, repo.Update(ctx, loaded))
	loaded, err = repo.GetByID(ctx, channel.ID)
	require.NoError(t, err)
	assertInterval(loaded.ModelPricing[0].Intervals[0], updated)
	assertInterval(loaded.AccountStatsPricingRules[0].Pricing[0].Intervals[0], updated)
}
