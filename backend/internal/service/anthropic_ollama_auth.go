package service

import (
	"strings"
)

// isOllamaCloudAnthropicAuthBaseURL 判定本次实际选用的 Anthropic 上游 base_url
// 是否指向 Ollama Cloud（V09-T45 / AC98）。
//
// The upstream picks Bearer auth from the URL the request really targets, not
// from account.Platform: an Ollama Cloud API key may be stored under any
// OpenAI-gateway platform group (OpenAI/Anthropic/Kimi/Zhipu/DeepSeek all pass
// IsOllamaCloudUsageAccount). The normalization mirrors how the outbound URL is
// assembled, then reuses the strict host check so look-alike hosts, non-https
// schemes, query strings and sub-paths are all rejected.
func isOllamaCloudAnthropicAuthBaseURL(baseURL string) bool {
	return isOllamaCloudBaseURL(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
}

// canonicalAnthropicUpstreamBase is applied after validateUpstreamBaseURL and
// before the endpoint path (/v1/messages, /v1/messages/count_tokens) is appended.
// Only the strict official Ollama Cloud hosts are rewritten: a trailing /v1 is
// removed so the builders do not emit /v1/v1. Every other base, including
// look-alike hosts, sub-paths, Cloudflare and custom relays, is returned unchanged.
func canonicalAnthropicUpstreamBase(validatedURL string) string {
	if !isOllamaCloudAnthropicAuthBaseURL(validatedURL) {
		return validatedURL
	}
	return strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(validatedURL), "/"), "/v1")
}
