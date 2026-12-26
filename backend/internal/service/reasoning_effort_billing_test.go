//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// V09-R10: one reasoning-effort multiplier per token-billed request.
// Precedence is group > channel > 1, the two sources are never multiplied,
// and only the final forwarded effort selects the multiplier.

func newReasoningEffortBillingService(t *testing.T) *BillingService {
	t.Helper()
	prices := map[string]*ModelPricing{
		"claude-opus-4.5": {
			InputPricePerToken:  5e-6,
			OutputPricePerToken: 25e-6,
		},
	}
	return &BillingService{cfg: &config.Config{}, fallbackPrices: prices}
}

func reasoningResolved(group, channel map[string]float64) *ResolvedPricing {
	return &ResolvedPricing{
		Mode:                              BillingModeToken,
		GroupReasoningEffortMultipliers:   group,
		ChannelReasoningEffortMultipliers: channel,
	}
}

func TestReasoningEffortMultiplier_PrecedenceAndResolution(t *testing.T) {
	r := reasoningResolved(
		map[string]float64{"high": 3},
		map[string]float64{"high": 7, "low": 2},
	)
	require.Equal(t, 3.0, r.ReasoningEffortMultiplier("high"), "group wins")
	require.Equal(t, 2.0, r.ReasoningEffortMultiplier("low"), "channel applies when group omits the key")
	require.Equal(t, 1.0, r.ReasoningEffortMultiplier("max"), "unconfigured effort is 1")
	require.Equal(t, 1.0, r.ReasoningEffortMultiplier(""), "empty effort is 1")
	require.Equal(t, 3.0, r.ReasoningEffortMultiplier("  HIGH "), "effort lookup trims and lowercases")
	require.Equal(t, 3.0, r.ReasoningEffortMultiplier("high"), "group+channel never multiply (3, not 21)")

	var nilResolved *ResolvedPricing
	require.Equal(t, 1.0, nilResolved.ReasoningEffortMultiplier("high"))
}

func TestCalculateCostUnified_ReasoningEffortAppliesOnceToTokenBilling(t *testing.T) {
	svc := newReasoningEffortBillingService(t)
	tokens := UsageTokens{InputTokens: 1000, OutputTokens: 500}

	baseline, err := svc.CalculateCostUnified(CostInput{
		Ctx:      context.Background(),
		Model:    "claude-opus-4.5",
		Tokens:   tokens,
		Resolved: reasoningResolved(nil, nil),
	})
	require.NoError(t, err)

	multiplied, err := svc.CalculateCostUnified(CostInput{
		Ctx:             context.Background(),
		Model:           "claude-opus-4.5",
		Tokens:          tokens,
		ReasoningEffort: "high",
		Resolved: reasoningResolved(
			map[string]float64{"high": 2},
			map[string]float64{"high": 5},
		),
	})
	require.NoError(t, err)

	require.InDelta(t, baseline.ActualCost*2, multiplied.ActualCost, 1e-12, "group 2x applies once, channel 5x is ignored")
	require.InDelta(t, baseline.TotalCost, multiplied.TotalCost, 1e-12, "list-price breakdown is untouched")
}

func TestCalculateCostUnified_ReasoningEffortIgnoresUnconfiguredEffort(t *testing.T) {
	svc := newReasoningEffortBillingService(t)
	tokens := UsageTokens{InputTokens: 100}

	withoutEffort, err := svc.CalculateCostUnified(CostInput{
		Ctx: context.Background(), Model: "claude-opus-4.5", Tokens: tokens,
		Resolved: reasoningResolved(map[string]float64{"high": 2}, nil),
	})
	require.NoError(t, err)

	otherEffort, err := svc.CalculateCostUnified(CostInput{
		Ctx: context.Background(), Model: "claude-opus-4.5", Tokens: tokens,
		ReasoningEffort: "low",
		Resolved:        reasoningResolved(map[string]float64{"high": 2}, nil),
	})
	require.NoError(t, err)
	require.InDelta(t, withoutEffort.ActualCost, otherEffort.ActualCost, 1e-12)
}

func TestCalculateCostUnified_ReasoningEffortNeverTouchesPerRequestBilling(t *testing.T) {
	svc := newReasoningEffortBillingService(t)
	resolved := reasoningResolved(map[string]float64{"high": 3}, map[string]float64{"high": 4})
	resolved.Mode = BillingModePerRequest
	// Production always passes a positive rate multiplier (cfg default 1 * group * user rate);
	// pass 1 here so the assertion isolates the reasoning-effort behaviour.
	resolved.DefaultPerRequestPrice = 0.25

	cost, err := svc.CalculateCostUnified(CostInput{
		Ctx: context.Background(), Model: "claude-opus-4.5", RequestCount: 1,
		ReasoningEffort: "high",
		Resolver:        &ModelPricingResolver{},
		Resolved:        resolved,
		RateMultiplier:  1,
	})
	require.NoError(t, err)
	require.InDelta(t, 0.25, cost.TotalCost, 1e-12, "per-request billing ignores reasoning effort")
	require.InDelta(t, 0.25, cost.ActualCost, 1e-12, "no 3x/4x reasoning multiplier leaks into per-request cost")
}

func TestGroupReasoningEffortMultipliersForModel_CaseInsensitiveLookup(t *testing.T) {
	group := &Group{ModelPricing: map[string]GroupModelPricing{
		"claude-opus-4.5": {ReasoningEffortMultipliers: map[string]string{"high": "1.5", "max": "oops"}},
	}}
	got := groupReasoningEffortMultipliersForModel(group, "Claude-Opus-4.5")
	require.Equal(t, map[string]float64{"high": 1.5}, got, "invalid entries are skipped on read")

	require.Nil(t, groupReasoningEffortMultipliersForModel(group, "claude-sonnet-4"))
	require.Nil(t, groupReasoningEffortMultipliersForModel(nil, "claude-opus-4.5"))
}

func TestModelSquareReasoningEffortSources(t *testing.T) {
	r := reasoningResolved(
		map[string]float64{"high": 3},
		map[string]float64{"high": 7, "low": 2},
	)
	require.Equal(t, map[string]float64{"low": 2, "high": 3}, modelSquareReasoningEffortMultipliers(r))
	require.Equal(t, map[string]string{"high": "group", "low": "channel"}, modelSquareReasoningEffortSources(r))

	empty := reasoningResolved(nil, map[string]float64{})
	require.Nil(t, modelSquareReasoningEffortMultipliers(empty), "nothing configured stays absent from the public payload")
	require.Nil(t, modelSquareReasoningEffortSources(empty))
}

func TestAccountStatsReasoningEffortMultiplier_AppliedOnceOnTokenStats(t *testing.T) {
	bs := newTestBillingServiceWithPrices(map[string]*ModelPricing{
		"claude-sonnet-4": {InputPricePerToken: 3e-6, OutputPricePerToken: 15e-6},
	})
	tokens := UsageTokens{InputTokens: 1000, OutputTokens: 500}
	base := tryModelFilePricing(bs, "claude-sonnet-4", tokens)
	require.NotNil(t, base)

	// 1.5x reasoning effort on a token-priced stats rule = exactly one multiplication.
	statsPricing := &ChannelModelPricing{
		Models:      []string{"claude-sonnet-4"},
		BillingMode: BillingModeToken,
		InputPrice:  ptrFloat(3e-6),
		OutputPrice: ptrFloat(15e-6),
	}
	channel := &Channel{AccountStatsPricingRules: []AccountStatsPricingRule{{
		GroupIDs: []int64{1},
		Pricing:  []ChannelModelPricing{*statsPricing},
	}}}
	got := tryCustomRulesWithBilling(channel, 0, 1, "", "claude-sonnet-4", tokens, 1, nil, PricingInput{ReasoningEffortMultiplier: 1.5})
	require.NotNil(t, got)
	require.InDelta(t, *base*1.5, *got, 1e-12)

	// Per-request stats ignore reasoning effort entirely.
	perRequest := 0.5
	prChannel := &Channel{AccountStatsPricingRules: []AccountStatsPricingRule{{
		GroupIDs: []int64{1},
		Pricing:  []ChannelModelPricing{{Models: []string{"claude-sonnet-4"}, BillingMode: BillingModePerRequest, PerRequestPrice: &perRequest}},
	}}}
	prGot := tryCustomRulesWithBilling(prChannel, 0, 1, "", "claude-sonnet-4", UsageTokens{}, 2, nil, PricingInput{ReasoningEffortMultiplier: 1.5})
	require.NotNil(t, prGot)
	require.InDelta(t, 1.0, *prGot, 1e-12, "per-request stats never use the effort multiplier")
}
