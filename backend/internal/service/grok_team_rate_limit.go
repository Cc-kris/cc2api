package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"
)

// In-memory team+model rate-limit overlay for Grok OAuth. When xAI rate-limits
// one account in a team for a model, sibling accounts sharing team_id skip the
// same model until the cooldown expires (parity with the upstream sub2api
// grok_team_rate_limit.go, mirroring grok2api teamModelRateLimit). V06-AC13.
//
// Process-local only: multi-instance deployments each learn the block from
// their own 429s. Prefer short TTLs so drift self-heals.
type grokTeamModelRateLimit struct {
	Until time.Time
}

type grokTeamModelRateLimitStore struct {
	mu    sync.Mutex
	items map[string]grokTeamModelRateLimit
}

var globalGrokTeamModelRateLimits = &grokTeamModelRateLimitStore{
	items: make(map[string]grokTeamModelRateLimit),
}

const (
	grokTeamRateLimitDefaultTTL = 10 * time.Minute
	grokTeamRateLimitMaxTTL     = time.Hour
	grokTeamRateLimitMinTTL     = 30 * time.Second
)

// grokTeamRateLimitModelContextKey carries the upstream (mapped) model from the
// dispatch site to the Grok error sink, which has no model argument. Local
// signature adaptation: upstream threads it the same way.
type grokTeamRateLimitModelContextKey struct{}

func withGrokTeamRateLimitModel(ctx context.Context, model string) context.Context {
	model = strings.TrimSpace(model)
	if model == "" || ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, grokTeamRateLimitModelContextKey{}, model)
}

func grokTeamRateLimitModelFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	model, _ := ctx.Value(grokTeamRateLimitModelContextKey{}).(string)
	return strings.TrimSpace(model)
}

// grokTeamFingerprint hashes the team id so the process never keeps the raw
// credential value in memory longer than the account snapshot already does.
func grokTeamFingerprint(teamID string) string {
	teamID = strings.TrimSpace(teamID)
	if teamID == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.ToLower(teamID)))
	return hex.EncodeToString(sum[:8])
}

func grokTeamModelRateLimitKey(teamFingerprint, model string) string {
	return teamFingerprint + "|" + strings.ToLower(strings.TrimSpace(model))
}

func accountGrokTeamID(account *Account) string {
	if account == nil {
		return ""
	}
	return strings.TrimSpace(account.GetCredential("team_id"))
}

// grokTeamRateLimitModel resolves the model a Grok error response cools. The
// dispatch context wins because it is the exact upstream model that was used.
// A model-scoped Free-usage response can provide the model when the request
// has no explicit model, such as a video task lookup.
func grokTeamRateLimitModel(ctx context.Context, statusCode int, responseBody []byte) string {
	if model := grokTeamRateLimitModelFromContext(ctx); model != "" {
		return model
	}
	return grokModelFreeQuotaScope(statusCode, responseBody)
}

// shouldMarkGrokTeamModelRateLimit reports whether a Grok upstream rejection is
// evidence of a team+model quota that sibling accounts must avoid:
//   - any model-scoped Free-usage rejection (429 or 402) names a model whose
//     free window is exhausted for the whole team;
//   - a plain 429 consumes the team's shared rate window for that model.
//
// Capacity pressure is excluded (it describes upstream load, not team quota,
// V06-AC63), and so are account-level entitlement, billing and content errors.
func shouldMarkGrokTeamModelRateLimit(statusCode int, responseBody []byte) bool {
	if grokModelFreeQuotaScope(statusCode, responseBody) != "" {
		return true
	}
	if statusCode != http.StatusTooManyRequests {
		return false
	}
	return !isGrokModelCapacityRejection(statusCode, responseBody) && !isGrokSpendingLimitError(responseBody)
}

// markGrokTeamModelRateLimit records a cooldown for an already-resolved upstream
// model. Only selection maps the requested model through the candidate account.
func markGrokTeamModelRateLimit(account *Account, upstreamModel string, until time.Time) {
	if account == nil || !account.IsGrokOAuth() {
		return
	}
	fp := grokTeamFingerprint(accountGrokTeamID(account))
	upstreamModel = strings.TrimSpace(upstreamModel)
	if fp == "" || upstreamModel == "" || until.IsZero() {
		return
	}
	now := time.Now()
	if !until.After(now) {
		until = now.Add(grokTeamRateLimitDefaultTTL)
	}
	maxUntil := now.Add(grokTeamRateLimitMaxTTL)
	if until.After(maxUntil) {
		until = maxUntil
	}
	key := grokTeamModelRateLimitKey(fp, upstreamModel)
	globalGrokTeamModelRateLimits.mu.Lock()
	defer globalGrokTeamModelRateLimits.mu.Unlock()
	if cur, ok := globalGrokTeamModelRateLimits.items[key]; ok && cur.Until.After(until) {
		return
	}
	globalGrokTeamModelRateLimits.items[key] = grokTeamModelRateLimit{Until: until}
	// Opportunistic prune of expired entries.
	for k, v := range globalGrokTeamModelRateLimits.items {
		if !v.Until.After(now) {
			delete(globalGrokTeamModelRateLimits.items, k)
		}
	}
}

// isGrokTeamModelRateLimited reports whether the account's team is currently
// blocked for the requested model.
func isGrokTeamModelRateLimited(account *Account, model string, now time.Time) bool {
	if account == nil || !account.IsGrokOAuth() {
		return false
	}
	fp := grokTeamFingerprint(accountGrokTeamID(account))
	model = canonicalOpenAIAccountSchedulingModel(account, model)
	if fp == "" || model == "" {
		return false
	}
	key := grokTeamModelRateLimitKey(fp, model)
	globalGrokTeamModelRateLimits.mu.Lock()
	defer globalGrokTeamModelRateLimits.mu.Unlock()
	cur, ok := globalGrokTeamModelRateLimits.items[key]
	if !ok {
		return false
	}
	if !cur.Until.After(now) {
		delete(globalGrokTeamModelRateLimits.items, key)
		return false
	}
	return true
}

// filterGrokTeamModelRateLimitedAccounts drops candidates whose team is under a
// model-scoped rate-limit cool. Accounts without team_id, and non-OAuth (pool)
// accounts, pass through. Returns nil when every candidate is filtered so the
// caller reports no capacity instead of an empty-but-present set.
func filterGrokTeamModelRateLimitedAccounts(accounts []Account, model string, now time.Time) []Account {
	if len(accounts) == 0 || strings.TrimSpace(model) == "" {
		return accounts
	}
	out := accounts[:0]
	for i := range accounts {
		if isGrokTeamModelRateLimited(&accounts[i], model, now) {
			continue
		}
		out = append(out, accounts[i])
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// resolveGrokTeamRateLimitUntil derives a team cool window from an observed
// account rate-limit reset, with sane clamps: an authoritative reset more than
// the minimum away is honored up to one hour; anything shorter or unknown falls
// back to the default TTL.
func resolveGrokTeamRateLimitUntil(resetAt, now time.Time) time.Time {
	if resetAt.After(now.Add(grokTeamRateLimitMinTTL)) {
		maxUntil := now.Add(grokTeamRateLimitMaxTTL)
		if resetAt.After(maxUntil) {
			return maxUntil
		}
		return resetAt
	}
	return now.Add(grokTeamRateLimitDefaultTTL)
}
