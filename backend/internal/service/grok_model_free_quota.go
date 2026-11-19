package service

import (
	"context"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const grokModelFreeQuotaCooldown = 10 * time.Minute

var (
	grokModelFreeQuotaMessage = regexp.MustCompile(`(?i)\bfor\s+(?:the\s+)?model\s+['"\x60]?(grok-[a-z0-9]+(?:[._-][a-z0-9]+)*)\b`)
	grokModelFreeQuotaID      = regexp.MustCompile(`^grok-[a-z0-9]+(?:[._-][a-z0-9]+)*$`)
)

// Grok sometimes reports exhausted Free usage for just one model. Accept
// only an upstream-named model and explicit Free-usage evidence; an ordinary
// 429 or a general billing error must continue through account-level policy.
func grokModelFreeQuotaScope(status int, body []byte) string {
	if status != http.StatusTooManyRequests && status != http.StatusPaymentRequired {
		return ""
	}
	message := gjson.GetBytes(body, "error.message").String()
	if message == "" {
		message = gjson.GetBytes(body, "message").String()
	}
	if message == "" && !gjson.ValidBytes(body) {
		message = string(body)
	}
	code := strings.ToLower(gjson.GetBytes(body, "error.code").String())
	if code == "" {
		code = strings.ToLower(gjson.GetBytes(body, "code").String())
	}
	low := strings.ToLower(message)
	freeCode := strings.Contains(code, "free-usage-exhausted") || strings.Contains(code, "free_usage_exhausted")
	freeText := (strings.Contains(low, "free usage") || strings.Contains(low, "free quota")) &&
		(strings.Contains(low, "exhaust") || strings.Contains(low, "used all") || strings.Contains(low, "limit") || strings.Contains(low, "no remaining"))
	if !freeCode && !freeText {
		return ""
	}
	if match := grokModelFreeQuotaMessage.FindStringSubmatch(message); len(match) == 2 && len(match[1]) <= 128 {
		return strings.ToLower(match[1])
	}
	for _, path := range []string{"error.model", "model"} {
		model := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, path).String()))
		if len(model) <= 128 && grokModelFreeQuotaID.MatchString(model) {
			return model
		}
	}
	return ""
}

func (s *OpenAIGatewayService) handleGrokModelFreeQuota(ctx context.Context, account *Account, status int, headers http.Header, body []byte, now time.Time) bool {
	if account.ID <= 0 || !account.IsGrokOAuth() {
		return false
	}
	model := grokModelFreeQuotaScope(status, body)
	if model == "" {
		return false
	}
	until := now.Add(grokModelFreeQuotaCooldown)
	if reset, _, authoritative := grokRateLimitResetWithAuthority(parseGrokQuotaSnapshot(headers, status, now), now); authoritative {
		until = reset
	}
	if s.accountRepo != nil && ctx.Err() == nil {
		stateCtx, cancel := openAIAccountStateContext(ctx)
		defer cancel()
		if err := s.accountRepo.SetModelRateLimit(stateCtx, account.ID, model, until); err != nil {
			slog.Warn("persist_grok_model_free_quota_failed", "account_id", account.ID, "model", model, "error", err)
		}
	}
	return true
}
