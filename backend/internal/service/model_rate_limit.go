package service

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

const (
	modelRateLimitsKey                 = "model_rate_limits"
	antigravityGeminiModelRateLimitKey = "antigravity:gemini"
	antigravityArgonModelRateLimitKey  = "antigravity:gemini:argon"
	// openAIImageGenerationRateLimitKey isolates OpenAI image generation
	// cooldowns (429 / capability loss / balance) from text-only requests.
	openAIImageGenerationRateLimitKey = "openai:image_generation"
	// anthropicFableRateLimitKey 是 Anthropic 7d_oi（Fable 专属 7d 窗口）限流的
	// 家族级 scope：命中后所有 Fable 变体（含 [1m] 等后缀）都不再调度到该账号。
	anthropicFableRateLimitKey = "claude-fable-5"
)

func openAIImageGenerationRateLimitApplies(ctx context.Context, requestedModel, modelKey string) bool {
	return OpenAIImageGenerationIntentFromContext(ctx) ||
		IsGPTImageGenerationModel(requestedModel) ||
		IsGPTImageGenerationModel(modelKey)
}

// isAnthropicFableFamilyLimited reports whether a Fable model (any variant) is
// limited by the family-level scope. Non-Fable models are never affected.
func (a *Account) isAnthropicFableFamilyLimited(model string) bool {
	return a != nil && a.Platform == PlatformAnthropic && isAnthropicFableModel(model) &&
		a.isRateLimitActiveForKey(anthropicFableRateLimitKey)
}

// isRateLimitActiveForKey 检查指定 key 的限流是否生效
func (a *Account) isRateLimitActiveForKey(key string) bool {
	resetAt := a.modelRateLimitResetAt(key)
	return resetAt != nil && time.Now().Before(*resetAt)
}

// getRateLimitRemainingForKey 获取指定 key 的限流剩余时间，0 表示未限流或已过期
func (a *Account) getRateLimitRemainingForKey(key string) time.Duration {
	resetAt := a.modelRateLimitResetAt(key)
	if resetAt == nil {
		return 0
	}
	remaining := time.Until(*resetAt)
	if remaining > 0 {
		return remaining
	}
	return 0
}

func (a *Account) isModelRateLimitedWithContext(ctx context.Context, requestedModel string) bool {
	if a == nil {
		return false
	}

	modelKey := a.GetMappedModel(requestedModel)
	if a.Platform == PlatformAntigravity {
		modelKey = resolveFinalAntigravityModelKey(ctx, a, requestedModel)
	}
	modelKey = strings.TrimSpace(modelKey)
	if a.Platform == PlatformOpenAI && openAIImageGenerationRateLimitApplies(ctx, requestedModel, modelKey) && a.isRateLimitActiveForKey(openAIImageGenerationRateLimitKey) {
		return true
	}
	if modelKey == "" {
		return false
	}
	if a.IsGrokOAuth() {
		return a.grokModelQuotaRemaining(modelKey) > 0
	}
	if a.Platform == PlatformCline {
		if walletKey := clineWalletRateLimitKey(modelKey); walletKey != "" && a.isRateLimitActiveForKey(walletKey) {
			return true
		}
	}
	return a.isRateLimitActiveForKey(modelKey) || isAntigravityFamilyRateLimited(a, modelKey) || a.isAnthropicFableFamilyLimited(modelKey)
}

// GetModelRateLimitRemainingTime 获取模型限流剩余时间
// 返回 0 表示未限流或已过期
func (a *Account) GetModelRateLimitRemainingTime(requestedModel string) time.Duration {
	return a.GetModelRateLimitRemainingTimeWithContext(context.Background(), requestedModel)
}

func (a *Account) GetModelRateLimitRemainingTimeWithContext(ctx context.Context, requestedModel string) time.Duration {
	if a == nil {
		return 0
	}

	modelKey := a.GetMappedModel(requestedModel)
	if a.Platform == PlatformAntigravity {
		modelKey = resolveFinalAntigravityModelKey(ctx, a, requestedModel)
	}
	modelKey = strings.TrimSpace(modelKey)
	remaining := time.Duration(0)
	if a.Platform == PlatformOpenAI && openAIImageGenerationRateLimitApplies(ctx, requestedModel, modelKey) {
		remaining = a.getRateLimitRemainingForKey(openAIImageGenerationRateLimitKey)
	}
	if modelKey == "" {
		return remaining
	}
	if a.IsGrokOAuth() {
		return a.grokModelQuotaRemaining(modelKey)
	}
	if modelRemaining := a.getRateLimitRemainingForKey(modelKey); modelRemaining > remaining {
		remaining = modelRemaining
	}
	if a.Platform == PlatformAntigravity {
		familyKey := antigravityFamilyRateLimitKey(a, modelKey)
		if familyRemaining := a.getRateLimitRemainingForKey(familyKey); familyRemaining > remaining {
			remaining = familyRemaining
		}
	}
	if a.Platform == PlatformAnthropic && isAnthropicFableModel(modelKey) {
		if fableRemaining := a.getRateLimitRemainingForKey(anthropicFableRateLimitKey); fableRemaining > remaining {
			remaining = fableRemaining
		}
	}
	if a.Platform == PlatformCline {
		if walletKey := clineWalletRateLimitKey(modelKey); walletKey != "" {
			if walletRemaining := a.getRateLimitRemainingForKey(walletKey); walletRemaining > remaining {
				remaining = walletRemaining
			}
		}
	}
	return remaining
}

// WithOpenAIImageGenerationIntent 标记当前 OpenAI 请求会触发生图能力。
func WithOpenAIImageGenerationIntent(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ctxkey.OpenAIImageGenerationIntent, true)
}

// OpenAIImageGenerationIntentFromContext 报告当前 OpenAI 请求是否带有生图意图。
func OpenAIImageGenerationIntentFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	enabled, ok := ctx.Value(ctxkey.OpenAIImageGenerationIntent).(bool)
	return ok && enabled
}

// WithOpenAIImagesEndpoint 标记请求从 /v1/images/* 专用生图端点入站。
func WithOpenAIImagesEndpoint(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ctxkey.OpenAIImagesEndpoint, true)
}

// OpenAIImagesEndpointFromContext 报告请求是否来自 /v1/images/*。
func OpenAIImagesEndpointFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	enabled, ok := ctx.Value(ctxkey.OpenAIImagesEndpoint).(bool)
	return ok && enabled
}

func resolveFinalAntigravityModelKey(ctx context.Context, account *Account, requestedModel string) string {
	modelKey := mapAntigravityModel(account, requestedModel)
	if modelKey == "" {
		return ""
	}
	// thinking 会影响 Antigravity 最终模型名（例如 claude-sonnet-4-5 -> claude-sonnet-4-5-thinking）
	if enabled, ok := ThinkingEnabledFromContext(ctx); ok {
		modelKey = applyThinkingModelSuffix(modelKey, enabled)
	}
	return modelKey
}

func isAntigravityGeminiModel(model string) bool {
	return strings.HasPrefix(normalizeAntigravityModelName(model), "gemini-")
}

func isAntigravityGeminiImageModel(model string) bool {
	normalized := normalizeAntigravityModelName(model)
	return strings.HasPrefix(normalized, "gemini-") && strings.Contains(normalized, "-image")
}

func isAntigravityFamilyRateLimited(a *Account, model string) bool {
	return a != nil && a.Platform == PlatformAntigravity &&
		a.isRateLimitActiveForKey(antigravityFamilyRateLimitKey(a, model))
}

func antigravityFamilyRateLimitKey(account *Account, model string) string {
	if !isAntigravityGeminiModel(model) || isAntigravityGeminiImageModel(model) || model == antigravityGeminiModelRateLimitKey {
		return ""
	}
	// Pro 的 Argon 各变体共用独立配额；其他套餐和未知套餐仍共享 Gemini 配额。
	if account != nil && strings.EqualFold(strings.TrimSpace(antigravity.TierIDToPlanType(account.GetCredential("plan_type"))), "Pro") {
		normalized := normalizeAntigravityModelName(model)
		if normalized == "gemini-4-argon" || strings.HasPrefix(normalized, "gemini-4-argon-") {
			return antigravityArgonModelRateLimitKey
		}
	}
	return antigravityGeminiModelRateLimitKey
}

func antigravityModelRateLimitKeys(account *Account, model string) []string {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil
	}
	keys := []string{model}
	if familyKey := antigravityFamilyRateLimitKey(account, model); familyKey != "" {
		keys = append(keys, familyKey)
	}
	return keys
}

func (a *Account) modelRateLimitResetAt(scope string) *time.Time {
	if a == nil || a.Extra == nil || scope == "" {
		return nil
	}
	rawLimits, ok := a.Extra[modelRateLimitsKey].(map[string]any)
	if !ok {
		return nil
	}
	rawLimit, ok := rawLimits[scope].(map[string]any)
	if !ok {
		return nil
	}
	resetAtRaw, ok := rawLimit["rate_limit_reset_at"].(string)
	if !ok || strings.TrimSpace(resetAtRaw) == "" {
		return nil
	}
	resetAt, err := time.Parse(time.RFC3339, resetAtRaw)
	if err != nil {
		return nil
	}
	return &resetAt
}

// modelRateLimitReason 返回指定 scope 冷却记录中的原因；没有记录时为空。
func (a *Account) modelRateLimitReason(scope string) string {
	if a == nil || a.Extra == nil || scope == "" {
		return ""
	}
	rawLimits, _ := a.Extra[modelRateLimitsKey].(map[string]any)
	rawLimit, _ := rawLimits[scope].(map[string]any)
	reason, _ := rawLimit["reason"].(string)
	return reason
}

// modelRateLimitWithReasonRepo 是可选扩展接口，供支持持久化 reason 的 AccountRepository 实现。
type modelRateLimitWithReasonRepo interface {
	SetModelRateLimitWithReason(ctx context.Context, id int64, scope string, resetAt time.Time, reason string) error
}

// conditionalModelRateLimitRepo 是可选扩展接口，供探针按条件写入/清除模型级冷却，
// 防止旧快照竞争覆盖或误清并发写入的不可探测冷却原因。
type conditionalModelRateLimitRepo interface {
	SetModelRateLimitIfManageable(ctx context.Context, id int64, scope string, resetAt time.Time, reason string, manageablePrefixes []string, now time.Time) (bool, error)
	ClearModelRateLimitIfMatches(ctx context.Context, id int64, scope string, expectedReason string, expectedResetAt time.Time, clearAt time.Time) (bool, error)
}

func persistAccountModelRateLimit(ctx context.Context, repo AccountRepository, id int64, scope string, resetAt time.Time, reason string) error {
	if repo == nil {
		return nil
	}
	if withReason, ok := repo.(modelRateLimitWithReasonRepo); ok {
		return withReason.SetModelRateLimitWithReason(ctx, id, scope, resetAt, reason)
	}
	return repo.SetModelRateLimit(ctx, id, scope, resetAt)
}

func setAccountModelRateLimitSnapshot(account *Account, scope string, resetAt time.Time, reason string, now time.Time) {
	if account == nil || strings.TrimSpace(scope) == "" {
		return
	}
	payload := map[string]any{
		"rate_limited_at":     now.UTC().Format(time.RFC3339),
		"rate_limit_reset_at": resetAt.UTC().Format(time.RFC3339),
	}
	if reason = strings.TrimSpace(reason); reason != "" {
		payload["reason"] = reason
	}

	oldLimits, _ := account.Extra[modelRateLimitsKey].(map[string]any)
	limits := make(map[string]any, len(oldLimits)+1)
	maps.Copy(limits, oldLimits)
	limits[scope] = payload

	extra := make(map[string]any, len(account.Extra)+1)
	maps.Copy(extra, account.Extra)
	extra[modelRateLimitsKey] = limits
	account.Extra = extra
}
