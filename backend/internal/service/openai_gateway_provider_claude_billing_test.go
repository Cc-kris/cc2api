//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func newSalesPricingSettingService(version SalesPricingVersion) *SettingService {
	return NewSettingService(&salesPricingSettingRepoStub{
		values: map[string]string{
			SettingKeySalesPricingResolverEnabled: "true",
			SettingKeySalesPricingVersion:         string(version),
		},
	}, nil)
}

func TestOpenAIGatewayServiceRecordUsage_AggregatorClaudeUsesDefaultPricingAndFinanceFields(t *testing.T) {
	versions := []SalesPricingVersion{SalesPricingVersionLegacy, SalesPricingVersionShadow, SalesPricingVersionV2}
	for _, version := range versions {
		for _, platform := range []string{PlatformCommandCode, PlatformCline} {
			for _, model := range []string{"claude-sonnet-4-6", "anthropic/claude-sonnet-4-6"} {
				t.Run(string(version)+"/"+platform+"/"+model, func(t *testing.T) {
					usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
					userRepo := &openAIRecordUsageUserRepoStub{}
					svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{}, nil)
					svc.settingService = newSalesPricingSettingService(version)
					group := &Group{ID: 1, Platform: platform, RateMultiplier: 1.1}

					// 挂载带账号统计定价的渠道，验证两平台 usage_logs 正确写入 AccountStatsCost 与 UpstreamCostMultiplier。
					statsIn, statsOut := 1e-6, 2e-6
					cache := newEmptyChannelCache()
					cache.channelByGroupID[group.ID] = &Channel{
						ID:     1,
						Status: StatusActive,
						AccountStatsPricingRules: []AccountStatsPricingRule{
							{
								ID:         1,
								Name:       "provider-stats",
								AccountIDs: []int64{30},
								Pricing: []ChannelModelPricing{
									{
										Models:      []string{model},
										BillingMode: BillingModeToken,
										InputPrice:  &statsIn,
										OutputPrice: &statsOut,
									},
								},
							},
						},
					}
					cache.groupPlatform[group.ID] = platform
					cache.loadedAt = time.Now()
					svc.channelService = &ChannelService{}
					svc.channelService.cache.Store(cache)
					svc.resolver = NewModelPricingResolver(svc.channelService, svc.billingService)

					usage := OpenAIUsage{InputTokens: 1000, OutputTokens: 200}
					expected := expectedOpenAICost(t, svc, model, usage, group.RateMultiplier)
					require.Greater(t, expected.ActualCost, 0.0)

					multiplier := decimal.RequireFromString("1.25")
					input := providerClaudeRecordUsageInput(platform, model, group, usage)
					input.Account.UpstreamCostMultiplier = &multiplier
					input.UpstreamCostMultiplier = &multiplier

					err := svc.RecordUsage(context.Background(), input)

					require.NoError(t, err)
					require.Equal(t, 1, usageRepo.calls)
					require.NotNil(t, usageRepo.lastLog)
					require.Equal(t, usage.InputTokens, usageRepo.lastLog.InputTokens)
					require.Equal(t, usage.OutputTokens, usageRepo.lastLog.OutputTokens)
					require.InDelta(t, expected.TotalCost, usageRepo.lastLog.TotalCost, 1e-12)
					require.InDelta(t, expected.ActualCost, usageRepo.lastLog.ActualCost, 1e-12)
					require.Equal(t, 1, userRepo.deductCalls)
					require.InDelta(t, expected.ActualCost, userRepo.lastAmount, 1e-12)

					// 财务字段回归：UpstreamCostMultiplier 与 AccountStatsCost 均正确落账。
					require.NotNil(t, usageRepo.lastLog.UpstreamCostMultiplier)
					require.True(t, usageRepo.lastLog.UpstreamCostMultiplier.Equal(multiplier))
					require.NotNil(t, usageRepo.lastLog.AccountStatsCost)
					expectedStats := float64(usage.InputTokens)*1e-6 + float64(usage.OutputTokens)*2e-6
					require.InDelta(t, expectedStats, *usageRepo.lastLog.AccountStatsCost, 1e-12)
				})
			}
		}
	}
}

func TestOpenAIGatewayServiceRecordUsage_CNProvidersClaudeRequireExplicitPricing(t *testing.T) {
	versions := []SalesPricingVersion{SalesPricingVersionLegacy, SalesPricingVersionShadow, SalesPricingVersionV2}
	for _, version := range versions {
		for _, platform := range []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
			t.Run(string(version)+"/"+platform, func(t *testing.T) {
				usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
				userRepo := &openAIRecordUsageUserRepoStub{}
				svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{}, nil)
				svc.settingService = newSalesPricingSettingService(version)
				group := &Group{ID: 1, Platform: platform, RateMultiplier: 1.1}

				// 同时配置账号统计定价与上游倍率，验证零成本落账时仍完整保留 usage log 与财务证据。
				statsIn, statsOut := 1e-6, 2e-6
				cache := newEmptyChannelCache()
				cache.channelByGroupID[group.ID] = &Channel{
					ID:     1,
					Status: StatusActive,
					AccountStatsPricingRules: []AccountStatsPricingRule{
						{
							ID:         1,
							Name:       "cn-stats",
							AccountIDs: []int64{30},
							Pricing: []ChannelModelPricing{
								{
									Models:      []string{"claude-sonnet-4-6"},
									BillingMode: BillingModeToken,
									InputPrice:  &statsIn,
									OutputPrice: &statsOut,
								},
							},
						},
					},
				}
				cache.groupPlatform[group.ID] = platform
				cache.loadedAt = time.Now()
				svc.channelService = &ChannelService{}
				svc.channelService.cache.Store(cache)
				svc.resolver = NewModelPricingResolver(svc.channelService, svc.billingService, &compositeBillableGroupRepo{group: group})

				usage := OpenAIUsage{InputTokens: 1000, OutputTokens: 200}
				multiplier := decimal.RequireFromString("1.15")
				input := providerClaudeRecordUsageInput(platform, "claude-sonnet-4-6", group, usage)
				input.OriginalModel = "claude-sonnet-4-6"
				input.Account.UpstreamCostMultiplier = &multiplier
				input.UpstreamCostMultiplier = &multiplier

				err := svc.RecordUsage(context.Background(), input)

				require.NoError(t, err)
				require.Equal(t, 1, usageRepo.calls)
				require.NotNil(t, usageRepo.lastLog)
				require.Equal(t, usage.InputTokens, usageRepo.lastLog.InputTokens)
				require.Equal(t, usage.OutputTokens, usageRepo.lastLog.OutputTokens)
				require.Zero(t, usageRepo.lastLog.TotalCost)
				require.Zero(t, usageRepo.lastLog.ActualCost)
				require.Zero(t, userRepo.deductCalls)
				require.Nil(t, usageRepo.lastLog.SalesPricingShadowDelta, "shadow must not compute default Claude delta")
				require.NotNil(t, usageRepo.lastLog.UpstreamCostMultiplier)
				require.True(t, usageRepo.lastLog.UpstreamCostMultiplier.Equal(multiplier))
				require.NotNil(t, usageRepo.lastLog.AccountStatsCost)
				expectedStats := float64(usage.InputTokens)*1e-6 + float64(usage.OutputTokens)*2e-6
				require.InDelta(t, expectedStats, *usageRepo.lastLog.AccountStatsCost, 1e-12)
			})
		}
	}
}

func TestOpenAIGatewayServiceRecordUsage_CNProviderCompositeAndMetadataOnlyRequireExplicitPricing(t *testing.T) {
	versions := []SalesPricingVersion{SalesPricingVersionLegacy, SalesPricingVersionShadow, SalesPricingVersionV2}
	for _, version := range versions {
		t.Run("composite/"+string(version), func(t *testing.T) {
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			userRepo := &openAIRecordUsageUserRepoStub{}
			svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{}, nil)
			svc.settingService = newSalesPricingSettingService(version)
			group := &Group{ID: 7, Platform: PlatformComposite, RateMultiplier: 1.2}
			svc.resolver = NewModelPricingResolver(nil, svc.billingService, &compositeBillableGroupRepo{group: group})

			usage := OpenAIUsage{InputTokens: 1000, OutputTokens: 200}
			input := providerClaudeRecordUsageInput(PlatformKimi, "claude-sonnet-4-6", group, usage)
			input.OriginalModel = "public-coding-alias"
			input.RequestedPublicModel = "public-coding-alias"
			input.ChannelMappedModel = "claude-sonnet-4-6"

			ctx := withUsagePricingPlatform(context.Background(), PlatformKimi)
			err := svc.RecordUsage(ctx, input)

			require.NoError(t, err)
			require.Equal(t, 1, usageRepo.calls)
			require.NotNil(t, usageRepo.lastLog)
			require.Zero(t, usageRepo.lastLog.TotalCost)
			require.Zero(t, usageRepo.lastLog.ActualCost)
			require.Zero(t, userRepo.deductCalls)
		})

		t.Run("composite_without_platform_ctx/"+string(version), func(t *testing.T) {
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			userRepo := &openAIRecordUsageUserRepoStub{}
			svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{}, nil)
			svc.settingService = newSalesPricingSettingService(version)
			group := &Group{ID: 9, Platform: PlatformComposite, RateMultiplier: 1.2}
			svc.resolver = NewModelPricingResolver(nil, svc.billingService, &compositeBillableGroupRepo{group: group})

			usage := OpenAIUsage{InputTokens: 1000, OutputTokens: 200}
			input := providerClaudeRecordUsageInput(PlatformDeepSeek, "claude-sonnet-4-6", group, usage)
			input.OriginalModel = "public-coding-alias"
			input.RequestedPublicModel = "public-coding-alias"
			input.ChannelMappedModel = "claude-sonnet-4-6"

			err := svc.RecordUsage(context.Background(), input)

			require.NoError(t, err)
			require.Equal(t, 1, usageRepo.calls)
			require.NotNil(t, usageRepo.lastLog)
			require.Zero(t, usageRepo.lastLog.TotalCost)
			require.Zero(t, usageRepo.lastLog.ActualCost)
			require.Zero(t, userRepo.deductCalls)
		})

		t.Run("group_reasoning_metadata_only/"+string(version), func(t *testing.T) {
			usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
			userRepo := &openAIRecordUsageUserRepoStub{}
			svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{}, nil)
			svc.settingService = newSalesPricingSettingService(version)
			group := &Group{
				ID:             8,
				Platform:       PlatformZhipu,
				RateMultiplier: 1.1,
				ModelPricing: map[string]GroupModelPricing{
					"claude-sonnet-4-6": {
						ReasoningEffortMultipliers: map[string]string{"high": "1.5"},
					},
				},
			}
			svc.resolver = NewModelPricingResolver(nil, svc.billingService, &compositeBillableGroupRepo{group: group})

			usage := OpenAIUsage{InputTokens: 1000, OutputTokens: 200}
			input := providerClaudeRecordUsageInput(PlatformZhipu, "claude-sonnet-4-6", group, usage)
			input.OriginalModel = "claude-sonnet-4-6"

			err := svc.RecordUsage(context.Background(), input)

			require.NoError(t, err)
			require.Equal(t, 1, usageRepo.calls)
			require.Zero(t, usageRepo.lastLog.TotalCost)
			require.Zero(t, usageRepo.lastLog.ActualCost)
			require.Zero(t, userRepo.deductCalls)
		})
	}
}

func TestOpenAIGatewayServiceRecordUsage_CNProvidersClaudeHonorExplicitPricing(t *testing.T) {
	const model = "claude-sonnet-4-6"
	versions := []SalesPricingVersion{SalesPricingVersionLegacy, SalesPricingVersionShadow, SalesPricingVersionV2}
	for _, version := range versions {
		for _, platform := range []string{PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
			for _, source := range []string{"group", PricingSourceChannel} {
				t.Run(string(version)+"/"+platform+"/"+source, func(t *testing.T) {
					usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
					userRepo := &openAIRecordUsageUserRepoStub{}
					svc := newOpenAIRecordUsageServiceForTest(usageRepo, userRepo, &openAIRecordUsageSubRepoStub{}, nil)
					svc.settingService = newSalesPricingSettingService(version)
					group := &Group{ID: 1, Platform: platform, RateMultiplier: 1.25}
					inputPrice, outputPrice := 1e-6, 2e-6
					var groupRepo GroupRepository
					if source == "group" {
						group.ModelPricing = map[string]GroupModelPricing{
							model: {
								Input:  "0.000001",
								Output: "0.000002",
							},
						}
						groupRepo = &compositeBillableGroupRepo{group: group}
					} else {
						pricing := ChannelModelPricing{
							Models: []string{model}, BillingMode: BillingModeToken,
							InputPrice: &inputPrice, OutputPrice: &outputPrice,
						}
						cache := newEmptyChannelCache()
						cache.pricingByGroupModel[channelModelKey{groupID: group.ID, platform: platform, model: model}] = &pricing
						cache.channelByGroupID[group.ID] = &Channel{ID: 1, Status: StatusActive}
						cache.groupPlatform[group.ID] = platform
						cache.loadedAt = time.Now()
						svc.channelService = &ChannelService{}
						svc.channelService.cache.Store(cache)
					}
					svc.resolver = NewModelPricingResolver(svc.channelService, svc.billingService, groupRepo)
					usage := OpenAIUsage{InputTokens: 1000, OutputTokens: 200}
					expectedTotal := float64(usage.InputTokens)*inputPrice + float64(usage.OutputTokens)*outputPrice
					expectedActual := expectedTotal * group.RateMultiplier

					input := providerClaudeRecordUsageInput(platform, model, group, usage)
					input.OriginalModel = model
					err := svc.RecordUsage(context.Background(), input)

					require.NoError(t, err)
					require.NotNil(t, usageRepo.lastLog)
					require.InDelta(t, expectedTotal, usageRepo.lastLog.TotalCost, 1e-12)
					require.InDelta(t, expectedActual, usageRepo.lastLog.ActualCost, 1e-12)
					require.Equal(t, 1, userRepo.deductCalls)
					require.InDelta(t, expectedActual, userRepo.lastAmount, 1e-12)
				})
			}
		}
	}
}

func providerClaudeRecordUsageInput(platform, model string, group *Group, usage OpenAIUsage) *OpenAIRecordUsageInput {
	return &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID: "provider_claude_" + platform,
			Model:     model, BillingModel: model, UpstreamModel: model,
			Usage: usage, Duration: time.Second,
		},
		APIKey:  &APIKey{ID: 10, GroupID: &group.ID, Group: group},
		User:    &User{ID: 20},
		Account: &Account{ID: 30, Platform: platform, Type: AccountTypeAPIKey},
	}
}
