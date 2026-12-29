package service

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
)

const (
	maxGroupNameRunes            = 100
	duplicateGroupInactiveStatus = "inactive"
)

// duplicateGroupOperationID derives a stable key from the actor, source group,
// and client idempotency key. The raw key is never stored.
func duplicateGroupOperationID(sourceID int64, actorScope, operationKey string) string {
	operationKey = strings.TrimSpace(operationKey)
	if operationKey == "" {
		return ""
	}
	actorScope = strings.TrimSpace(actorScope)
	if actorScope == "" {
		actorScope = "admin:0"
	}
	payload := "admin.groups.duplicate\x00" + actorScope + "\x00" + strconv.FormatInt(sourceID, 10) + "\x00" + operationKey
	digest := sha256.Sum256([]byte(payload))
	return fmt.Sprintf("%x", digest)
}

// duplicateGroupName returns " (Copy)" for the first copy and " (Copy N)" after
// that, truncating the source name so the result fits maxGroupNameRunes.
func duplicateGroupName(sourceName string, copyNumber int) string {
	if copyNumber < 1 {
		copyNumber = 1
	}
	suffix := " (Copy)"
	if copyNumber > 1 {
		suffix = fmt.Sprintf(" (Copy %d)", copyNumber)
	}
	baseRunes := []rune(strings.TrimSpace(sourceName))
	maxBaseRunes := maxGroupNameRunes - len([]rune(suffix))
	if maxBaseRunes < 0 {
		maxBaseRunes = 0
	}
	if len(baseRunes) > maxBaseRunes {
		baseRunes = baseRunes[:maxBaseRunes]
	}
	return string(baseRunes) + suffix
}

func cloneGroupValuePointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneGroupStringSlice(value []string) []string {
	if value == nil {
		return nil
	}
	return append([]string(nil), value...)
}

func cloneGroupModelRouting(value map[string][]int64) map[string][]int64 {
	if value == nil {
		return nil
	}
	cloned := make(map[string][]int64, len(value))
	for model, accountIDs := range value {
		cloned[model] = append([]int64(nil), accountIDs...)
	}
	return cloned
}

func cloneGroupI18n(value GroupI18n) GroupI18n {
	if value == nil {
		return nil
	}
	cloned := make(GroupI18n, len(value))
	for locale, fields := range value {
		if fields == nil {
			cloned[locale] = nil
			continue
		}
		copied := make(map[string]string, len(fields))
		for key, text := range fields {
			copied[key] = text
		}
		cloned[locale] = copied
	}
	return cloned
}

func cloneGroupMessagesDispatchModelConfig(value OpenAIMessagesDispatchModelConfig) OpenAIMessagesDispatchModelConfig {
	cloned := value
	if value.ExactModelMappings != nil {
		cloned.ExactModelMappings = make(map[string]string, len(value.ExactModelMappings))
		for requestedModel, mappedModel := range value.ExactModelMappings {
			cloned.ExactModelMappings[requestedModel] = mappedModel
		}
	}
	return cloned
}

func cloneGroupModelPricing(value map[string]GroupModelPricing) map[string]GroupModelPricing {
	if value == nil {
		return nil
	}
	cloned := make(map[string]GroupModelPricing, len(value))
	for model, rule := range value {
		copied := rule
		if rule.ReasoningEffortMultipliers != nil {
			copied.ReasoningEffortMultipliers = make(map[string]string, len(rule.ReasoningEffortMultipliers))
			for effort, multiplier := range rule.ReasoningEffortMultipliers {
				copied.ReasoningEffortMultipliers[effort] = multiplier
			}
		}
		if rule.Intervals != nil {
			copied.Intervals = make([]GroupPricingInterval, len(rule.Intervals))
			for i, interval := range rule.Intervals {
				copied.Intervals[i] = interval
				copied.Intervals[i].MaxTokens = cloneGroupValuePointer(interval.MaxTokens)
			}
		}
		cloned[model] = copied
	}
	return cloned
}

// cloneGroupForDuplicate copies every configuration field of source that exists
// in this fork, with deep copies of all pointers, slices, and maps. Identity,
// timestamps, account bindings, and computed counts are not copied.
func cloneGroupForDuplicate(source *Group) *Group {
	cloned := &Group{
		Name:                            duplicateGroupName(source.Name, 1),
		Description:                     source.Description,
		I18n:                            cloneGroupI18n(source.I18n),
		Platform:                        source.Platform,
		RateMultiplier:                  source.RateMultiplier,
		IsExclusive:                     source.IsExclusive,
		Status:                          duplicateGroupInactiveStatus,
		SubscriptionType:                source.SubscriptionType,
		DailyLimitUSD:                   cloneGroupValuePointer(source.DailyLimitUSD),
		WeeklyLimitUSD:                  cloneGroupValuePointer(source.WeeklyLimitUSD),
		MonthlyLimitUSD:                 cloneGroupValuePointer(source.MonthlyLimitUSD),
		DefaultValidityDays:             source.DefaultValidityDays,
		AllowImageGeneration:            source.AllowImageGeneration,
		ImageCountBilling:               source.ImageCountBilling,
		PeakRateEnabled:                 source.PeakRateEnabled,
		PeakStart:                       source.PeakStart,
		PeakEnd:                         source.PeakEnd,
		PeakRateMultiplier:              source.PeakRateMultiplier,
		ProfitControlEnabled:            source.ProfitControlEnabled,
		ProfitMinMargin:                 source.ProfitMinMargin,
		ProfitSafetyBuffer:              source.ProfitSafetyBuffer,
		ImageRateIndependent:            source.ImageRateIndependent,
		ImageRateMultiplier:             source.ImageRateMultiplier,
		ImagePrice1K:                    cloneGroupValuePointer(source.ImagePrice1K),
		ImagePrice2K:                    cloneGroupValuePointer(source.ImagePrice2K),
		ImagePrice4K:                    cloneGroupValuePointer(source.ImagePrice4K),
		VideoRateIndependent:            source.VideoRateIndependent,
		VideoRateMultiplier:             source.VideoRateMultiplier,
		VideoPrice480P:                  cloneGroupValuePointer(source.VideoPrice480P),
		VideoPrice720P:                  cloneGroupValuePointer(source.VideoPrice720P),
		VideoPrice1080P:                 cloneGroupValuePointer(source.VideoPrice1080P),
		VideoModelPrices:                cloneGroupVideoModelPrices(source.VideoModelPrices),
		SearchPricePer1K:                cloneGroupValuePointer(source.SearchPricePer1K),
		WebSearchPricePerCall:           cloneGroupValuePointer(source.WebSearchPricePerCall),
		AudioRealtimePricePerMin:        cloneGroupValuePointer(source.AudioRealtimePricePerMin),
		AudioTTSPricePerMillionChars:    cloneGroupValuePointer(source.AudioTTSPricePerMillionChars),
		AudioSTTPricePerHour:            cloneGroupValuePointer(source.AudioSTTPricePerHour),
		ClaudeCodeOnly:                  source.ClaudeCodeOnly,
		FallbackGroupID:                 cloneGroupValuePointer(source.FallbackGroupID),
		FallbackGroupIDOnInvalidRequest: cloneGroupValuePointer(source.FallbackGroupIDOnInvalidRequest),
		ModelRouting:                    cloneGroupModelRouting(source.ModelRouting),
		ModelRoutingEnabled:             source.ModelRoutingEnabled,
		MCPXMLInject:                    source.MCPXMLInject,
		SupportedModelScopes:            cloneGroupStringSlice(source.SupportedModelScopes),
		SortOrder:                       source.SortOrder,
		AllowMessagesDispatch:           source.AllowMessagesDispatch,
		AllowLive:                       source.AllowLive,
		RequireOAuthOnly:                source.RequireOAuthOnly,
		RequirePrivacySet:               source.RequirePrivacySet,
		DefaultMappedModel:              source.DefaultMappedModel,
		MessagesDispatchModelConfig:     cloneGroupMessagesDispatchModelConfig(source.MessagesDispatchModelConfig),
		ModelsListConfig: GroupModelsListConfig{
			Enabled: source.ModelsListConfig.Enabled,
			Models:  cloneGroupStringSlice(source.ModelsListConfig.Models),
		},
		ModelAllowlist: cloneGroupModelAllowlist(source.ModelAllowlist),
		// 固定账号 manifest 配置指向源分组的账号 ID，复制后成员关系可能变化，重置为关闭且列表为空。
		CodexModelsManifestConfig:   GroupCodexModelsManifestConfig{},
		RPMLimit:                    source.RPMLimit,
		LongContextPricingEnabled:   source.LongContextPricingEnabled,
		ModelPricing:                cloneGroupModelPricing(source.ModelPricing),
		FailoverOnAnyError:          source.FailoverOnAnyError,
		ForceOpenAIFast:             source.ForceOpenAIFast,
		FreeOpenAIFast:              source.FreeOpenAIFast,
		MaxReasoningEffort:          source.MaxReasoningEffort,
		ReasoningEffortMappings:     append([]ReasoningEffortMapping(nil), source.ReasoningEffortMappings...),
		MaxReasoningEffortOverLimit: source.MaxReasoningEffortOverLimit,
	}
	sanitizeGroupReasoningEffortPolicy(cloned)
	return cloned
}
