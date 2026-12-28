//go:build unit

package service

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestTypeSafeRecordUsage_DefaultAndPerRequestBillingWritesFinanceFields(t *testing.T) {
	t.Run("default input-token fallback writes UpstreamCostMultiplier and AccountStatsCost", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

		groupID := int64(801)
		group := &Group{ID: groupID, Platform: PlatformTypeSafe, RateMultiplier: 1.0}
		statsPerReq := 0.02
		channel := &Channel{
			ID:       901,
			Status:   StatusActive,
			GroupIDs: []int64{groupID},
			AccountStatsPricingRules: []AccountStatsPricingRule{{
				GroupIDs: []int64{groupID},
				Pricing: []ChannelModelPricing{{
					Platform:        PlatformTypeSafe,
					Models:          []string{typesafe.JevLatestModel},
					BillingMode:     BillingModePerRequest,
					PerRequestPrice: &statsPerReq,
				}},
			}},
		}
		cs := newTestChannelServiceForStats(t, channel, groupID, PlatformTypeSafe)
		svc.channelService = cs
		svc.resolver = NewModelPricingResolver(cs, svc.billingService)

		upstreamMul := decimal.RequireFromString("0.8500")
		account := &Account{
			ID:                     701,
			Platform:               PlatformTypeSafe,
			Type:                   AccountTypeAPIKey,
			UpstreamCostMultiplier: &upstreamMul,
		}
		err := svc.RecordUsage(context.Background(), &RecordUsageInput{
			Result: &ForwardResult{
				RequestID:             "req-ts-default",
				Model:                 typesafe.JevLatestModel,
				UpstreamResponseModel: "jev-1.13.0",
				Usage:                 ClaudeUsage{InputTokens: 1_000_000, OutputTokens: 500},
				Duration:              120 * time.Millisecond,
			},
			APIKey:                 &APIKey{ID: 501, GroupID: &groupID, Group: group},
			User:                   &User{ID: 601},
			Account:                account,
			UpstreamCostMultiplier: CloneDecimalSnapshot(account.UpstreamCostMultiplier),
			InboundEndpoint:        "/v1/systemone",
			UpstreamEndpoint:       "/v1/systemone",
			QuotaPlatform:          PlatformTypeSafe,
		})
		require.NoError(t, err)
		require.Equal(t, 1, usageRepo.calls)
		require.NotNil(t, usageRepo.lastLog)
		require.InDelta(t, 0.042, usageRepo.lastLog.TotalCost, 1e-12)
		require.InDelta(t, 0.042, usageRepo.lastLog.ActualCost, 1e-12)
		require.NotNil(t, usageRepo.lastLog.AccountStatsCost)
		require.InDelta(t, 0.02, *usageRepo.lastLog.AccountStatsCost, 1e-12)
		require.NotNil(t, usageRepo.lastLog.UpstreamCostMultiplier)
		require.True(t, upstreamMul.Equal(*usageRepo.lastLog.UpstreamCostMultiplier))
	})

	t.Run("channel per-request pricing bills per request and writes AccountStatsCost and UpstreamCostMultiplier", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

		groupID := int64(802)
		group := &Group{ID: groupID, Platform: PlatformTypeSafe, RateMultiplier: 1.0}
		perReq := 0.05
		channel := &Channel{
			ID:                         902,
			Status:                     StatusActive,
			GroupIDs:                   []int64{groupID},
			ApplyPricingToAccountStats: true,
			ModelPricing: []ChannelModelPricing{{
				ID:              1,
				Platform:        PlatformTypeSafe,
				Models:          []string{typesafe.JevLatestModel},
				BillingMode:     BillingModePerRequest,
				PerRequestPrice: &perReq,
			}},
		}
		cs := newTestChannelServiceForStats(t, channel, groupID, PlatformTypeSafe)
		// Populate channel pricing lookup cache entry for Resolve().
		cache := cs.cache.Load().(*channelCache)
		cache.pricingByGroupModel[channelModelKey{groupID: groupID, platform: PlatformTypeSafe, model: typesafe.JevLatestModel}] = &channel.ModelPricing[0]
		svc.channelService = cs
		svc.resolver = NewModelPricingResolver(cs, svc.billingService)

		upstreamMul := decimal.RequireFromString("0.6000")
		account := &Account{
			ID:                     702,
			Platform:               PlatformTypeSafe,
			Type:                   AccountTypeAPIKey,
			UpstreamCostMultiplier: &upstreamMul,
		}
		err := svc.RecordUsage(context.Background(), &RecordUsageInput{
			Result: &ForwardResult{
				RequestID: "req-ts-per-req",
				Model:     typesafe.JevLatestModel,
				Usage:     ClaudeUsage{InputTokens: 250, OutputTokens: 10},
				Duration:  80 * time.Millisecond,
			},
			APIKey:                 &APIKey{ID: 502, GroupID: &groupID, Group: group},
			User:                   &User{ID: 602},
			Account:                account,
			UpstreamCostMultiplier: CloneDecimalSnapshot(account.UpstreamCostMultiplier),
			InboundEndpoint:        "/v1/systemone",
			UpstreamEndpoint:       "/v1/systemone",
			QuotaPlatform:          PlatformTypeSafe,
		})
		require.NoError(t, err)
		require.Equal(t, 1, usageRepo.calls)
		require.NotNil(t, usageRepo.lastLog)
		require.NotNil(t, usageRepo.lastLog.BillingMode)
		require.Equal(t, string(BillingModePerRequest), *usageRepo.lastLog.BillingMode)
		require.InDelta(t, 0.05, usageRepo.lastLog.TotalCost, 1e-12)
		require.InDelta(t, 0.05, usageRepo.lastLog.ActualCost, 1e-12)
		require.NotNil(t, usageRepo.lastLog.AccountStatsCost)
		require.InDelta(t, 0.05, *usageRepo.lastLog.AccountStatsCost, 1e-12)
		require.NotNil(t, usageRepo.lastLog.UpstreamCostMultiplier)
		require.True(t, upstreamMul.Equal(*usageRepo.lastLog.UpstreamCostMultiplier))
	})

	t.Run("composite alias falls back to jev-latest pricing when unpriced", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

		groupID := int64(803)
		group := &Group{ID: groupID, Platform: PlatformComposite, RateMultiplier: 1.0}
		account := &Account{ID: 703, Platform: PlatformTypeSafe, Type: AccountTypeAPIKey}
		err := svc.RecordUsage(context.Background(), &RecordUsageInput{
			Result: &ForwardResult{
				RequestID: "req-ts-composite-alias",
				Model:     typesafe.JevLatestModel,
				Usage:     ClaudeUsage{InputTokens: 1_000_000},
				Duration:  50 * time.Millisecond,
			},
			APIKey:               &APIKey{ID: 503, GroupID: &groupID, Group: group},
			User:                 &User{ID: 603},
			Account:              account,
			RequestedPublicModel: "custom-judge-alias",
			QuotaPlatform:        PlatformTypeSafe,
		})
		require.NoError(t, err)
		require.NotNil(t, usageRepo.lastLog)
		require.InDelta(t, 0.042, usageRepo.lastLog.TotalCost, 1e-12)
	})

	t.Run("1<<40 tokens are clamped to math.MaxInt32/4 consistently for billing and intra-row INT4-safe usage_logs", func(t *testing.T) {
		usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newGatewayRecordUsageServiceForTest(usageRepo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})

		groupID := int64(804)
		group := &Group{ID: groupID, Platform: PlatformTypeSafe, RateMultiplier: 1.0}
		account := &Account{ID: 704, Platform: PlatformTypeSafe, Type: AccountTypeAPIKey}
		err := svc.RecordUsage(context.Background(), &RecordUsageInput{
			Result: &ForwardResult{
				RequestID: "req-ts-huge-tokens",
				Model:     typesafe.JevLatestModel,
				Usage: ClaudeUsage{
					InputTokens:              1 << 40,
					OutputTokens:             1 << 40,
					CacheCreationInputTokens: 1 << 40,
					CacheReadInputTokens:     1 << 40,
				},
				Duration: 40 * time.Millisecond,
			},
			APIKey:           &APIKey{ID: 504, GroupID: &groupID, Group: group},
			User:             &User{ID: 604},
			Account:          account,
			InboundEndpoint:  "/v1/systemone",
			UpstreamEndpoint: "/v1/systemone",
			QuotaPlatform:    PlatformTypeSafe,
		})
		require.NoError(t, err)
		require.Equal(t, 1, usageRepo.calls)
		require.NotNil(t, usageRepo.lastLog)
		require.Equal(t, maxSystemOneStorageTokensPerField, usageRepo.lastLog.InputTokens)
		require.Equal(t, maxSystemOneStorageTokensPerField, usageRepo.lastLog.OutputTokens)
		require.Equal(t, maxSystemOneStorageTokensPerField, usageRepo.lastLog.CacheCreationTokens)
		require.Equal(t, maxSystemOneStorageTokensPerField, usageRepo.lastLog.CacheReadTokens)

		// All four INT4 token columns combined must remain strictly <= math.MaxInt32.
		rowSum := int64(usageRepo.lastLog.InputTokens) +
			int64(usageRepo.lastLog.OutputTokens) +
			int64(usageRepo.lastLog.CacheCreationTokens) +
			int64(usageRepo.lastLog.CacheReadTokens)
		require.LessOrEqual(t, rowSum, int64(math.MaxInt32))

		// Cost must match the exact clamped usage so billing and persisted rows never diverge.
		expectedCost := float64(maxSystemOneStorageTokensPerField) * 0.042 / 1_000_000.0
		require.InDelta(t, expectedCost, usageRepo.lastLog.TotalCost, 1e-6)
		require.InDelta(t, expectedCost, usageRepo.lastLog.ActualCost, 1e-6)
	})
}
