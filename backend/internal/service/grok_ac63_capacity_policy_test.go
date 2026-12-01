//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// V06-AC63 (capacity 429): xAI capacity pressure is model/upstream pressure,
// not account quota exhaustion. It must cool for a short bounded interval and
// must never install an account-wide rate limit (RateLimitedAt / SetRateLimited).
func TestAC63GrokCapacity429DoesNotInstallAccountRateLimit(t *testing.T) {
	repo := &grokQuotaAccountRepo{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{ID: 6301, Platform: PlatformGrok, Type: AccountTypeOAuth}
	body := []byte(`{"error":{"code":"model_capacity","message":"The model is at capacity right now"}}`)
	before := time.Now()

	svc.handleGrokAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, nil, body)

	// No account-wide rate limit / durable quota cooldown.
	require.Zero(t, repo.rateLimitedCalls, "capacity 429 must not persist an account rate limit")
	require.Nil(t, account.RateLimitedAt)

	// A bounded cooldown is still applied so a tight failover loop cannot hammer
	// the same overloaded upstream. AC63 pins it at one minute.
	require.Equal(t, 1, repo.tempUnschedCalls, "capacity 429 should apply one bounded cooldown")
	require.GreaterOrEqual(t, repo.lastTempUnschedUntil, before.Add(30*time.Second))
	require.LessOrEqual(t, repo.lastTempUnschedUntil, before.Add(75*time.Second))

	// Capacity is still a failover signal for the request.
	require.True(t, svc.shouldFailoverGrokUpstreamError(context.Background(), http.StatusTooManyRequests, body))
}

// A plain 429 without capacity wording keeps the existing account quota
// semantics: it is reconciled through the quota snapshot path.
func TestAC63GrokQuota429StillUsesAccountRateLimit(t *testing.T) {
	repo := &grokQuotaAccountRepo{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{ID: 6302, Platform: PlatformGrok, Type: AccountTypeOAuth}
	body := []byte(`{"error":{"code":"rate_limit_exceeded","message":"Rate limit reached"}}`)

	svc.handleGrokAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, nil, body)

	require.Equal(t, 1, repo.rateLimitedCalls, "a non-capacity 429 still installs the quota rate limit")
	require.Zero(t, repo.tempUnschedCalls)
}

// Free-usage / billing wording must never be reclassified as capacity even if
// the response happens to mention capacity.
func TestAC63GrokQuotaWordingIsNotCapacity(t *testing.T) {
	for _, body := range []string{
		`{"error":{"code":"free_usage_exhausted","message":"You have exhausted your free usage; model capacity is limited"}}`,
		`{"error":{"message":"billing quota exceeded; capacity unavailable"}}`,
		`{"error":{"message":"entitlement required; no capacity on plan"}}`,
	} {
		t.Run(body, func(t *testing.T) {
			require.False(t, isGrokModelCapacityRejection(http.StatusTooManyRequests, []byte(body)))
		})
	}
}

// Pool-mode Grok accounts never take a default account cooldown from upstream
// errors (V06-AC85). Capacity is no exception.
func TestAC63GrokCapacity429PoolModeLeavesAccountSchedulable(t *testing.T) {
	repo := &grokQuotaAccountRepo{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{
		ID:          6303,
		Platform:    PlatformGrok,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"pool_mode": true},
	}
	body := []byte(`{"error":{"code":"model_capacity","message":"model at capacity"}}`)

	svc.handleGrokAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, nil, body)

	require.Zero(t, repo.tempUnschedCalls)
	require.Zero(t, repo.rateLimitedCalls)
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
}

// V06-AC63 (403): an entitlement 403 switches accounts.
func TestAC63GrokEntitlement403FailsOver(t *testing.T) {
	body := []byte(`{"error":{"message":"subscription required"}}`)
	require.False(t, isGrokContentPolicyRejection(http.StatusForbidden, body))
	require.True(t, (&OpenAIGatewayService{}).shouldFailoverGrokUpstreamError(context.Background(), http.StatusForbidden, body))
}

// V06-AC63 (403): a structured suspension marker wins over content-policy
// wording in the same body, so the account is cooled/switched instead of the
// request being returned as a content rejection.
func TestAC63GrokStructuredSuspensionBeatsContentPolicyWording(t *testing.T) {
	body := []byte(`{"error":{"code":"account_suspended","reason":"policy_violation","message":"account suspended due to content policy violation"}}`)

	require.False(t, isGrokContentPolicyRejection(http.StatusForbidden, body), "suspension is an account state, not request policy")
	require.True(t, (&OpenAIGatewayService{}).shouldFailoverGrokUpstreamError(context.Background(), http.StatusForbidden, body))

	repo := &grokQuotaAccountRepo{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{ID: 6304, Platform: PlatformGrok, Type: AccountTypeOAuth}
	before := time.Now()

	svc.handleGrokAccountUpstreamError(context.Background(), account, http.StatusForbidden, nil, body)

	require.Equal(t, 1, repo.tempUnschedCalls)
	require.Equal(t, "grok access or entitlement denied", repo.lastTempUnschedReason)
	require.Greater(t, repo.lastTempUnschedUntil, before.Add(29*time.Minute))
}

// V06-AC63 (403): a request-scoped content policy 403 stays on the account and
// writes no account state. This complements the existing classifier/SSE cases
// with the direct handler entry point.
func TestAC63GrokContentPolicy403WritesNoAccountState(t *testing.T) {
	repo := &grokQuotaAccountRepo{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{ID: 6305, Platform: PlatformGrok, Type: AccountTypeOAuth}
	body := []byte(`{"error":{"code":"content_policy_violation","message":"request blocked by content policy"}}`)

	require.False(t, svc.shouldFailoverGrokUpstreamError(context.Background(), http.StatusForbidden, body))
	svc.handleGrokAccountUpstreamError(context.Background(), account, http.StatusForbidden, nil, body)

	require.Zero(t, repo.tempUnschedCalls)
	require.Zero(t, repo.rateLimitedCalls)
	require.Zero(t, repo.updateCalls)
}
