package service

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

type OpenAIEndpointCapability string

const (
	OpenAIEndpointCapabilityChatCompletions     OpenAIEndpointCapability = "chat_completions"
	OpenAIEndpointCapabilityEmbeddings          OpenAIEndpointCapability = "embeddings"
	OpenAIEndpointCapabilityAlphaSearch         OpenAIEndpointCapability = "alpha_search"
	OpenAIEndpointCapabilityLive                OpenAIEndpointCapability = "live"
	OpenAIEndpointCapabilityGrokMediaGeneration OpenAIEndpointCapability = "grok_media_generation"
	OpenAIEndpointCapabilityResponses           OpenAIEndpointCapability = "responses"
)

const openAIEndpointCapabilitiesCredentialKey = "openai_capabilities"

// GrokMediaEligibleExtraKey allows an operator to override media eligibility.
const GrokMediaEligibleExtraKey = "grok_media_eligible"

func (a *Account) IsGrok() bool {
	return a != nil && a.Platform == PlatformGrok
}

func (a *Account) IsGrokOAuth() bool {
	return a.IsGrok() && a.Type == AccountTypeOAuth
}

// IsOpenAICompatible reports whether the account's platform uses the OpenAI gateway.
func (a *Account) IsOpenAICompatible() bool {
	return a != nil && domain.UsesOpenAIGateway(a.Platform)
}

// isDomesticOpenAICompatiblePlatform 报告平台是否为国产单一厂商（kimi/zhipu/deepseek/minimax），
// 由平台清单的 CNProvider 标记派生。
func isDomesticOpenAICompatiblePlatform(platform string) bool {
	return domain.IsCNProviderPlatform(platform)
}

// IsOpenAICompatibleAPIKey identifies API-key accounts that can use the
// OpenAI-compatible gateway paths (Chat Completions and Responses fallback).
func (a *Account) IsOpenAICompatibleAPIKey() bool {
	return a != nil && a.Type == AccountTypeAPIKey && a.IsOpenAICompatible()
}

func (a *Account) GetGrokBaseURL() string {
	if a.IsGrokOAuth() {
		return a.GetGrokBaseURLOr(xai.DefaultCLIBaseURL)
	}
	return a.GetGrokBaseURLOr(xai.DefaultBaseURL)
}

// GetGrokBaseURLOr resolves an explicit account endpoint, falling back to the
// supplied operator default (the grok_default_base_url_mode mapping). Explicit
// account values always win; custom endpoints are returned verbatim so the
// request builder's existing operator URL policy can validate them.
func (a *Account) GetGrokBaseURLOr(defaultBaseURL string) string {
	if a == nil || !a.IsGrok() {
		return ""
	}
	defaultBaseURL = strings.TrimRight(strings.TrimSpace(defaultBaseURL), "/")
	if defaultBaseURL == "" {
		if a.IsGrokOAuth() {
			defaultBaseURL = xai.DefaultCLIBaseURL
		} else {
			defaultBaseURL = xai.DefaultBaseURL
		}
	}
	baseURL := strings.TrimSpace(a.GetCredential("base_url"))
	if baseURL == "" {
		return defaultBaseURL
	}
	if !a.IsGrokOAuth() {
		return baseURL
	}
	// Explicit regional/API or custom values remain pinned. Custom endpoints are
	// checked by the operator URL policy at the request builder, which has access
	// to config.
	if validated, err := xai.ValidateTrustedBaseURL(baseURL); err == nil {
		return validated
	}
	if parsed, err := url.Parse(baseURL); err == nil && parsed.Scheme != "" && parsed.Host != "" &&
		parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == "" {
		return strings.TrimRight(baseURL, "/")
	}
	return defaultBaseURL
}

func (a *Account) GetGrokMediaBaseURL() string {
	if !a.IsGrok() {
		return ""
	}
	baseURL := a.GetGrokBaseURL()
	if a.IsGrokOAuth() && isGrokCLIProxyTarget(baseURL) {
		return xai.DefaultBaseURL
	}
	return baseURL
}

func (a *Account) GetGrokAccessToken() string {
	if !a.IsGrok() {
		return ""
	}
	return a.GetCredential("access_token")
}

func (a *Account) GetGrokRefreshToken() string {
	if !a.IsGrokOAuth() {
		return ""
	}
	return a.GetCredential("refresh_token")
}

func (a *Account) SupportsOpenAIEndpointCapability(capability OpenAIEndpointCapability) bool {
	if a == nil {
		return false
	}
	if capability == "" {
		return true
	}
	if !a.IsOpenAICompatible() {
		return false
	}
	if a.IsGrok() {
		switch capability {
		case OpenAIEndpointCapabilityChatCompletions, OpenAIEndpointCapabilityResponses:
			return true
		case OpenAIEndpointCapabilityGrokMediaGeneration:
			eligible, _ := a.GrokMediaGenerationEligibility()
			return eligible || a.CanProbeGrokMediaEligibility()
		default:
			return false
		}
	}

	switch capability {
	case OpenAIEndpointCapabilityChatCompletions:
	case OpenAIEndpointCapabilityLive:
		return a.Platform == PlatformOpenAI &&
			a.Type == AccountTypeOAuth &&
			!a.IsOpenAIPersonalAccessToken() &&
			!a.IsOpenAIAgentIdentity()
	case OpenAIEndpointCapabilityResponses:
		// Domestic and multi-protocol API-key providers may expose only
		// /v1/chat/completions or route per model across native protocols.
		// The gateway transparently bridges/routes Responses requests, so both
		// capabilities are schedulable.
		if isDomesticOpenAICompatiblePlatform(a.Platform) || a.IsMultiProtocolAPIKey() {
			capability = OpenAIEndpointCapabilityChatCompletions
		} else {
			if a.Type == AccountTypeAPIKey && !openai_compat.ShouldUseResponsesAPI(a.Extra) {
				return false
			}
			capability = OpenAIEndpointCapabilityChatCompletions
		}
	case OpenAIEndpointCapabilityAlphaSearch:
		if a.Type != AccountTypeOAuth && a.Type != AccountTypeAPIKey {
			return false
		}
	case OpenAIEndpointCapabilityEmbeddings:
		if a.Type != AccountTypeAPIKey {
			return false
		}
	default:
		return false
	}

	configured, found := a.openAIEndpointCapabilitySet()
	if !found {
		return true
	}
	if capability == OpenAIEndpointCapabilityAlphaSearch && configured[string(OpenAIEndpointCapabilityChatCompletions)] {
		return true
	}
	return configured[string(capability)]
}

// CanProbeGrokMediaEligibility permits a first billing probe only when no
// observation is stored. A malformed or incomplete observation is not a miss.
func (a *Account) CanProbeGrokMediaEligibility() bool {
	if a == nil || !a.IsGrokOAuth() {
		return false
	}
	if _, overridden := grokMediaEligibilityOverride(a.Extra); overridden {
		return false
	}
	_, observed := a.Extra[grokBillingExtraKey]
	return !observed
}

func (a *Account) GrokMediaGenerationEligibility() (bool, string) {
	if a == nil || !a.IsGrok() {
		return false, "not_grok"
	}
	if override, ok := grokMediaEligibilityOverride(a.Extra); ok {
		if override {
			return true, "override_enabled"
		}
		return false, "override_disabled"
	}
	if a.Type != AccountTypeOAuth {
		return true, "non_oauth"
	}
	billing, err := grokBillingSnapshotFromExtra(a.Extra)
	if err != nil || billing == nil {
		return false, "billing_unobserved"
	}
	if grokBillingReportsForbidden(billing) {
		return false, "billing_forbidden"
	}
	if isGrokFreeSubscriptionTier(billing.Plan) || isKnownGrokFreeAccount(a) {
		return false, "billing_free_tier"
	}
	// Even HTTP 200 can be unusable when both windows fail to parse. Do not
	// accept missing/failed current evidence or retained quota on a failed read.
	if billing.StatusCode < http.StatusOK || billing.StatusCode >= http.StatusMultipleChoices ||
		billing.WeeklyStatusCode == http.StatusUnauthorized || billing.MonthlyStatusCode == http.StatusUnauthorized ||
		len(billing.FailedWindows) >= 2 {
		return false, "billing_inconclusive"
	}
	if !isGrokUnknownSubscriptionTier(billing.Plan) || billing.UsagePercent != nil || billing.UsedPercent != nil ||
		(billing.MonthlyLimitCents != nil && *billing.MonthlyLimitCents > 0) {
		return true, "eligible"
	}
	return true, "billing_inconclusive"
}

func grokMediaEligibilityOverride(extra map[string]any) (bool, bool) {
	if extra == nil {
		return false, false
	}
	raw, exists := extra[GrokMediaEligibleExtraKey]
	if !exists || raw == nil {
		return false, false
	}
	value, ok := raw.(bool)
	return value, ok
}

func (a *Account) openAIEndpointCapabilitySet() (map[string]bool, bool) {
	if a == nil || a.Credentials == nil {
		return nil, false
	}
	raw, found := a.Credentials[openAIEndpointCapabilitiesCredentialKey]
	if !found || raw == nil {
		return nil, false
	}
	result := make(map[string]bool)
	add := func(value string) {
		value = strings.ToLower(strings.TrimSpace(value))
		if value != "" {
			result[value] = true
		}
	}
	switch capabilities := raw.(type) {
	// 空容器（{} / []）与未配置一致：不限制任何能力。
	// 避免 OAuth 账号因 API 直写/导入/历史数据遗留的空对象而被调度器静默排除（V07-R48 / #5530）。
	// 注意：非空但全 false / 类型异常的数据仍视为「已配置且不含能力」，保持原行为。
	case []any:
		if len(capabilities) == 0 {
			return nil, false
		}
		for _, item := range capabilities {
			if value, ok := item.(string); ok {
				add(value)
			}
		}
	case []string:
		if len(capabilities) == 0 {
			return nil, false
		}
		for _, value := range capabilities {
			add(value)
		}
	case map[string]any:
		if len(capabilities) == 0 {
			return nil, false
		}
		for key, value := range capabilities {
			if enabled, ok := value.(bool); ok && enabled {
				add(key)
			}
		}
	case map[string]bool:
		if len(capabilities) == 0 {
			return nil, false
		}
		for key, enabled := range capabilities {
			if enabled {
				add(key)
			}
		}
	}
	return result, true
}
