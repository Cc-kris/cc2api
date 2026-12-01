//go:build unit

package service

// AC93 (V06 T33): duplicate identical standalone searches are billed
// independently. The acceptance row requires that two identical searches each
// carry their own per-request charge — upstream de-duplication or a shared
// frozen quote must not merge them into one bill.
//
// The test drives the real QuoteGrokStandaloneSearch + RecordUsage path with an
// in-process billing repository stub (no network, no provider, no database).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGrokIdenticalStandaloneSearchesBilledIndependently(t *testing.T) {
	for _, endpoint := range []string{"/v1/x_search", "/v1/web_search"} {
		t.Run(endpoint, func(t *testing.T) {
			ctx := context.Background()
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			billingRepo := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
			svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(
				usageRepo, billingRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil,
			)
			groupID := int64(9)
			group := &Group{ID: groupID, Platform: PlatformGrok, RateMultiplier: 2.5, SearchPricePer1K: grokSearchTestDecimal("10")}
			key := &APIKey{ID: 10, GroupID: &groupID, Group: group}
			user := &User{ID: 20}
			account := &Account{ID: 30, Platform: PlatformGrok, Type: AccountTypeAPIKey}

			// One admitted search, quoted once. Both requests below carry the
			// same quote, the same content and a different upstream request ID.
			quote, err := svc.QuoteGrokStandaloneSearch(ctx, key, user.ID)
			require.NoError(t, err)
			wantCharge := quote.Charge()
			require.Positive(t, wantCharge)

			// Pricing moves after admission; the frozen quote still governs both
			// settlements, so a second debit cannot silently re-price.
			group.SearchPricePer1K, group.RateMultiplier = grokSearchTestDecimal("300"), 4

			for i, requestID := range []string{"dup-search-1", "dup-search-2"} {
				require.NoError(t, svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
					Result: &OpenAIForwardResult{
						RequestID:             requestID,
						Model:                 "unknown-token-model",
						Usage:                 OpenAIUsage{InputTokens: 1000},
						GrokNativeSearchCount: 2,
					},
					APIKey:                key,
					User:                  user,
					Account:               account,
					InboundEndpoint:       endpoint,
					StandaloneSearchQuote: quote,
				}), "identical search %d must settle", i+1)
				require.Equal(t, i+1, billingRepo.calls, "each identical search debits its own request")
				require.Equal(t, i+1, usageRepo.calls, "each identical search writes its own usage log")
				require.InDelta(t, wantCharge, billingRepo.lastCmd.BalanceCost, 1e-9,
					"the full per-request quote is charged again, not the stale balance")
				require.InDelta(t, wantCharge, usageRepo.lastLog.ActualCost, 1e-9)
				require.Equal(t, "per_request", *usageRepo.lastLog.BillingMode)
			}

			require.Equal(t, 2, billingRepo.calls, "duplicate content must not collapse into one debit")
			require.Equal(t, 2, usageRepo.calls)
		})
	}
}
