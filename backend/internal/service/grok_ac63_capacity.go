package service

import (
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// grokModelCapacityCooldown bounds how long a Grok account is taken out of
// rotation after the upstream reports model capacity pressure. Capacity is
// upstream/model pressure rather than account quota exhaustion, so the cool is
// intentionally much shorter than grokRateLimitFallbackCooldown (2m) and never
// installs an account-wide rate limit. V06-AC63 pins it at one minute.
const grokModelCapacityCooldown = time.Minute

// isGrokModelCapacityRejection reports whether a Grok upstream response is
// concurrency/capacity pressure rather than quota, entitlement, billing or
// requests that the client can fix. Classification is deliberately narrow:
//   - only 429 (capacity is reported as a transient rate-limit status);
//   - quota/free-usage/billing/entitlement/credit wording always wins, because
//     those failures belong to the account quota path and must cool the
//     account instead of being treated as transient model pressure.
func isGrokModelCapacityRejection(statusCode int, responseBody []byte) bool {
	if statusCode != http.StatusTooManyRequests || len(responseBody) == 0 {
		return false
	}

	raw := strings.ToLower(string(responseBody))
	for _, quotaMarker := range []string{
		"quota",
		"free usage",
		"free_usage",
		"billing",
		"entitlement",
		"credits",
	} {
		if strings.Contains(raw, quotaMarker) {
			return false
		}
	}

	code := strings.ToLower(strings.TrimSpace(gjson.GetBytes(responseBody, "error.code").String()))
	switch code {
	case "model_capacity", "engine_overloaded", "server_busy", "too_many_concurrent_requests", "capacity_exceeded":
		return true
	}

	message := strings.ToLower(strings.TrimSpace(firstNonEmpty(
		gjson.GetBytes(responseBody, "error.message").String(),
		gjson.GetBytes(responseBody, "message").String(),
	)))
	switch {
	case strings.Contains(message, "capacity"),
		strings.Contains(message, "overloaded"),
		strings.Contains(message, "server_busy"),
		strings.Contains(message, "too many concurrent"),
		strings.Contains(message, "engine_overloaded"):
		return true
	}
	return false
}
