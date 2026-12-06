package service

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

// alphaSearchRateRepoStub 返回可变的用户专属分组倍率，用于验证报价固定与结算重解析的差异。
type alphaSearchRateRepoStub struct {
	UserGroupRateRepository
	rate *float64
}

func (s *alphaSearchRateRepoStub) GetByUserAndGroup(_ context.Context, _, _ int64) (*float64, error) {
	return s.rate, nil
}

func alphaSearchTestFloat(v float64) *float64 { return &v }

func TestOpenAIRecordUsageBillsWebSearchCallsPerRequest(t *testing.T) {
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)

	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID:      "web_search_billing",
			Model:          "gpt-5.1",
			WebSearchCalls: 2,
		},
		APIKey:  &APIKey{ID: 501},
		User:    &User{ID: 601},
		Account: &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
	})

	require.NoError(t, err)
	require.NotNil(t, usageRepo.lastLog)
	require.NotNil(t, usageRepo.lastLog.BillingMode)
	require.Equal(t, "per_request", *usageRepo.lastLog.BillingMode)
	require.InDelta(t, 0.02, usageRepo.lastLog.TotalCost, 1e-12)
	// cfg default rate multiplier in the test helper is 1.1.
	require.InDelta(t, 0.022, usageRepo.lastLog.ActualCost, 1e-12)
	require.InDelta(t, 1.1, usageRepo.lastLog.RateMultiplier, 1e-12)
	require.Equal(t, 0, usageRepo.lastLog.InputTokens)
	require.Equal(t, 0, usageRepo.lastLog.OutputTokens)
	require.Equal(t, 1, billingRepo.calls)
	require.InDelta(t, 0.022, billingRepo.lastCmd.BalanceCost, 1e-12)
}

func TestOpenAIRecordUsageAlphaSearchQuotePinsPriceAndRate(t *testing.T) {
	ctx := context.Background()
	groupID := int64(9)
	price := decimal.RequireFromString("0.25")
	key := &APIKey{ID: 501, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformOpenAI, RateMultiplier: 1, WebSearchPricePerCall: &price}}
	rates := &alphaSearchRateRepoStub{rate: alphaSearchTestFloat(2.0)}
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, rates)

	quote, err := svc.QuoteAlphaSearch(ctx, key, 601)
	require.NoError(t, err)
	require.InDelta(t, 0.50, quote.Charge(), 1e-12) // 0.25 per call × 1 call × rate 2.0

	// Both inputs change after admission; settlement must use neither new value.
	newPrice := decimal.RequireFromString("0.75")
	key.Group.WebSearchPricePerCall = &newPrice
	rates.rate = alphaSearchTestFloat(3.0)
	svc.userGroupRateResolver.cache.Delete("601:9")

	err = svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
		Result:           &OpenAIForwardResult{RequestID: "alpha_pinned", Model: "gpt-5.1", WebSearchCalls: 1},
		APIKey:           key,
		User:             &User{ID: 601},
		Account:          &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		AlphaSearchQuote: quote,
	})
	require.NoError(t, err)
	require.InDelta(t, 0.25, usageRepo.lastLog.TotalCost, 1e-12)
	require.InDelta(t, 0.50, usageRepo.lastLog.ActualCost, 1e-12)
	require.InDelta(t, 2.0, usageRepo.lastLog.RateMultiplier, 1e-12)
	require.InDelta(t, quote.Charge(), billingRepo.lastCmd.BalanceCost, 1e-12)
}

func TestOpenAIRecordUsageWithoutAlphaSearchQuoteUsesCurrentUserRate(t *testing.T) {
	groupID := int64(9)
	key := &APIKey{ID: 501, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformOpenAI, RateMultiplier: 1}}
	rates := &alphaSearchRateRepoStub{rate: alphaSearchTestFloat(3.0)}
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, rates)

	require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result:  &OpenAIForwardResult{RequestID: "alpha_unpinned", Model: "gpt-5.1", WebSearchCalls: 1},
		APIKey:  key,
		User:    &User{ID: 601},
		Account: &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
	}))
	require.InDelta(t, 0.03, usageRepo.lastLog.ActualCost, 1e-12)
}

// V07-AC36: an explicit group price of 0.005 overrides the 0.01 default, both when the
// admission quote is pinned and when settlement resolves the price from the group.
func TestOpenAIRecordUsageExplicitGroupWebSearchPrice0005OverridesDefault(t *testing.T) {
	ctx := context.Background()
	groupID := int64(9)
	price := decimal.RequireFromString("0.005")
	key := &APIKey{ID: 501, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformOpenAI, RateMultiplier: 1, WebSearchPricePerCall: &price}}
	rates := &alphaSearchRateRepoStub{rate: alphaSearchTestFloat(2.0)}
	account := &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

	t.Run("pinned quote", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
		svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, rates)

		quote, err := svc.QuoteAlphaSearch(ctx, key, 601)
		require.NoError(t, err)
		require.InDelta(t, 0.01, quote.Charge(), 1e-12) // 0.005 × 1 quoted call × rate 2.0

		require.NoError(t, svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
			Result:           &OpenAIForwardResult{RequestID: "alpha_0005_pinned", Model: "gpt-5.1", WebSearchCalls: 1},
			APIKey:           key,
			User:             &User{ID: 601},
			Account:          account,
			AlphaSearchQuote: quote,
		}))
		require.NotNil(t, usageRepo.lastLog.BillingMode)
		require.Equal(t, "per_request", *usageRepo.lastLog.BillingMode)
		require.InDelta(t, 0.005, usageRepo.lastLog.TotalCost, 1e-12)
		require.InDelta(t, 0.01, usageRepo.lastLog.ActualCost, 1e-12)
		require.InDelta(t, 2.0, usageRepo.lastLog.RateMultiplier, 1e-12)
		require.Equal(t, 1, billingRepo.calls)
		require.InDelta(t, 0.01, billingRepo.lastCmd.BalanceCost, 1e-12)
	})

	t.Run("unpinned settlement", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
		svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, rates)

		require.NoError(t, svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
			Result:  &OpenAIForwardResult{RequestID: "alpha_0005_unpinned", Model: "gpt-5.1", WebSearchCalls: 3},
			APIKey:  key,
			User:    &User{ID: 601},
			Account: account,
		}))
		require.InDelta(t, 0.015, usageRepo.lastLog.TotalCost, 1e-12)
		require.InDelta(t, 0.03, usageRepo.lastLog.ActualCost, 1e-12)
		require.InDelta(t, 0.03, billingRepo.lastCmd.BalanceCost, 1e-12)
	})

	t.Run("unset group price falls back to 0.01 default", func(t *testing.T) {
		defaultKey := &APIKey{ID: 501, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformOpenAI, RateMultiplier: 1}}
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
		svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, rates)

		require.NoError(t, svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
			Result:  &OpenAIForwardResult{RequestID: "alpha_default_price", Model: "gpt-5.1", WebSearchCalls: 3},
			APIKey:  defaultKey,
			User:    &User{ID: 601},
			Account: account,
		}))
		require.InDelta(t, 0.03, usageRepo.lastLog.TotalCost, 1e-12)
		require.InDelta(t, 0.06, usageRepo.lastLog.ActualCost, 1e-12)
	})
}

func TestOpenAIRecordUsageAlphaSearchQuoteRejectsCallCountMismatch(t *testing.T) {
	groupID := int64(9)
	key := &APIKey{ID: 501, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformOpenAI, RateMultiplier: 1}}
	usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
	billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	quote, err := svc.QuoteAlphaSearch(context.Background(), key, 601)
	require.NoError(t, err)

	err = svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result:           &OpenAIForwardResult{RequestID: "alpha_mismatch", Model: "gpt-5.1", WebSearchCalls: 2},
		APIKey:           key,
		User:             &User{ID: 601},
		Account:          &Account{ID: 701, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		AlphaSearchQuote: quote,
	})
	require.Error(t, err)
	require.Equal(t, 0, billingRepo.calls)
}

func TestBillingServiceCalculateWebSearchCostZeroCallsIsFree(t *testing.T) {
	cost := NewBillingService(nil, nil).CalculateWebSearchCost(0, 2)
	require.Equal(t, 0.0, cost.TotalCost)
	require.Equal(t, 0.0, cost.ActualCost)
}
