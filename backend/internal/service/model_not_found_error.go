package service

import (
	"encoding/json"
	"net/http"
	"strings"
)

var upstreamModelNotFoundPhrases = []string{
	"model not found",
	"model does not exist",
	"unknown model",
	"no such model",
	"model is not supported",
	"unsupported model",
	"model was not found",
	"model is not found",
}

func isUpstreamModelNotFoundError(statusCode int, body []byte) bool {
	if statusCode != http.StatusNotFound {
		return false
	}
	code := normalizeUpstreamErrorCode(extractUpstreamErrorCode(body))
	if code != "" && !isNumericStatusCode(code) {
		if isExplicitAuthErrorCode(code) {
			return false
		}
		if isExplicitModelNotFoundCode(code) {
			return true
		}
		if code == "endpoint_not_found" || code == "route_not_found" {
			return false
		}
	}

	rawMsg := strings.TrimSpace(extractUpstreamErrorMessage(body))
	if rawMsg == "" && !json.Valid(body) {
		rawMsg = strings.TrimSpace(string(body))
	}
	if rawMsg == "" {
		return false
	}
	return matchesUpstreamModelNotFoundMessage(rawMsg)
}

func matchesUpstreamModelNotFoundMessage(rawMsg string) bool {
	lowerRaw := strings.ToLower(strings.TrimSpace(rawMsg))
	normalized := normalizeModelNotFoundBody([]byte(rawMsg))
	if normalized == "" {
		return false
	}
	for _, phrase := range upstreamModelNotFoundPhrases {
		if strings.Contains(normalized, phrase) {
			return true
		}
	}
	// 匹配带具体模型名的标准句式，如：
	// - "The model 'gpt-5.4' does not exist"
	// - "The requested model was not found"
	// - "models/gemini-x is not found for API version v1beta"
	if strings.Contains(normalized, "the model ") &&
		(strings.Contains(normalized, "does not exist") ||
			strings.Contains(normalized, "was not found") ||
			strings.Contains(normalized, "is not found") ||
			strings.Contains(normalized, "not found")) {
		return true
	}
	if strings.Contains(normalized, "requested model") &&
		(strings.Contains(normalized, "not found") || strings.Contains(normalized, "does not exist")) {
		return true
	}
	if strings.Contains(normalized, "model ") && strings.Contains(normalized, "does not exist") {
		return true
	}
	if strings.Contains(lowerRaw, "models/") &&
		!strings.Contains(normalized, "endpoint") &&
		(strings.Contains(normalized, "is not found") ||
			strings.Contains(normalized, "was not found") ||
			strings.Contains(normalized, "does not exist")) {
		return true
	}
	return false
}

func isModelNotFoundError(statusCode int, body []byte) bool {
	return isUpstreamModelNotFoundError(statusCode, body) || statusCode == http.StatusNotFound
}

// openAICodexPlanGatedModelPhrase matches the deterministic Codex 400 returned
// when a ChatGPT OAuth account's plan cannot serve the requested model, e.g.
// {"detail":"The 'gpt-5.6-sol' model is not supported when using Codex with a ChatGPT account."}
// The phrase is compared against the normalized body (lowercased, "_"/"-"
// folded to spaces), so it also matches the same message embedded in
// error.message-style payloads.
const openAICodexPlanGatedModelPhrase = "model is not supported when using codex"

// isOpenAICodexPlanGatedModelError reports whether the upstream response is the
// deterministic Codex rejection of a plan-gated model on a ChatGPT account.
// Unlike transient failures, retrying the same account cannot succeed until the
// account's plan changes, so callers should treat it like model-not-found and
// cool the (account, model) pair down instead of re-selecting the account.
func isOpenAICodexPlanGatedModelError(statusCode int, body []byte) bool {
	if statusCode != http.StatusBadRequest {
		return false
	}
	normalized := normalizeModelNotFoundBody(body)
	if normalized == "" {
		return false
	}
	return strings.Contains(normalized, openAICodexPlanGatedModelPhrase)
}

func normalizeModelNotFoundBody(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	normalized := strings.ToLower(string(body))
	normalized = strings.NewReplacer("_", " ", "-", " ", "'", " ", "\"", " ", "`", " ", "\n", " ", "\r", " ", "\t", " ").Replace(normalized)
	return strings.Join(strings.Fields(normalized), " ")
}
