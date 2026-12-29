package service

import (
	"context"
	"strings"
	"time"
)

func normalizeAntigravityModelName(model string) string {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if idx := strings.LastIndex(normalized, "/publishers/google/models/"); idx != -1 {
		normalized = normalized[idx+len("/publishers/google/models/"):]
	} else if idx := strings.LastIndex(normalized, "/publishers/anthropic/models/"); idx != -1 {
		normalized = normalized[idx+len("/publishers/anthropic/models/"):]
	} else if idx := strings.LastIndex(normalized, "/models/"); idx != -1 {
		normalized = normalized[idx+len("/models/"):]
	} else {
		normalized = strings.TrimPrefix(normalized, "publishers/google/models/")
		normalized = strings.TrimPrefix(normalized, "publishers/anthropic/models/")
		normalized = strings.TrimPrefix(normalized, "models/")
	}
	return normalized
}

// resolveAntigravityModelKey 根据请求的模型名解析限流 key
// 返回空字符串表示无法解析
func resolveAntigravityModelKey(requestedModel string) string {
	return normalizeAntigravityModelName(requestedModel)
}

// IsSchedulableForModel 结合模型级限流判断是否可调度。
// 保持旧签名以兼容既有调用方；默认使用 context.Background()。
func (a *Account) IsSchedulableForModel(requestedModel string) bool {
	return a.IsSchedulableForModelWithContext(context.Background(), requestedModel)
}

func isAntigravityFaultCooldownReason(reason string) bool {
	switch strings.TrimSpace(reason) {
	case antigravityInternal500ImageReason, upstreamModelNotFoundReason:
		return true
	default:
		return false
	}
}

func (a *Account) isAntigravityFaultModelCooldownActive(ctx context.Context, requestedModel string) bool {
	if a == nil || a.Platform != PlatformAntigravity {
		return false
	}
	modelKey := strings.TrimSpace(resolveFinalAntigravityModelKey(ctx, a, requestedModel))
	if modelKey == "" {
		return false
	}
	if a.isRateLimitActiveForKey(modelKey) && isAntigravityFaultCooldownReason(a.modelRateLimitReason(modelKey)) {
		return true
	}
	if familyKey := antigravityFamilyRateLimitKey(a, modelKey); familyKey != "" &&
		a.isRateLimitActiveForKey(familyKey) && isAntigravityFaultCooldownReason(a.modelRateLimitReason(familyKey)) {
		return true
	}
	return false
}

// canBypassModelRateLimitWithOverages 报告当前模型冷却是否允许被 Antigravity AI Credits 超量绕过。
// 仅配额型冷却允许使用积分绕过；故障冷却（如图片 INTERNAL500）与模型不存在冷却一律不得放行。
func (a *Account) canBypassModelRateLimitWithOverages(ctx context.Context, requestedModel string) bool {
	if a == nil || a.Platform != PlatformAntigravity {
		return false
	}
	if !a.IsOveragesEnabled() || a.isCreditsExhausted() {
		return false
	}
	return !a.isAntigravityFaultModelCooldownActive(ctx, requestedModel)
}

func (a *Account) IsSchedulableForModelWithContext(ctx context.Context, requestedModel string) bool {
	if a == nil {
		return false
	}
	if !a.IsSchedulable() {
		return false
	}
	if a.isModelRateLimitedWithContext(ctx, requestedModel) {
		// Antigravity + overages 启用 + 积分未耗尽 → 仅允许绕过配额型冷却，不得放行故障冷却
		if a.canBypassModelRateLimitWithOverages(ctx, requestedModel) {
			return true
		}
		return false
	}
	return true
}

// GetRateLimitRemainingTime 获取限流剩余时间（模型级限流）
// 返回 0 表示未限流或已过期
func (a *Account) GetRateLimitRemainingTime(requestedModel string) time.Duration {
	return a.GetRateLimitRemainingTimeWithContext(context.Background(), requestedModel)
}

// GetRateLimitRemainingTimeWithContext 获取限流剩余时间（模型级限流）
// 返回 0 表示未限流或已过期
func (a *Account) GetRateLimitRemainingTimeWithContext(ctx context.Context, requestedModel string) time.Duration {
	if a == nil {
		return 0
	}
	return a.GetModelRateLimitRemainingTimeWithContext(ctx, requestedModel)
}
