package service

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/shopspring/decimal"
)

type OpenAIMessagesDispatchModelConfig = domain.OpenAIMessagesDispatchModelConfig

type GroupModelsListConfig = domain.GroupModelsListConfig
type GroupCodexModelsManifestConfig = domain.GroupCodexModelsManifestConfig
type ReasoningEffortMapping = domain.ReasoningEffortMapping

type Group struct {
	SearchPricePer1K *decimal.Decimal
	// WebSearchPricePerCall is the USD charge per OpenAI alpha/search call. nil uses the default.
	WebSearchPricePerCall *decimal.Decimal
	ID                    int64
	Name                  string
	Description           string
	// I18n holds per-locale name and description overrides. Missing entries use Name and Description.
	I18n           GroupI18n
	Platform       string
	RateMultiplier float64
	IsExclusive    bool
	Status         string
	Hydrated       bool // indicates the group was loaded from a trusted repository source

	SubscriptionType    string
	DailyLimitUSD       *float64
	WeeklyLimitUSD      *float64
	MonthlyLimitUSD     *float64
	DefaultValidityDays int

	// 图片生成计费配置（antigravity 和 gemini 平台使用）
	AllowImageGeneration bool
	ImageCountBilling    bool // 专用图片端点按实际返回张数计费（V03-T15）；仅 openai 且允许图片生成时有效
	// 高峰时段倍率：peak_rate_enabled 为 true 且服务器时间处于 [PeakStart, PeakEnd) 时，
	// 文本 token 计费倍率额外乘以 PeakRateMultiplier。图片/视频倍率不受影响。详见 PeakMultiplierAt。
	PeakRateEnabled    bool
	PeakStart          string
	PeakEnd            string
	PeakRateMultiplier float64

	// 利润控制（R08）：开启后，账号采购成本倍率 U（accounts.upstream_cost_multiplier）
	// 必须满足 U ≤ D × (1 − ProfitMinMargin − ProfitSafetyBuffer) 才能被调度，
	// D 为用户有效分组倍率再乘高峰倍率。详见 ProfitAdmits。
	ProfitControlEnabled bool
	ProfitMinMargin      float64
	ProfitSafetyBuffer   float64

	ImageRateIndependent bool
	ImageRateMultiplier  float64
	ImagePrice1K         *float64
	ImagePrice2K         *float64
	ImagePrice4K         *float64
	VideoRateIndependent bool
	VideoRateMultiplier  float64
	VideoPrice480P       *float64
	VideoPrice720P       *float64
	VideoPrice1080P      *float64
	VideoModelPrices     map[string]map[string]float64

	// Grok Voice 显式定价（分组级，NULL 走代码默认价，0 表示免费）。
	AudioRealtimePricePerMin     *float64
	AudioTTSPricePerMillionChars *float64
	AudioSTTPricePerHour         *float64

	// DuplicateOperationID is internal idempotency state for admin group duplication.
	DuplicateOperationID string

	// Claude Code 客户端限制
	ClaudeCodeOnly  bool
	FallbackGroupID *int64
	// 无效请求兜底分组（仅 anthropic 平台使用）
	FallbackGroupIDOnInvalidRequest *int64

	// 模型路由配置
	// key: 模型匹配模式（支持 * 通配符，如 "claude-opus-*"）
	// value: 优先账号 ID 列表
	ModelRouting        map[string][]int64
	ModelRoutingEnabled bool

	// MCP XML 协议注入开关（仅 antigravity 平台使用）
	MCPXMLInject bool

	// 支持的模型系列（仅 antigravity 平台使用）
	// 可选值: claude, gemini_text, gemini_image
	SupportedModelScopes []string

	// 分组排序
	SortOrder int

	// OpenAI Messages 调度配置（仅 openai 平台使用）
	AllowMessagesDispatch       bool
	AllowLive                   bool
	RequireOAuthOnly            bool // 仅允许非 apikey 类型账号关联（OpenAI/Antigravity/Anthropic/Gemini）
	RequirePrivacySet           bool // 调度时仅允许 privacy 已成功设置的账号（OpenAI/Antigravity/Anthropic/Gemini）
	DefaultMappedModel          string
	MessagesDispatchModelConfig OpenAIMessagesDispatchModelConfig
	ModelsListConfig            GroupModelsListConfig
	// model allowlist (migration 327, R14): {patterns: [...]}, empty means unrestricted
	ModelAllowlist map[string][]string
	// CodexModelsManifestConfig 开启后，该分组的 Codex /models manifest 请求只用
	// 固定账号列表拉取并合并，不经过调度器（仅 openai 平台）。
	CodexModelsManifestConfig GroupCodexModelsManifestConfig

	// RPMLimit 分组级每分钟请求数上限（0 = 不限制）。
	// 一旦设置即接管该分组用户的限流（覆盖用户级 rpm_limit），可被 user-group rpm_override 进一步覆盖。
	RPMLimit                  int
	LongContextPricingEnabled bool
	ModelPricing              map[string]GroupModelPricing

	// FailoverOnAnyError 任意上游错误都切换到分组内其他账号，直到全部账号尝试完才返回错误（默认开启）。
	FailoverOnAnyError bool

	// OpenAI Fast flags (V07-T34)
	ForceOpenAIFast bool // Force OpenAI Fast service tier for group requests
	FreeOpenAIFast  bool // Bill OpenAI Fast/priority tier at Standard tier price for group

	// OpenAI reasoning effort policy (V07-T22)
	MaxReasoningEffort          string                   // 可选上限 minimal/low/medium/high/xhigh/max；空表示不限制
	ReasoningEffortMappings     []ReasoningEffortMapping // 先映射再应用上限
	MaxReasoningEffortOverLimit string                   // downgrade（默认）或 deny

	CreatedAt time.Time
	UpdatedAt time.Time

	AccountGroups           []AccountGroup
	AccountCount            int64
	ActiveAccountCount      int64
	RateLimitedAccountCount int64
}

type GroupModelPricing struct {
	Input     string                 `json:"input,omitempty"`
	Output    string                 `json:"output,omitempty"`
	CacheRead string                 `json:"cache_read,omitempty"`
	Intervals []GroupPricingInterval `json:"intervals,omitempty"`
	// ReasoningEffortMultipliers holds decimal-string multipliers keyed by low/medium/high/xhigh/max (V09-R10).
	ReasoningEffortMultipliers map[string]string `json:"reasoning_effort_multipliers,omitempty"`
}
type GroupPricingInterval struct {
	MinTokens int    `json:"min_tokens"`
	MaxTokens *int   `json:"max_tokens,omitempty"`
	Input     string `json:"input,omitempty"`
	Output    string `json:"output,omitempty"`
	CacheRead string `json:"cache_read,omitempty"`
}

// ValidateModelPricing keeps group-specific JSON pricing safe before it is
// persisted. The interval convention is the existing (min,max] convention.
func ValidateModelPricing(pricing map[string]GroupModelPricing) error {
	for model, rule := range pricing {
		if strings.TrimSpace(model) == "" {
			return fmt.Errorf("model pricing model name is required")
		}
		if err := ValidateReasoningEffortMultipliersDecimal(rule.ReasoningEffortMultipliers); err != nil {
			return err
		}
		for _, value := range []string{rule.Input, rule.Output, rule.CacheRead} {
			if value == "" {
				continue
			}
			price, err := strconv.ParseFloat(value, 64)
			if err != nil || price < 0 {
				return fmt.Errorf("model pricing for %s contains an invalid price", model)
			}
		}
		intervals := make([]PricingInterval, 0, len(rule.Intervals))
		for _, interval := range rule.Intervals {
			item := PricingInterval{MinTokens: interval.MinTokens, MaxTokens: interval.MaxTokens}
			for _, field := range []struct {
				value string
				dest  **float64
			}{
				{interval.Input, &item.InputPrice},
				{interval.Output, &item.OutputPrice},
				{interval.CacheRead, &item.CacheReadPrice},
			} {
				if field.value == "" {
					continue
				}
				value, err := strconv.ParseFloat(field.value, 64)
				if err != nil || value < 0 {
					return fmt.Errorf("model pricing interval for %s contains an invalid price", model)
				}
				*field.dest = &value
			}
			intervals = append(intervals, item)
		}
		if err := ValidateIntervals(intervals, BillingModeToken); err != nil {
			return fmt.Errorf("model pricing intervals for %s: %w", model, err)
		}
	}
	return nil
}

func (g *Group) IsActive() bool {
	return g.Status == StatusActive
}

func (g *Group) IsSubscriptionType() bool {
	return g.SubscriptionType == SubscriptionTypeSubscription
}

// parseHHMM parses "HH:MM" (00:00..23:59) into minutes since midnight.
// Returns false for any other shape, including 1-digit hours.
func parseHHMM(s string) (int, bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	for _, i := range []int{0, 1, 3, 4} {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	h := int(s[0]-'0')*10 + int(s[1]-'0')
	m := int(s[3]-'0')*10 + int(s[4]-'0')
	if h > 23 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// PeakMultiplierAt returns the text token multiplier applied at instant now.
// It returns PeakRateMultiplier when peak_rate_enabled is set and the wall clock
// in the server timezone is inside [PeakStart, PeakEnd); otherwise 1.
// Invalid or cross-day windows degrade to 1 so billing never applies a bad config.
func (g *Group) PeakMultiplierAt(now time.Time) float64 {
	if g == nil || !g.PeakRateEnabled {
		return 1
	}
	start, okStart := parseHHMM(g.PeakStart)
	end, okEnd := parseHHMM(g.PeakEnd)
	if !okStart || !okEnd || end <= start || g.PeakRateMultiplier <= 0 {
		return 1
	}
	local := now.In(timezone.Location())
	cur := local.Hour()*60 + local.Minute()
	if cur >= start && cur < end {
		return g.PeakRateMultiplier
	}
	return 1
}

// ValidatePeakRateConfig checks the admin-supplied peak configuration.
// Requires HH:MM bounds, end > start (no cross-day window), and multiplier > 0.
// A disabled config is accepted without further checks.
func ValidatePeakRateConfig(enabled bool, start, end string, multiplier float64) error {
	if !enabled {
		return nil
	}
	st, okStart := parseHHMM(start)
	if !okStart {
		return infraerrors.BadRequest("PEAK_RATE_INVALID", fmt.Sprintf("peak_start must be HH:MM, got %q", start))
	}
	en, okEnd := parseHHMM(end)
	if !okEnd {
		return infraerrors.BadRequest("PEAK_RATE_INVALID", fmt.Sprintf("peak_end must be HH:MM, got %q", end))
	}
	if en <= st {
		return infraerrors.BadRequest("PEAK_RATE_INVALID", "peak_end must be later than peak_start; cross-day windows are not supported")
	}
	if math.IsNaN(multiplier) || math.IsInf(multiplier, 0) || multiplier <= 0 {
		return infraerrors.BadRequest("PEAK_RATE_INVALID", "peak_rate_multiplier must be a finite number greater than 0")
	}
	return nil
}

// peakAwareMultipliers splits the base token multiplier (system/group/user level,
// excluding peak) into a text token multiplier and an image multiplier.
// Image pricing ignores the peak factor. Only text tokens are multiplied by it.
func peakAwareMultipliers(apiKey *APIKey, base float64, now time.Time) (text, image float64) {
	image = resolveImageRateMultiplier(apiKey, base)
	peak := 1.0
	if apiKey != nil && apiKey.Group != nil {
		peak = apiKey.Group.PeakMultiplierAt(now)
	}
	return base * peak, image
}

// Zero is a configured limit that blocks usage, not an unlimited subscription.
func (g *Group) HasDailyLimit() bool {
	return g.DailyLimitUSD != nil && *g.DailyLimitUSD >= 0
}

func (g *Group) HasWeeklyLimit() bool {
	return g.WeeklyLimitUSD != nil && *g.WeeklyLimitUSD >= 0
}

func (g *Group) HasMonthlyLimit() bool {
	return g.MonthlyLimitUSD != nil && *g.MonthlyLimitUSD >= 0
}

// GetImagePrice 根据 image_size 返回对应的图片生成价格
// 如果分组未配置价格，返回 nil（调用方应使用默认值）
func (g *Group) GetImagePrice(imageSize string) *float64 {
	switch imageSize {
	case "1K":
		return g.ImagePrice1K
	case "2K":
		return g.ImagePrice2K
	case "4K":
		return g.ImagePrice4K
	default:
		// 未知尺寸默认按 2K 计费
		return g.ImagePrice2K
	}
}

// GetVideoPrice 根据 resolution 返回对应的视频生成每秒价格。
func (g *Group) GetVideoPrice(resolution string) *float64 {
	switch NormalizeVideoBillingResolutionOrDefault(resolution) {
	case VideoBillingResolution480P:
		return g.VideoPrice480P
	case VideoBillingResolution720P:
		return g.VideoPrice720P
	case VideoBillingResolution1080P:
		return g.VideoPrice1080P
	default:
		return g.VideoPrice480P
	}
}

// IsGroupContextValid reports whether a group from context has the fields required for routing decisions.
func IsGroupContextValid(group *Group) bool {
	if group == nil {
		return false
	}
	if group.ID <= 0 {
		return false
	}
	if !group.Hydrated {
		return false
	}
	if group.Platform == "" || group.Status == "" {
		return false
	}
	return true
}

// GetRoutingAccountIDs 根据请求模型获取路由账号 ID 列表
// 返回匹配的优先账号 ID 列表，如果没有匹配规则则返回 nil
func (g *Group) GetRoutingAccountIDs(requestedModel string) []int64 {
	if !g.ModelRoutingEnabled || len(g.ModelRouting) == 0 || requestedModel == "" {
		return nil
	}

	// 1. 精确匹配优先
	if accountIDs, ok := g.ModelRouting[requestedModel]; ok && len(accountIDs) > 0 {
		return accountIDs
	}

	// 2. 通配符匹配（前缀匹配）
	for pattern, accountIDs := range g.ModelRouting {
		if matchModelPattern(pattern, requestedModel) && len(accountIDs) > 0 {
			return accountIDs
		}
	}

	return nil
}

// matchModelPattern 检查模型是否匹配模式
// 支持 * 通配符，如 "claude-opus-*" 匹配 "claude-opus-4-20250514"
func matchModelPattern(pattern, model string) bool {
	if pattern == model {
		return true
	}

	// 处理 * 通配符（仅支持末尾通配符）
	if strings.HasSuffix(pattern, "*") {
		prefix := strings.TrimSuffix(pattern, "*")
		return strings.HasPrefix(model, prefix)
	}

	return false
}

// groupSupportsOpenAIFast returns true if the group platform supports OpenAI Fast service tier flags.
// V07-T34: Only OpenAI platform supports Force/Free OpenAI Fast flags.
// V09: Composite platform support will be added.
func groupSupportsOpenAIFast(platform string) bool {
	return platform == PlatformOpenAI
}

// groupBillsOpenAIFastAtStandard reports whether a request should have FreeOpenAIFast billing applied.
// V07-T34: Bill OpenAI Fast usage at Standard tier rates when group has FreeOpenAIFast enabled.
func groupBillsOpenAIFastAtStandard(apiKey *APIKey, account *Account, serviceTier string) bool {
	if apiKey == nil || apiKey.Group == nil || account == nil {
		return false
	}
	if !apiKey.Group.FreeOpenAIFast {
		return false
	}
	if !account.IsOpenAI() {
		return false
	}
	if !groupSupportsOpenAIFast(apiKey.Group.Platform) {
		return false
	}
	// Check if service tier is Fast/Priority
	return isFastServiceTier(serviceTier)
}
