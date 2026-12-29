package service

import "strings"

// 多协议 API Key 供应商使用的上游协议标识（与 account.go 中的 OpenAIAPIProtocol* 同源）。
const (
	APIProtocolAdaptive        = OpenAIAPIProtocolAdaptive
	APIProtocolChatCompletions = OpenAIAPIProtocolChat
	APIProtocolAnthropic       = OpenAIAPIProtocolAnthropic
	APIProtocolResponses       = OpenAIAPIProtocolResponses
)

// 国产多协议供应商各接入模式的官方默认端点。
// Chat / Responses 默认值严格与 CCAI 既有 account.go 默认端点一致，
// Anthropic 基址的上游路径为 {base}/v1/messages。
const (
	DefaultKimiPayGBaseURL    = "https://api.moonshot.cn"
	DefaultKimiCodingBaseURL  = "https://api.kimi.com/coding/v1"
	DefaultZhipuPayGBaseURL   = "https://open.bigmodel.cn/api/paas"
	DefaultZhipuCodingBaseURL = "https://open.bigmodel.cn/api/coding/paas/v4"
	DefaultDeepSeekBaseURL    = "https://api.deepseek.com"
	// MiniMax 按量付费与 Coding/Token Plan 共用推理域名，靠 API Key 区分套餐。
	DefaultMiniMaxBaseURL = "https://api.minimaxi.com/v1"
	// DefaultMiniMaxTestModel 是 MiniMax 管理端连接测试与渠道监控默认探测模型。
	DefaultMiniMaxTestModel = "MiniMax-M2.7"
	// Command Code Provider API：Chat Completions / Responses / models 共用 /provider/v1 基址。
	DefaultCommandCodeBaseURL = "https://api.commandcode.ai/provider/v1"
	// Cline API：只提供 Chat Completions（{base}/chat/completions）与模型列表。
	DefaultClineBaseURL = "https://api.cline.bot/api/v1"

	DefaultKimiPayGAnthropicBaseURL   = "https://api.moonshot.cn/anthropic"
	DefaultKimiCodingAnthropicBaseURL = "https://api.kimi.com/coding"
	DefaultZhipuAnthropicBaseURL      = "https://open.bigmodel.cn/api/anthropic"
	DefaultDeepSeekAnthropicBaseURL   = "https://api.deepseek.com/anthropic"
	DefaultMiniMaxAnthropicBaseURL    = "https://api.minimaxi.com/anthropic"
	// Command Code 的 Anthropic 端点为 /provider/v1/messages（Claude 系模型只在此端点提供）。
	DefaultCommandCodeAnthropicBaseURL = "https://api.commandcode.ai/provider"
)

// ProviderEndpoints 是多协议 API Key 供应商在某个接入模式下的官方默认端点与
// 内置分流规则。账号凭证里的 base_url / api_base_urls / protocol_rules 仍优先于这里。
type ProviderEndpoints struct {
	// BaseURLs 以上游协议（chat_completions / responses / anthropic）为键，
	// 值为该协议的官方默认基址。缺少某协议的条目即表示该模式不提供该原生端点。
	// Anthropic 基址的上游路径为 {base}/v1/messages。
	BaseURLs map[string]string
	// ProtocolRules 是按模型分流的内置默认表（首条命中生效）；为空表示该模式
	// 不按模型分流，由账号 api_protocol 决定上游协议。
	ProtocolRules []ProtocolRule
}

// ProviderRouting 决定多协议供应商账号如何选择上游协议。
type ProviderRouting string

const (
	// ProviderRoutingByInbound 适用于单一厂商：模型在各原生端点都可用，adaptive 账号
	// 按入站协议选同协议端点，供应商不提供该协议时回落 Chat Completions。
	ProviderRoutingByInbound ProviderRouting = "by_inbound"
	// ProviderRoutingByModel 适用于多模型聚合平台：每个模型只在某一协议端点提供，
	// 按 protocol_rules 以模型名选协议，与入站协议无关。
	ProviderRoutingByModel ProviderRouting = "by_model"
)

// ProviderProfile 描述一个多协议 API Key 供应商（国产厂商或多模型聚合平台）的
// 静态数据：各接入模式的默认端点、内置分流规则与端点路径约定。
// 额度解析、会话头等行为差异不在这里，仍由各自的代码路径处理。
type ProviderProfile struct {
	Platform string
	// DefaultMode 在 credentials.account_mode 缺失或不在 Modes 中时使用。
	DefaultMode string
	Modes       map[string]ProviderEndpoints
	// Routing 为空时按 ProviderRoutingByInbound 处理。
	Routing ProviderRouting
	// ResponsesPath 覆盖 Responses 端点路径（按 buildOpenAIEndpointURL 的版本感知
	// 规则拼接），空值为 /v1/responses。对自定义 base_url 的账号同样生效。
	ResponsesPath string
	// DefaultTestModel 是管理端连接测试未指定模型时使用的模型；空值时按各协议的
	// 通用默认模型。
	DefaultTestModel string
	// ModelCatalog 表示上游 {Chat Completions 基址}/models 为每个模型给出
	// supported_endpoints；按模型分流时据此判断模型支持哪些协议（见 model_protocol_catalog.go）。
	ModelCatalog bool
}

// DefaultMiniMaxModelIDs 返回 MiniMax 内置常见官方模型 ID（默认测试模型居首）。
func DefaultMiniMaxModelIDs() []string {
	return []string{
		DefaultMiniMaxTestModel,
		"MiniMax-M2.7-highspeed",
		"MiniMax-M3",
		"MiniMax-M2.5",
		"MiniMax-M2.1",
		"MiniMax-M2",
	}
}

// ProviderDefaultTestModel 返回账号连接测试未指定模型时的默认模型；非多协议供应商或
// 未设置时为空。
func (a *Account) ProviderDefaultTestModel() string {
	return a.providerDefaultTestModel()
}

// providerDefaultTestModel 返回账号连接测试未指定模型时的默认模型；非多协议供应商或
// 未设置时为空。
func (a *Account) providerDefaultTestModel() string {
	profile := a.providerProfile()
	if profile == nil {
		return ""
	}
	// Cline 订阅了 ClinePass 的账号用订阅模型测试，不消耗积分；ClinePass 钱包冷却中
	// （窗口用满等）时改用按量模型，否则测试必然失败，而积分模型照常可用。
	if a.IsCline() && a.clinePassSubscribed() && !a.isRateLimitActiveForKey(clinePassRateLimitKey) {
		return DefaultClinePassTestModel
	}
	return profile.DefaultTestModel
}

// DefaultAvailableModelsForAccount 返回新多协议平台（OpenCode / Cline / Command Code / MiniMax）
// 在未配置 model_mapping 时提供给管理端测试弹窗的默认模型 ID 列表（首项为该账号真实默认测试模型，
// 去重且顺序确定）。非上述平台返回 nil, false，由调用方维持既有逻辑。
func DefaultAvailableModelsForAccount(account *Account) ([]string, bool) {
	if account == nil {
		return nil, false
	}
	defaultModel := account.ProviderDefaultTestModel()
	switch account.Platform {
	case PlatformOpenCodeGo:
		return prependUniqueModelID(defaultModel, DefaultOpenCodeGoModelIDs()), true
	case PlatformCline:
		return prependUniqueModelID(defaultModel, []string{DefaultClineTestModel, DefaultClinePassTestModel}), true
	case PlatformCommandCode:
		return prependUniqueModelID(defaultModel, cachedCatalogModelIDsForAccount(account)), true
	case PlatformMiniMax:
		return prependUniqueModelID(defaultModel, DefaultMiniMaxModelIDs()), true
	default:
		return nil, false
	}
}

func prependUniqueModelID(first string, rest []string) []string {
	out := make([]string, 0, len(rest)+1)
	seen := make(map[string]struct{}, len(rest)+1)
	add := func(id string) {
		trimmed := strings.TrimSpace(id)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	add(first)
	for _, id := range rest {
		add(id)
	}
	return out
}

// Endpoints 返回指定接入模式的端点；未知模式（含带首尾空白的非规范值）回落 DefaultMode，
// 与 Account.GetAccountMode 的精确匹配语义保持一致。
func (p *ProviderProfile) Endpoints(mode string) ProviderEndpoints {
	if p == nil {
		return ProviderEndpoints{}
	}
	if endpoints, ok := p.Modes[mode]; ok {
		return endpoints
	}
	return p.Modes[p.DefaultMode]
}

// DefaultBaseURL 返回指定接入模式与上游协议的官方默认基址；该模式不提供此协议时为空串。
func (p *ProviderProfile) DefaultBaseURL(mode, protocol string) string {
	return p.Endpoints(mode).BaseURLs[protocol]
}

// SupportsProtocol 报告指定接入模式是否提供该协议的原生端点。
func (p *ProviderProfile) SupportsProtocol(mode, protocol string) bool {
	return p.DefaultBaseURL(mode, protocol) != ""
}

// providerProfiles 是多协议 API Key 供应商的单一数据来源。新增同类供应商时在此
// 登记一条即可获得默认端点、原生 Responses 能力判定（有 responses 条目即支持）、
// 上游协议分流方式、Responses 路径约定与 IsMultiProtocolAPIKeyProvider 归属。
// V11-R01 首批仅登记 kimi / zhipu / deepseek，后续新平台随对应阶段接入。
var providerProfiles = map[string]*ProviderProfile{
	PlatformKimi: {
		Platform:    PlatformKimi,
		DefaultMode: AccountModePayG,
		Routing:     ProviderRoutingByInbound,
		Modes: map[string]ProviderEndpoints{
			AccountModePayG: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: DefaultKimiPayGBaseURL,
					APIProtocolResponses:       DefaultKimiPayGBaseURL,
					APIProtocolAnthropic:       DefaultKimiPayGAnthropicBaseURL,
				},
			},
			AccountModeCoding: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: DefaultKimiCodingBaseURL,
					APIProtocolResponses:       DefaultKimiCodingBaseURL,
					APIProtocolAnthropic:       DefaultKimiCodingAnthropicBaseURL,
				},
			},
		},
	},
	PlatformZhipu: {
		Platform:    PlatformZhipu,
		DefaultMode: AccountModePayG,
		Routing:     ProviderRoutingByInbound,
		// 智谱没有原生 Responses 端点，故不登记 responses 条目。
		Modes: map[string]ProviderEndpoints{
			AccountModePayG: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: DefaultZhipuPayGBaseURL,
					APIProtocolAnthropic:       DefaultZhipuAnthropicBaseURL,
				},
			},
			AccountModeCoding: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: DefaultZhipuCodingBaseURL,
					APIProtocolAnthropic:       DefaultZhipuAnthropicBaseURL,
				},
			},
		},
	},
	PlatformDeepSeek: {
		Platform:    PlatformDeepSeek,
		DefaultMode: AccountModePayG,
		Routing:     ProviderRoutingByInbound,
		// DeepSeek 官方 Responses 端点为 /responses（无 /v1 前缀，适配 Codex）。
		ResponsesPath: "/responses",
		Modes: map[string]ProviderEndpoints{
			AccountModePayG: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: DefaultDeepSeekBaseURL,
					APIProtocolResponses:       DefaultDeepSeekBaseURL,
					APIProtocolAnthropic:       DefaultDeepSeekAnthropicBaseURL,
				},
			},
		},
	},
	PlatformMiniMax: {
		Platform:         PlatformMiniMax,
		DefaultMode:      AccountModePayG,
		Routing:          ProviderRoutingByInbound,
		DefaultTestModel: DefaultMiniMaxTestModel,
		Modes: map[string]ProviderEndpoints{
			// 按量付费与 Coding/Token Plan 共用推理域名，靠 API Key 区分套餐。
			AccountModePayG: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: DefaultMiniMaxBaseURL,
					APIProtocolResponses:       DefaultMiniMaxBaseURL,
					APIProtocolAnthropic:       DefaultMiniMaxAnthropicBaseURL,
				},
			},
			AccountModeCoding: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: DefaultMiniMaxBaseURL,
					APIProtocolResponses:       DefaultMiniMaxBaseURL,
					APIProtocolAnthropic:       DefaultMiniMaxAnthropicBaseURL,
				},
			},
		},
	},
	PlatformCommandCode: {
		Platform:         PlatformCommandCode,
		DefaultMode:      AccountModePayG,
		Routing:          ProviderRoutingByModel,
		DefaultTestModel: DefaultCommandCodeTestModel,
		ModelCatalog:     true,
		// 订阅套餐与 Provider 按量计费共用同一个 API Key 与端点，只有一个接入模式。
		Modes: map[string]ProviderEndpoints{
			AccountModePayG: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: DefaultCommandCodeBaseURL,
					APIProtocolResponses:       DefaultCommandCodeBaseURL,
					APIProtocolAnthropic:       DefaultCommandCodeAnthropicBaseURL,
				},
				ProtocolRules: DefaultCommandCodeProtocolRules(),
			},
		},
	},
	PlatformCline: {
		Platform:         PlatformCline,
		DefaultMode:      AccountModePayG,
		Routing:          ProviderRoutingByInbound,
		DefaultTestModel: DefaultClineTestModel,
		// 按量积分与 ClinePass 订阅共用同一个 API Key 与端点，由模型名决定扣哪一边
		// （cline-pass/* 走订阅），只有一个接入模式；两边的超限分别冷却（见 cline.go）。
		Modes: map[string]ProviderEndpoints{
			AccountModePayG: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: DefaultClineBaseURL,
				},
			},
		},
	},
	PlatformOpenCodeGo: {
		Platform:         PlatformOpenCodeGo,
		DefaultMode:      AccountModeGo,
		Routing:          ProviderRoutingByModel,
		DefaultTestModel: DefaultOpenCodeGoTestModel,
		Modes: map[string]ProviderEndpoints{
			AccountModeGo: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: DefaultOpenCodeGoBaseURL,
					APIProtocolResponses:       DefaultOpenCodeGoBaseURL,
					APIProtocolAnthropic:       DefaultOpenCodeGoAnthropicBaseURL,
				},
				ProtocolRules: DefaultOpenCodeGoProtocolRules(),
			},
			AccountModeZen: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: DefaultOpenCodeZenBaseURL,
					APIProtocolResponses:       DefaultOpenCodeZenBaseURL,
					APIProtocolAnthropic:       DefaultOpenCodeZenAnthropicBaseURL,
				},
				ProtocolRules: DefaultOpenCodeZenProtocolRules(),
			},
		},
	},
}

// LookupProviderProfile 返回 platform 对应的多协议供应商 profile；非此类平台返回 nil。
func LookupProviderProfile(platform string) *ProviderProfile {
	return providerProfiles[platform]
}

// IsMultiProtocolAPIKeyProvider 报告 platform 是否为多协议 API Key 供应商。
// 归属以 provider profile 登记为准。
func IsMultiProtocolAPIKeyProvider(platform string) bool {
	return LookupProviderProfile(platform) != nil
}

// IsMultiProtocolAPIKey 报告账号所属平台是否为已登记的多协议 API Key 供应商。
func (a *Account) IsMultiProtocolAPIKey() bool {
	return a != nil && IsMultiProtocolAPIKeyProvider(a.Platform)
}

func (a *Account) providerProfile() *ProviderProfile {
	if a == nil {
		return nil
	}
	return LookupProviderProfile(a.Platform)
}

// providerAccountMode 返回用于查询 provider profile 的账号接入模式。
// 国产供应商复用 Account.GetAccountMode()，保证默认端点与 Coding Plan 识别、
// 余额/额度服务对 account_mode 的判定 100% 一致（例如带空格的 " coding " 统一视为 payg）。
func (a *Account) providerAccountMode() string {
	if a == nil {
		return ""
	}
	if a.IsOpenCodeGo() {
		return a.GetOpenCodeAccountMode()
	}
	if a.IsCNProvider() {
		return a.GetAccountMode()
	}
	return a.GetCredential("account_mode")
}

// defaultProviderBaseURL 按账号接入模式返回多协议供应商指定协议的官方默认基址；
// 非多协议供应商或协议未知时为空串。
func (a *Account) defaultProviderBaseURL(protocol string) string {
	profile := a.providerProfile()
	if profile == nil {
		return ""
	}
	return profile.DefaultBaseURL(a.providerAccountMode(), protocol)
}

// providerSupportsProtocol 报告账号所在供应商在其接入模式下是否提供该协议的原生端点。
func (a *Account) providerSupportsProtocol(protocol string) bool {
	profile := a.providerProfile()
	return profile != nil && profile.SupportsProtocol(a.providerAccountMode(), protocol)
}

// SupportsNativeCNResponses 报告该多协议供应商在其接入模式下是否提供原生 Responses 端点。
func (a *Account) SupportsNativeCNResponses() bool {
	return a.providerSupportsProtocol(APIProtocolResponses)
}

// routesByModel 报告账号所在供应商是否按模型名分流上游协议（多模型聚合平台）。
func (a *Account) routesByModel() bool {
	profile := a.providerProfile()
	return profile != nil && profile.Routing == ProviderRoutingByModel
}

// RoutesProtocolByInbound 报告账号是否为按入站协议分流的多协议 API Key 供应商
// （单一厂商型，目前即国产厂商）。这类账号共享"显式协议优先、adaptive 选同协议
// 原生端点"的转发、Responses 能力标记与本地 token 估算逻辑；按模型分流的聚合
// 平台由 protocol_rules 决定协议，走 routesByModel 分支。
func (a *Account) RoutesProtocolByInbound() bool {
	profile := a.providerProfile()
	return profile != nil && profile.Routing != ProviderRoutingByModel
}
