package service

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

const (
	grokSpendingLimitProbeCooldown = 10 * time.Minute
	grokNeedsReauthExtraKey        = "grok_needs_reauth"
	grokNeedsReauthReasonExtraKey  = "grok_needs_reauth_reason"
	grokNeedsReauthAtExtraKey      = "grok_needs_reauth_at"
)

// Spending exhaustion recovers at the observed billing reset. Without a
// future reset, allow a short probe instead of inventing a billing window.
func grokSpendingLimitResetAt(account *Account, now time.Time) time.Time {
	billing, _ := grokBillingSnapshotFromExtra(account.Extra)
	if billing != nil {
		for _, raw := range []string{billing.PeriodEnd, billing.BillingPeriodEnd} {
			if resetAt, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil && resetAt.After(now) {
				return resetAt
			}
		}
	}
	return now.Add(grokSpendingLimitProbeCooldown)
}

func isGrokSpendingLimitError(responseBody []byte) bool {
	for _, path := range []string{"code", "error.code"} {
		if strings.EqualFold(strings.TrimSpace(gjson.GetBytes(responseBody, path).String()), "personal-team-blocked:spending-limit") {
			return true
		}
	}
	message := strings.ToLower(strings.TrimSpace(firstNonEmpty(
		gjson.GetBytes(responseBody, "error.message").String(),
		gjson.GetBytes(responseBody, "message").String(),
		gjson.GetBytes(responseBody, "error").String(),
	)))
	if message == "" && !gjson.ValidBytes(responseBody) {
		message = strings.ToLower(string(responseBody))
	}
	return strings.Contains(message, "spending limit") ||
		strings.Contains(message, "out of credits") || strings.Contains(message, "credits exhausted")
}

// Clear the legacy marker after a successful refresh. UpdateExtra merges the
// three marker keys while preserving quota and model-rate-limit metadata.
func clearGrokNeedsReauthExtra(ctx context.Context, repo AccountRepository, accountID int64) {
	if repo == nil || accountID <= 0 {
		return
	}
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	if err := repo.UpdateExtra(stateCtx, accountID, map[string]any{
		grokNeedsReauthExtraKey:       false,
		grokNeedsReauthReasonExtraKey: "",
		grokNeedsReauthAtExtraKey:     "",
	}); err != nil {
		slog.Warn("grok_needs_reauth_clear_failed", "account_id", accountID, "error", err)
	}
}

func accountGrokReauthMarked(account *Account) bool {
	if account == nil {
		return false
	}
	switch marker := account.Extra[grokNeedsReauthExtraKey].(type) {
	case bool:
		return marker
	case string:
		return strings.EqualFold(marker, "true") || marker == "1"
	default:
		return false
	}
}

func accountGrokNeedsReauth(account *Account) bool {
	if account == nil {
		return false
	}
	if account.Status == StatusError {
		msg := strings.ToLower(account.ErrorMessage)
		if strings.Contains(msg, "spending limit") || strings.Contains(msg, "reauthorize") {
			return true
		}
	}
	return accountGrokReauthMarked(account)
}
