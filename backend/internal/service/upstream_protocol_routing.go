package service

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/tidwall/gjson"
)

const (
	protocolRulesCredentialKey   = "protocol_rules"
	maxProtocolRules             = 64
	maxProtocolRulePatternLength = 128
)

// ProtocolRule 是一条「模型名模式 → 原生上游协议」映射规则。
// Pattern 支持精确模型 ID 或尾部通配符（foo* / *），按顺序首条命中生效。
type ProtocolRule struct {
	Pattern  string `json:"pattern"`
	Protocol string `json:"protocol"`
	// Protocols 是命中模型支持的全部原生协议，首项即 Protocol（首选）；为空表示只支持
	// Protocol。入站协议在其中时同协议直通，否则走首选协议（见 resolveModelRoutedProtocolFor）。
	Protocols []string `json:"protocols,omitempty"`
}

func isNativeUpstreamProtocol(protocol string) bool {
	switch protocol {
	case APIProtocolChatCompletions, APIProtocolAnthropic, APIProtocolResponses:
		return true
	default:
		return false
	}
}

// normalizeProtocolSet 返回以 preferred 开头、去重且只含原生协议的协议集合。
func normalizeProtocolSet(preferred string, protocols []string) []string {
	set := []string{preferred}
	for _, protocol := range protocols {
		if !isNativeUpstreamProtocol(protocol) || slices.Contains(set, protocol) {
			continue
		}
		set = append(set, protocol)
	}
	return set
}

func normalizeProtocolRuleModelID(model string) string {
	return strings.ToLower(strings.TrimSpace(model))
}

func protocolRulePatternMatches(pattern, model string) bool {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	model = normalizeProtocolRuleModelID(model)
	if pattern == "" || model == "" {
		return false
	}
	if pattern == "*" {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(model, strings.TrimSuffix(pattern, "*"))
	}
	return model == pattern
}

// matchProtocolRules 返回首条命中规则的首选协议；未命中时为 Chat Completions。
func matchProtocolRules(model string, rules []ProtocolRule) string {
	if set, ok := matchProtocolRuleSet(model, rules); ok {
		return set[0]
	}
	return APIProtocolChatCompletions
}

// matchProtocolRuleSet 返回首条命中规则支持的协议集合（首项为首选）；未命中时 ok=false。
func matchProtocolRuleSet(model string, rules []ProtocolRule) ([]string, bool) {
	for _, rule := range rules {
		if !isNativeUpstreamProtocol(rule.Protocol) {
			continue
		}
		if protocolRulePatternMatches(rule.Pattern, model) {
			return normalizeProtocolSet(rule.Protocol, rule.Protocols), true
		}
	}
	return nil, false
}

// hasConfiguredProtocolRules 报告账号凭证是否显式携带了 protocol_rules 键（不静默忽略损坏配置）。
func (a *Account) hasConfiguredProtocolRules() bool {
	if a == nil || a.Credentials == nil {
		return false
	}
	raw, ok := a.Credentials[protocolRulesCredentialKey]
	return ok && raw != nil
}

// parseConfiguredProtocolRules 解析账号凭证中的 protocol_rules，显式区分「未配置」与「配置损坏」。
// 未配置返回 (nil, false, nil)；配置损坏返回 (nil, true, err)。
func (a *Account) parseConfiguredProtocolRules() ([]ProtocolRule, bool, error) {
	if a == nil || a.Credentials == nil {
		return nil, false, nil
	}
	raw, ok := a.Credentials[protocolRulesCredentialKey]
	if !ok || raw == nil {
		return nil, false, nil
	}
	rules, err := parseProtocolRules(raw)
	if err != nil {
		return nil, true, err
	}
	return rules, true, nil
}

func parseProtocolRules(raw any) ([]ProtocolRule, error) {
	items, err := protocolRuleItems(raw)
	if err != nil {
		return nil, err
	}
	if len(items) > maxProtocolRules {
		return nil, fmt.Errorf("protocol_rules supports at most %d entries", maxProtocolRules)
	}
	rules := make([]ProtocolRule, 0, len(items))
	for i, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("protocol_rules[%d] must be an object", i)
		}
		pattern, _ := entry["pattern"].(string)
		protocol, _ := entry["protocol"].(string)
		pattern, err := normalizeProtocolRulePattern(pattern)
		if err != nil {
			return nil, fmt.Errorf("protocol_rules[%d]: %w", i, err)
		}
		protocols, err := protocolRuleProtocols(entry["protocols"])
		if err != nil {
			return nil, fmt.Errorf("protocol_rules[%d]: %w", i, err)
		}
		protocol = strings.TrimSpace(protocol)
		if protocol == "" && len(protocols) > 0 {
			protocol = protocols[0]
		}
		if !isNativeUpstreamProtocol(protocol) {
			return nil, fmt.Errorf("protocol_rules[%d]: protocol must be chat_completions, anthropic, or responses", i)
		}
		rule := ProtocolRule{Pattern: pattern, Protocol: protocol}
		if set := normalizeProtocolSet(protocol, protocols); len(set) > 1 {
			rule.Protocols = set
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

// protocolRuleProtocols 解析规则的 protocols 列表（可缺省）；其中每一项都须为原生协议。
func protocolRuleProtocols(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var items []any
	switch values := raw.(type) {
	case []any:
		items = values
	case []string:
		for _, value := range values {
			items = append(items, value)
		}
	default:
		return nil, fmt.Errorf("protocols must be an array")
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		protocol, _ := item.(string)
		protocol = strings.TrimSpace(protocol)
		if !isNativeUpstreamProtocol(protocol) {
			return nil, fmt.Errorf("protocols must only contain chat_completions, anthropic, or responses")
		}
		out = append(out, protocol)
	}
	return out, nil
}

func protocolRuleItems(raw any) ([]any, error) {
	switch items := raw.(type) {
	case []any:
		return items, nil
	case []map[string]any:
		out := make([]any, 0, len(items))
		for _, item := range items {
			out = append(out, item)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("protocol_rules must be an array")
	}
}

func normalizeProtocolRulePattern(pattern string) (string, error) {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	if pattern == "" {
		return "", fmt.Errorf("pattern is required")
	}
	if len(pattern) > maxProtocolRulePatternLength {
		return "", fmt.Errorf("pattern is too long")
	}
	if strings.ContainsAny(pattern, " \t") {
		return "", fmt.Errorf("pattern must not contain whitespace")
	}
	star := strings.Count(pattern, "*")
	if star > 1 || (star == 1 && !strings.HasSuffix(pattern, "*")) {
		return "", fmt.Errorf("pattern may use a single trailing * wildcard")
	}
	return pattern, nil
}

// NormalizeProtocolRulesCredentials 校验并原地规范化 credentials.protocol_rules。
// 未携带该字段时为 no-op，使旧账号继续使用内置默认表。
func NormalizeProtocolRulesCredentials(credentials map[string]any) error {
	if credentials == nil {
		return nil
	}
	raw, ok := credentials[protocolRulesCredentialKey]
	if !ok || raw == nil {
		return nil
	}
	rules, err := parseProtocolRules(raw)
	if err != nil {
		return infraerrors.New(http.StatusBadRequest, "INVALID_PROTOCOL_RULES", err.Error())
	}
	encoded := make([]any, 0, len(rules))
	for _, rule := range rules {
		item := map[string]any{
			"pattern":  rule.Pattern,
			"protocol": rule.Protocol,
		}
		if len(rule.Protocols) > 1 {
			protocols := make([]any, 0, len(rule.Protocols))
			for _, protocol := range rule.Protocols {
				protocols = append(protocols, protocol)
			}
			item["protocols"] = protocols
		}
		encoded = append(encoded, item)
	}
	credentials[protocolRulesCredentialKey] = encoded
	return nil
}

// resolveUpstreamProtocol 决定 OpenAI 网关本次请求发往上游的协议
// （chat_completions / responses / anthropic），是 /v1/responses、
// /v1/chat/completions、/v1/messages 三个入站入口共用的唯一判定。
// 只做判断，不改写请求体、不发请求；各入口再按「入站 × 上游」选择转换路径。
//
// inbound 为入站协议；/v1/chat/completions 收到 Responses 形状请求体时按
// responses 计。model 取 upstreamRoutingModel 的结果（按模型分流或配置了
// credentials.protocol_rules 的账号使用）。
// catalog 为上游模型目录给出的该模型支持的协议（见 model_protocol_catalog.go），未知时为 nil。
//
// 优先级：
//  1. 按模型分流的供应商（多模型聚合平台）：显式固定 api_protocol 直接生效；否则先得到
//     该模型支持的协议集合（账号 protocol_rules 优先于目录与 profile 默认规则），
//     入站协议在集合中时同协议直通，不在时走集合首项（首选协议）。
//  2. 按入站协议分流的多协议供应商（单一厂商）：显式固定 api_protocol 直接生效；
//     未固定时若账号配置了 credentials.protocol_rules 且命中该模型，则账号规则优先；
//     否则国产单一厂商保留既有兼容行为（Responses 入站仅显式配置 responses 基址时走原生，
//     其余走受控 Chat Completions），非国产按入站直通或回落 Chat Completions。
//  3. 非多协议平台：按 shouldForwardOpenAIResponsesViaRawChatCompletions 判定
//     Chat Completions 或 Responses。
//
// Grok 在 Responses / Chat Completions 入口有专属链路，须在调用本函数前分流。
func resolveUpstreamProtocol(account *Account, inbound, model string, catalog []string) string {
	if account == nil {
		return APIProtocolResponses
	}
	if account.routesByModel() {
		return account.resolveModelRoutedProtocolFor(model, inbound, catalog)
	}
	if account.IsMultiProtocolAPIKey() {
		explicitProto := strings.ToLower(strings.TrimSpace(account.GetCredential(openAIAPIProtocolCredential)))
		switch explicitProto {
		case APIProtocolAnthropic:
			return APIProtocolAnthropic
		case APIProtocolChatCompletions:
			return APIProtocolChatCompletions
		case APIProtocolResponses:
			if account.SupportsNativeCNResponses() && (!account.IsCNProvider() || (inbound == APIProtocolResponses && account.UsesNativeResponsesForDomesticProvider())) {
				return APIProtocolResponses
			}
			return APIProtocolChatCompletions
		}

		if rules, configured, err := account.parseConfiguredProtocolRules(); configured {
			if err != nil {
				slog.Warn("account_protocol_rules_invalid",
					"account_id", account.ID,
					"platform", account.Platform,
					"error", err,
				)
			} else if set, ok := matchProtocolRuleSet(model, rules); ok {
				if slices.Contains(set, inbound) {
					return inbound
				}
				return set[0]
			}
		}

		// 国产单一厂商未配置自定义规则时保留 CCAI 既有兼容行为：
		// - Responses 入站仅显式配置 api_base_urls.responses 时走原生 Responses；
		// - Chat / Messages 入站走受控 Chat Completions（原生 Anthropic 需显式 api_protocol=anthropic 或 protocol_rules）。
		if account.IsCNProvider() {
			if inbound == APIProtocolResponses && account.UsesNativeResponsesForDomesticProvider() {
				return APIProtocolResponses
			}
			return APIProtocolChatCompletions
		}

		if account.IsAdaptiveAPIProtocol() {
			if account.providerSupportsProtocol(inbound) {
				return inbound
			}
			return APIProtocolChatCompletions
		}
		return APIProtocolChatCompletions
	}
	if shouldForwardOpenAIResponsesViaRawChatCompletions(account) {
		return APIProtocolChatCompletions
	}
	return APIProtocolResponses
}

// resolveModelRoutedProtocol 返回按模型分流账号对该模型的首选上游协议（不考虑入站
// 协议与上游模型目录），供连接测试等没有入站协议的场景使用。
func (a *Account) resolveModelRoutedProtocol(model string) string {
	return a.resolveModelRoutedProtocolFor(model, "", nil)
}

// resolveModelRoutedProtocolFor 按模型名解析按模型分流账号的上游协议：显式 pinned
// 协议直接生效；否则取该模型支持的协议集合，入站协议在其中时同协议直通（省去一次
// 协议转换），不在时走首选协议。
func (a *Account) resolveModelRoutedProtocolFor(model, inbound string, catalog []string) string {
	switch proto := a.GetAPIProtocol(); proto {
	case APIProtocolChatCompletions, APIProtocolAnthropic, APIProtocolResponses:
		return proto
	}
	set := a.modelProtocolSet(model, catalog)
	if slices.Contains(set, inbound) {
		return inbound
	}
	return set[0]
}

// modelProtocolSet 返回模型支持的上游协议集合（首项为首选），来源依次为：
//  1. 账号 protocol_rules 中命中的规则（管理员显式配置，优先于目录与 profile 默认规则）；
//  2. 上游模型目录（catalog）：首选沿用内置规则对该模型的首选（在集合内时），否则取目录首项；
//  3. profile 内置规则——仅在账号未配置 protocol_rules 时，已配置（含损坏）不静默回退内置规则；
//  4. Chat Completions，避免落入 Responses 转换链。
func (a *Account) modelProtocolSet(model string, catalog []string) []string {
	rules, configured, err := a.parseConfiguredProtocolRules()
	if configured {
		if err != nil {
			slog.Warn("account_protocol_rules_invalid",
				"account_id", a.ID,
				"platform", a.Platform,
				"error", err,
			)
		} else if set, ok := matchProtocolRuleSet(model, rules); ok {
			return set
		}
	}
	profileRules := a.providerProfile().Endpoints(a.providerAccountMode()).ProtocolRules
	if set := a.supportedCatalogProtocols(catalog); len(set) > 0 {
		preferred := matchProtocolRules(model, profileRules)
		if slices.Contains(set, preferred) {
			return normalizeProtocolSet(preferred, set)
		}
		return set
	}
	if !configured {
		if set, ok := matchProtocolRuleSet(model, profileRules); ok {
			return set
		}
	}
	return []string{APIProtocolChatCompletions}
}

// supportedCatalogProtocols 过滤出账号接入模式确有原生端点的目录协议。
func (a *Account) supportedCatalogProtocols(catalog []string) []string {
	out := make([]string, 0, len(catalog))
	for _, protocol := range catalog {
		if isNativeUpstreamProtocol(protocol) && a.providerSupportsProtocol(protocol) && !slices.Contains(out, protocol) {
			out = append(out, protocol)
		}
	}
	return out
}

func resolveMappedUpstreamModel(account *Account, body []byte, defaultMappedModel string) string {
	original := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	billing := resolveOpenAIForwardModel(account, original, defaultMappedModel)
	return normalizeOpenAIModelForUpstream(account, billing)
}

// upstreamRoutingModel 返回参与协议分流的模型名：按模型分流或配置了 credentials.protocol_rules
// 的账号按账号模型映射与上游归一后的名字匹配规则；其余账号的分流与模型无关，返回空串。
func upstreamRoutingModel(account *Account, body []byte, defaultMappedModel string) string {
	if !account.routesByModel() && !account.hasConfiguredProtocolRules() {
		return ""
	}
	return resolveMappedUpstreamModel(account, body, defaultMappedModel)
}

// convertResponsesShapedChatBody 把发到 /v1/chat/completions 的 Responses 形状
// 请求体（Cursor 兼容）转换为 Chat Completions 请求体。
func (s *OpenAIGatewayService) convertResponsesShapedChatBody(body []byte) ([]byte, error) {
	var responsesReq apicompat.ResponsesRequest
	if err := json.Unmarshal(body, &responsesReq); err != nil {
		return nil, fmt.Errorf("parse responses-shaped chat completions request: %w", err)
	}
	chatReq, err := apicompat.ResponsesToChatCompletionsRequestWithOptions(
		&responsesReq,
		&apicompat.ResponsesToChatOptions{ReasoningContentByID: s.reasoningContentByID},
	)
	if err != nil {
		return nil, fmt.Errorf("convert responses-shaped chat completions request: %w", err)
	}
	chatBody, err := json.Marshal(chatReq)
	if err != nil {
		return nil, fmt.Errorf("marshal converted chat completions request: %w", err)
	}
	return chatBody, nil
}
