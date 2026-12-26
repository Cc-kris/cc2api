//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestAC126Fix4ImageSizeFallbackIgnoresContextTokens(t *testing.T) {
	group, channels, resolver, billing, _ := ac126Fix3Fixture(t)
	groupID := group.ID
	resolved := resolver.Resolve(context.Background(), PricingInput{Model: ac126Fix3Model, GroupID: &groupID})
	require.Equal(t, BillingModeImage, resolved.Mode)

	log := &UsageLog{ImageCount: 1, ImageSize: testPtrString("1K"), InputTokens: 1, RateMultiplier: 2, BillingMode: testPtrString(string(BillingModeImage))}
	legacy, err := billing.CalculateCostUnified(CostInput{
		Ctx: context.Background(), Model: ac126Fix3Model, GroupID: &groupID,
		Tokens: UsageTokens{InputTokens: 1}, RequestCount: 1, SizeTier: "1K", RateMultiplier: 2,
		Resolver: resolver, Resolved: resolved,
	})
	require.NoError(t, err)
	require.InDelta(t, 0.20, legacy.TotalCost, 1e-9)
	require.InDelta(t, 0.40, legacy.ActualCost, 1e-9, "explicit 1K has no exact channel tier and falls back to default despite nonzero token usage")

	v2, err := CalculateUnifiedSalesPricingCost(context.Background(), billing, resolver, resolved, &groupID, ac126Fix3Model, log, decimal.NewFromFloat(2))
	require.NoError(t, err)
	require.InDelta(t, 0.20, v2.TotalCost, 1e-9)
	require.InDelta(t, 0.40, v2.ActualCost, 1e-9)

	// With no size tier, context-based token fallback remains available by design.
	contextCost, err := billing.CalculateCostUnified(CostInput{
		Ctx: context.Background(), Model: ac126Fix3Model, GroupID: &groupID,
		Tokens: UsageTokens{InputTokens: 1}, RequestCount: 1, RateMultiplier: 2,
		Resolver: resolver, Resolved: resolved,
	})
	require.NoError(t, err)
	require.InDelta(t, 0.30, contextCost.TotalCost, 1e-9)
	require.InDelta(t, 0.60, contextCost.ActualCost, 1e-9, "empty size retains the existing context-based tier fallback")

	// Both paths resolve the same complete channel pricing; group image prices remain fallback only.
	require.NotNil(t, channels)
}
