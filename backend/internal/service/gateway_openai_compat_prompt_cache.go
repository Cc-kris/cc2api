package service

import (
	"context"
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// applyOpenAICompatPromptCacheBreakpoints 给协议转换（OpenAI Chat Completions /
// Responses → Anthropic Messages）生成的请求体补上 prompt caching 断点。
//
// OpenAI 协议没有 cache_control 的表达能力，ResponsesToAnthropicRequest 不会写
// 任何 cache_control，导致 OpenAI 端点的 Claude 请求 cache_read/creation 恒为 0
// （issue #93）。这里按 Parrot / 原生 OAuth 链路的同一套策略补断点：
//
//  1. system 最后一个 block（string 先升级为单块 text 数组）
//  2. tools 最后一个非 deferred 工具（复用 applyToolsLastCacheBreakpoint）
//  3. messages 最后一条 + messages≥4 时倒数第二个 user（复用 addMessageCacheBreakpoints）
//
// 总块数上限（4）由紧随其后的 enforceCacheControlLimit 兜底。
// 纯副作用函数，字段缺失时 no-op。
func applyOpenAICompatPromptCacheBreakpoints(body []byte) []byte {
	body = injectCacheControlOnLastSystemBlock(body)
	body = applyToolsLastCacheBreakpoint(body)
	body = addMessageCacheBreakpoints(body)
	return body
}

// injectCacheControlOnLastSystemBlock 在 system 最后一个 block 上注入
// cache_control 断点；system 为字符串时升级为单块 text 数组。
// 已有显式 ttl 的断点原样保留。
func injectCacheControlOnLastSystemBlock(body []byte) []byte {
	system := gjson.GetBytes(body, "system")
	if !system.Exists() {
		return body
	}

	rawCC := fmt.Sprintf(`{"type":"ephemeral","ttl":%q}`, claude.DefaultCacheControlTTL)

	if system.Type == gjson.String {
		text := system.String()
		if text == "" {
			return body
		}
		blockRaw := fmt.Sprintf(`[{"type":"text","text":%s,"cache_control":%s}]`, mustJSONString(text), rawCC)
		if next, err := sjson.SetRawBytes(body, "system", []byte(blockRaw)); err == nil {
			body = next
		}
		return body
	}

	if !system.IsArray() {
		return body
	}
	arr := system.Array()
	if len(arr) == 0 {
		return body
	}
	lastIdx := len(arr) - 1
	lastBlock := arr[lastIdx]
	if lastBlock.Type != gjson.JSON {
		return body
	}
	existingCC := lastBlock.Get("cache_control")
	if existingCC.Exists() && existingCC.Get("ttl").String() != "" {
		return body
	}
	if existingCC.Exists() {
		if next, err := sjson.SetBytes(body, fmt.Sprintf("system.%d.cache_control.ttl", lastIdx), claude.DefaultCacheControlTTL); err == nil {
			body = next
		}
		return body
	}
	if next, err := sjson.SetRawBytes(body, fmt.Sprintf("system.%d.cache_control", lastIdx), []byte(rawCC)); err == nil {
		body = next
	}
	return body
}

// openAICompatPromptCacheEnabled 读取灰度开关：复用 advanced_cache_config 里
// 长期空挂的 upstream_prompt_cache_enabled（默认 true），可一键回退到 #93 之前
// 的行为。
func (s *GatewayService) openAICompatPromptCacheEnabled(ctx context.Context) bool {
	if s == nil || s.settingService == nil {
		return true
	}
	cfg, err := s.settingService.GetAdvancedCacheConfig(ctx)
	if err != nil {
		return true
	}
	return cfg.UpstreamPromptCacheEnabled
}
