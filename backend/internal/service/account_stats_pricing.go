package service

import (
	"context"
	"strings"
)

// resolveAccountStatsCost 计算账号统计定价费用。
// 返回 nil 表示不覆盖，使用默认公式（total_cost × account_rate_multiplier）。
//
// 优先级（先命中为准）：
//  1. 自定义规则（始终尝试，不依赖 ApplyPricingToAccountStats 开关）
//  2. ApplyPricingToAccountStats 启用时，直接使用本次请求的客户计费（倍率前的 totalCost）
//  3. 模型定价文件（LiteLLM）中上游模型的默认价格
//  4. nil → 走默认公式（total_cost × account_rate_multiplier）
//
// upstreamModel 是最终发往上游的模型 ID。
// totalCost 是本次请求的客户计费（倍率前），用于优先级 2。
func resolveAccountStatsCost(
	ctx context.Context,
	channelService *ChannelService,
	billingService *BillingService,
	accountID int64,
	groupID int64,
	upstreamModel string,
	tokens UsageTokens,
	requestCount int,
	totalCost float64,
	pricingInputs ...PricingInput,
) *float64 {
	if channelService == nil || upstreamModel == "" {
		return nil
	}
	channel, err := channelService.GetChannelForGroup(ctx, groupID)
	if err != nil || channel == nil {
		return nil
	}

	platform := channelService.GetGroupPlatform(ctx, groupID)

	// 优先级 1：自定义规则（始终尝试）
	if cost := tryCustomRulesWithBilling(channel, accountID, groupID, platform, upstreamModel, tokens, requestCount, billingService, pricingInputs...); cost != nil {
		return cost
	}

	// 优先级 2：渠道开启"应用模型定价到账号统计"时，直接使用客户计费（倍率前）
	if channel.ApplyPricingToAccountStats {
		cost := totalCost
		if cost <= 0 {
			return nil
		}
		return &cost
	}

	// 优先级 3：模型定价文件（LiteLLM）默认价格
	if billingService != nil {
		cost := tryModelFilePricing(billingService, upstreamModel, tokens)
		if cost != nil && len(pricingInputs) > 0 && pricingInputs[0].ReasoningEffortMultiplier > 0 {
			*cost *= pricingInputs[0].ReasoningEffortMultiplier
		}
		return cost
	}

	return nil
}

// tryModelFilePricing 使用模型定价文件（LiteLLM/fallback）中的标准价格计算费用。
func tryModelFilePricing(billingService *BillingService, model string, tokens UsageTokens) *float64 {
	pricing, err := billingService.GetModelPricing(model)
	if err != nil || pricing == nil {
		return nil
	}
	cost := float64(tokens.InputTokens)*pricing.InputPricePerToken +
		float64(tokens.OutputTokens)*pricing.OutputPricePerToken +
		float64(tokens.CacheCreationTokens)*pricing.CacheCreationPricePerToken +
		float64(tokens.CacheReadTokens)*pricing.CacheReadPricePerToken +
		float64(tokens.ImageOutputTokens)*pricing.ImageOutputPricePerToken
	if cost <= 0 {
		return nil
	}
	return &cost
}

// splitCacheCreationTokens 返回缓存写入 token 的 5m/1h 明细。上游只给总数时全部计入 5m
// （与 computeCacheCreationCost 一致）。
func splitCacheCreationTokens(tokens UsageTokens) (int, int) {
	cache5m, cache1h := max(tokens.CacheCreation5mTokens, 0), max(tokens.CacheCreation1hTokens, 0)
	if cache5m == 0 && cache1h == 0 {
		return max(tokens.CacheCreationTokens, 0), 0
	}
	return cache5m, cache1h
}

// tryCustomRules 遍历自定义规则，按数组顺序先命中为准。
// 此入口使用规则内的基础价；带 billing service 的入口还可回退到目录基础价。
func tryCustomRules(
	channel *Channel, accountID, groupID int64,
	platform, model string, tokens UsageTokens, requestCount int,
	pricingInputs ...PricingInput,
) *float64 {
	return tryCustomRulesWithBilling(channel, accountID, groupID, platform, model, tokens, requestCount, nil, pricingInputs...)
}

func tryCustomRulesWithBilling(
	channel *Channel, accountID, groupID int64,
	platform, model string, tokens UsageTokens, requestCount int,
	billingService *BillingService, pricingInputs ...PricingInput,
) *float64 {
	modelLower := strings.ToLower(model)
	for _, rule := range channel.AccountStatsPricingRules {
		if !matchAccountStatsRule(&rule, accountID, groupID) {
			continue
		}
		pricing := findPricingForModel(rule.Pricing, platform, modelLower)
		if pricing == nil {
			continue // 规则匹配但模型不在规则定价中，继续下一条
		}
		var base *ModelPricing
		if billingService != nil && len(pricing.Intervals) > 0 {
			base, _ = billingService.GetModelPricing(model)
		}
		cost := calculateStatsCost(pricing, tokens, requestCount, base)
		if cost != nil && len(pricingInputs) > 0 {
			*cost *= pricing.MultiplierAt(pricingInputs[0].RequestStartedAt, pricingInputs[0].ServiceTier)
			// Reasoning-effort multiplier (V09-R10) applies to token-priced stats only, once.
			if pricing.BillingMode != BillingModePerRequest && pricing.BillingMode != BillingModeImage && pricingInputs[0].ReasoningEffortMultiplier > 0 {
				*cost *= pricingInputs[0].ReasoningEffortMultiplier
			}
		}
		return cost
	}
	return nil
}

// matchAccountStatsRule 检查规则是否匹配指定的 accountID 和 groupID。
// 匹配条件：accountID ∈ rule.AccountIDs 或 groupID ∈ rule.GroupIDs。
// 如果规则的 AccountIDs 和 GroupIDs 都为空，视为不匹配。
func matchAccountStatsRule(rule *AccountStatsPricingRule, accountID, groupID int64) bool {
	if len(rule.AccountIDs) == 0 && len(rule.GroupIDs) == 0 {
		return false
	}
	for _, id := range rule.AccountIDs {
		if id == accountID {
			return true
		}
	}
	for _, id := range rule.GroupIDs {
		if id == groupID {
			return true
		}
	}
	return false
}

// findPricingForModel 在定价列表中查找匹配的模型定价。
// 先精确匹配，再通配符匹配（按配置顺序，先匹配先使用）。
func findPricingForModel(pricingList []ChannelModelPricing, platform, modelLower string) *ChannelModelPricing {
	// 精确匹配优先
	for i := range pricingList {
		p := &pricingList[i]
		if !isPlatformMatch(platform, p.Platform) {
			continue
		}
		for _, m := range p.Models {
			if strings.ToLower(m) == modelLower {
				return p
			}
		}
	}
	// 通配符匹配：按配置顺序，先匹配先使用
	for i := range pricingList {
		p := &pricingList[i]
		if !isPlatformMatch(platform, p.Platform) {
			continue
		}
		for _, m := range p.Models {
			ml := strings.ToLower(m)
			if !strings.HasSuffix(ml, "*") {
				continue
			}
			prefix := strings.TrimSuffix(ml, "*")
			if strings.HasPrefix(modelLower, prefix) {
				return p
			}
		}
	}
	return nil
}

// isPlatformMatch 判断平台是否匹配（空平台视为不限平台）。
func isPlatformMatch(queryPlatform, pricingPlatform string) bool {
	if queryPlatform == "" || pricingPlatform == "" {
		return true
	}
	return queryPlatform == pricingPlatform
}

// calculateStatsCost 使用给定定价及区间倍率计算费用，时段和服务层倍率由调用方应用。
func calculateStatsCost(pricing *ChannelModelPricing, tokens UsageTokens, requestCount int, basePricing ...*ModelPricing) *float64 {
	if pricing == nil {
		return nil
	}
	switch pricing.BillingMode {
	case BillingModePerRequest, BillingModeImage:
		return calculatePerRequestStatsCost(pricing, requestCount)
	default:
		return calculateTokenStatsCost(pricing, tokens, basePricing...)
	}
}

// calculatePerRequestStatsCost 按次/图片计费。
func calculatePerRequestStatsCost(pricing *ChannelModelPricing, requestCount int) *float64 {
	if pricing.PerRequestPrice == nil || *pricing.PerRequestPrice <= 0 {
		return nil
	}
	cost := *pricing.PerRequestPrice * float64(requestCount)
	return &cost
}

// calculateTokenStatsCost Token 计费。
// Use the same input + cache-read context boundary as customer billing.
func calculateTokenStatsCost(pricing *ChannelModelPricing, tokens UsageTokens, basePricing ...*ModelPricing) *float64 {
	p := pricing
	if len(pricing.Intervals) > 0 {
		totalContext := tokens.InputTokens + tokens.CacheReadTokens
		if iv := FindMatchingInterval(pricing.Intervals, totalContext); iv != nil {
			var base *ModelPricing
			if len(basePricing) > 0 {
				base = basePricing[0]
			}
			effective := intervalWithMultipliers(iv, channelIntervalBasePricing(pricing, base))
			iv = &effective
			p = &ChannelModelPricing{
				InputPrice:        iv.InputPrice,
				OutputPrice:       iv.OutputPrice,
				CacheWritePrice:   iv.CacheWritePrice,
				CacheWrite1hPrice: iv.CacheWrite1hPrice,
				CacheReadPrice:    iv.CacheReadPrice,
				PerRequestPrice:   iv.PerRequestPrice,
			}
		}
	}
	deref := func(ptr *float64) float64 {
		if ptr == nil {
			return 0
		}
		return *ptr
	}
	// 1h 缓存写入价单独配置时按 5m/1h 明细分别计价（上游 34b8bf1a6）；未配置时沿用旧口径。
	cacheCreationCost := float64(tokens.CacheCreationTokens) * deref(p.CacheWritePrice)
	if p.CacheWrite1hPrice != nil {
		cache5m, cache1h := splitCacheCreationTokens(tokens)
		if cache5m > 0 || cache1h > 0 {
			cacheCreationCost = float64(cache5m)*deref(p.CacheWritePrice) +
				float64(cache1h)*deref(p.CacheWrite1hPrice)
		}
	}
	cost := float64(tokens.InputTokens)*deref(p.InputPrice) +
		float64(tokens.OutputTokens)*deref(p.OutputPrice) +
		cacheCreationCost +
		float64(tokens.CacheReadTokens)*deref(p.CacheReadPrice) +
		float64(tokens.ImageOutputTokens)*deref(p.ImageOutputPrice)
	if cost <= 0 {
		// A matched interval can intentionally make usage free. Keep its zero
		// rather than falling through to the model-file/default statistics price.
		if p != pricing && ((tokens.InputTokens > 0 && p.InputPrice != nil) ||
			(tokens.OutputTokens > 0 && p.OutputPrice != nil) ||
			(tokens.CacheCreationTokens > 0 && (p.CacheWritePrice != nil || p.CacheWrite1hPrice != nil)) ||
			(tokens.CacheReadTokens > 0 && p.CacheReadPrice != nil)) {
			return &cost
		}
		return nil
	}
	return &cost
}

// applyAccountStatsCost resolves the account stats cost for a usage log entry.
// It resolves the upstream model (falling back to the requested model) and calls
// the 4-level priority chain via resolveAccountStatsCost.
func applyAccountStatsCost(
	ctx context.Context,
	usageLog *UsageLog,
	cs *ChannelService, bs *BillingService,
	accountID int64, groupID int64,
	group *Group,
	upstreamModel, requestedModel string,
	tokens UsageTokens,
	totalCost float64,
) {
	model := upstreamModel
	if model == "" {
		model = requestedModel
	}
	requestCount := 1
	if usageLog != nil && usageLog.ImageCount > 0 {
		requestCount = usageLog.ImageCount
	}
	pricingInput := PricingInput{RequestStartedAt: usagePricingStartedAt(usageLog)}
	if usageLog.ServiceTier != nil {
		pricingInput.ServiceTier = *usageLog.ServiceTier
	}
	// Same precedence as customer billing: group entry, then billed channel entry, then 1 (V09-R10).
	if usageLog.ReasoningEffort != nil && cs != nil {
		resolved := &ResolvedPricing{
			GroupReasoningEffortMultipliers: groupReasoningEffortMultipliersForModel(group, model),
		}
		if chPricing := cs.GetChannelModelPricing(ctx, groupID, model); chPricing != nil {
			resolved.ChannelReasoningEffortMultipliers = chPricing.ReasoningEffortMultipliers
		}
		pricingInput.ReasoningEffortMultiplier = resolved.ReasoningEffortMultiplier(*usageLog.ReasoningEffort)
	}
	usageLog.AccountStatsCost = resolveAccountStatsCost(
		ctx, cs, bs, accountID, groupID, model, tokens, requestCount, totalCost, pricingInput,
	)
}
