package service

import (
	"context"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestGrokSearchPricingTokenFailureNotMaskedBySurcharge(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	groupID := int64(8201)
	price := decimal.NewFromInt(10)
	group := &Group{
		ID:               groupID,
		Platform:         PlatformGrok,
		RateMultiplier:   2.0,
		SearchPricePer1K: &price,
	}
	key := &APIKey{ID: 8202, GroupID: &groupID, Group: group}
	user := &User{ID: 8203, Status: StatusActive, Balance: 100}
	account := &Account{ID: 8204, Platform: PlatformGrok, Type: AccountTypeAPIKey}

	t.Run("mixed native search plus unpriced token model fails closed without billing search only", func(t *testing.T) {
		t.Parallel()
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
		// Nil pricing map makes token pricing unavailable even for Grok models.
		svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(
			usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil,
		)
		svc.billingService = NewBillingService(svc.cfg, nil)

		err := svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:             "req_mixed_unpriced",
				Model:                 "grok-imagine-unpriced-fixture",
				BillingModel:          "grok-imagine-unpriced-fixture",
				Usage:                 OpenAIUsage{InputTokens: 500, OutputTokens: 100},
				GrokNativeSearchCount: 2,
			},
			APIKey:  key,
			User:    user,
			Account: account,
		})

		require.Error(t, err, "token pricing failure must not be masked by native search surcharge")
		require.Zero(t, billingRepo.calls, "must not debit balance when token pricing fails")
		require.Zero(t, usageRepo.calls, "must not record partial search-only usage log when token pricing fails")
	})

	t.Run("standalone search succeeds without token pricing", func(t *testing.T) {
		t.Parallel()
		for _, endpoint := range []string{"/v1/web_search", "/v1/x_search"} {
			t.Run(endpoint, func(t *testing.T) {
				t.Parallel()
				usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
				billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
				svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(
					usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil,
				)
				svc.billingService = NewBillingService(svc.cfg, nil)

				quote, err := svc.QuoteGrokStandaloneSearch(ctx, key, user.ID)
				require.NoError(t, err)

				err = svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
					Result: &OpenAIForwardResult{
						RequestID:             "req_standalone_" + endpoint,
						Model:                 "grok-imagine-unpriced-fixture",
						BillingModel:          "grok-imagine-unpriced-fixture",
						Usage:                 OpenAIUsage{InputTokens: 500, OutputTokens: 100},
						GrokNativeSearchCount: 1,
					},
					APIKey:                key,
					User:                  user,
					Account:               account,
					InboundEndpoint:       endpoint,
					StandaloneSearchQuote: quote,
				})

				require.NoError(t, err)
				require.Equal(t, 1, billingRepo.calls)
				require.Equal(t, 1, usageRepo.calls)
				require.InDelta(t, 0.01, usageRepo.lastLog.TotalCost, 1e-12)
				require.InDelta(t, 0.02, usageRepo.lastLog.ActualCost, 1e-12)
				require.Equal(t, "per_request", *usageRepo.lastLog.BillingMode)
			})
		}
	})
}
