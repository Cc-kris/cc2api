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

// GrokModelCapacityFailureReason marks Grok 429 model-capacity pressure so the
// failover loop enforces a hard single-replay cap independent of the per-attempt
// deadline reconstructed after each upstream response.
const GrokModelCapacityFailureReason GatewayFailureReason = "grok_model_capacity"

// EffectiveSameAccountRetryCap returns an error-specific hard cap on same-account
// retries when > 0. The cap cannot override an explicit account budget of zero.
func (e *UpstreamFailoverError) EffectiveSameAccountRetryCap() int {
	if e == nil {
		return 0
	}
	if e.Reason == GrokModelCapacityFailureReason {
		return 1
	}
	return 0
}

func isGrokFreeUsageExhaustedBody(responseBody []byte) bool {
	if len(responseBody) == 0 {
		return false
	}
	raw := strings.ToLower(string(responseBody))
	return strings.Contains(raw, "free-usage-exhausted") ||
		strings.Contains(raw, "free_usage") ||
		strings.Contains(raw, "free usage")
}

// grokRetryableOnSameAccount separates Grok capacity pressure from ordinary
// rate-limit / free-usage exhaustion. Capacity pressure is retryable once on
// the same account; ordinary 429s only retry when pool-mode explicitly allows
// it, and free-usage exhaustion never retries on the same account.
func grokRetryableOnSameAccount(account *Account, statusCode int, responseBody []byte) bool {
	if account == nil || account.Platform != PlatformGrok {
		return false
	}
	if isGrokFreeUsageExhaustedBody(responseBody) {
		return false
	}
	if isGrokModelCapacityRejection(statusCode, responseBody) {
		return true
	}
	return account.IsPoolMode() && account.IsPoolModeRetryableStatus(statusCode)
}

func grokSameAccountRetryMetadata(account *Account, statusCode int, responseBody []byte) (bool, time.Duration, time.Time, int, GatewayFailureReason) {
	if !grokRetryableOnSameAccount(account, statusCode, responseBody) {
		return false, 0, time.Time{}, 0, ""
	}
	if !isGrokModelCapacityRejection(statusCode, responseBody) {
		return true, 0, time.Time{}, 0, ""
	}
	return true, 500 * time.Millisecond, time.Now().Add(30 * time.Second), 1, GrokModelCapacityFailureReason
}

// newGrokUpstreamFailoverError builds a Grok failover error while ensuring
// RequestScopedTransient is set ONLY for narrowly classified model-capacity
// shedding, never for ordinary pool-mode 429s.
func newGrokUpstreamFailoverError(account *Account, statusCode int, headers http.Header, responseBody []byte) *UpstreamFailoverError {
	retryable, retryDelay, retryDeadline, _, retryReason := grokSameAccountRetryMetadata(account, statusCode, responseBody)
	return &UpstreamFailoverError{
		StatusCode:               statusCode,
		ResponseBody:             responseBody,
		ResponseHeaders:          headers.Clone(),
		RetryableOnSameAccount:   retryable,
		RequestScopedTransient:   retryReason == GrokModelCapacityFailureReason,
		Reason:                   retryReason,
		SameAccountRetryDelay:    retryDelay,
		SameAccountRetryDeadline: retryDeadline,
	}
}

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
