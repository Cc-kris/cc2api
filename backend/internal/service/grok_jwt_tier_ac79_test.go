//go:build unit

package service

// AC79 (V06 T33): "仅 access claim 权威，缺 claim 保留，snake_case 规范化；
// ID token 无效；软门禁仍只显式 free（bb9e7428）"
//
// These tests pin the tier-resolution protocol at the service boundary using
// in-process synthetic fixtures only: no network, no provider calls, no DB.

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

func grokTierAccount(accessToken string, credentials, extra map[string]any) *Account {
	creds := map[string]any{"access_token": accessToken}
	for k, v := range credentials {
		creds[k] = v
	}
	return &Account{
		ID:          42,
		Platform:    PlatformGrok,
		Type:        AccountTypeOAuth,
		Credentials: creds,
		Extra:       extra,
	}
}

// Access-token `tier` claim outranks both the stored credential tier and any
// billing-derived plan, and it does so without signature verification.
func TestGrokTierAccessClaimIsAuthoritativeOverStoredTierAndBilling(t *testing.T) {
	t.Parallel()

	account := grokTierAccount(
		makeGrokOAuthJWT(map[string]any{"tier": float64(3)}),
		map[string]any{"subscription_tier": "supergrok", "entitlement_status": "active"},
		map[string]any{
			grokBillingExtraKey: &xai.BillingSummary{
				Plan:       "supergrok_heavy",
				PeriodType: "weekly",
				StatusCode: http.StatusOK,
				UpdatedAt:  "2030-01-01T00:00:00Z",
			},
		},
	)

	usage := NewGrokQuotaFetcher().BuildUsageInfo(account)

	require.Equal(t, "x_premium", usage.SubscriptionTier)
	require.Equal(t, "x_premium", usage.SubscriptionTierRaw)
}

// Without an access-token claim the same credential entitlement is still
// surfaced, so the early return above only skips the tier backfill.
func TestGrokTierCredentialFallbackFillsEntitlement(t *testing.T) {
	t.Parallel()

	account := grokTierAccount(
		"",
		map[string]any{"subscription_tier": "supergrok", "entitlement_status": "active"},
		nil,
	)
	delete(account.Credentials, "access_token")

	usage := NewGrokQuotaFetcher().BuildUsageInfo(account)

	require.Equal(t, "supergrok", usage.SubscriptionTier)
	require.Equal(t, "active", usage.GrokEntitlementStatus)
}

// The claim is trusted even when the token is structurally a bare
// header.payload.signature triple with no verifiable signature.
func TestGrokTierAccessClaimNeedsNoSignature(t *testing.T) {
	t.Parallel()

	account := grokTierAccount(
		makeGrokOAuthJWT(map[string]any{"tier": "x_premium_plus"}),
		map[string]any{"subscription_tier": "free"},
		nil,
	)

	usage := NewGrokQuotaFetcher().BuildUsageInfo(account)

	require.Equal(t, "x_premium_plus", usage.SubscriptionTier)
}

// Missing claim: the stored credential tier is preserved as stored — trimmed,
// but neither case-folded nor normalized onto the snake_case vocabulary.
func TestGrokTierMissingClaimPreservesStoredTierRaw(t *testing.T) {
	t.Parallel()

	account := grokTierAccount(
		makeGrokOAuthJWT(map[string]any{"sub": "user-1"}),
		map[string]any{"subscription_tier": " Grok_Free "},
		nil,
	)

	usage := NewGrokQuotaFetcher().BuildUsageInfo(account)

	require.Equal(t, "Grok_Free", usage.SubscriptionTier)
	require.Equal(t, "Grok_Free", usage.SubscriptionTierRaw)
}

// Missing claim: a billing plan that was already resolved is preserved as-is.
func TestGrokTierMissingClaimPreservesBillingPlan(t *testing.T) {
	t.Parallel()

	account := grokTierAccount(
		makeGrokOAuthJWT(map[string]any{"tier": nil}),
		map[string]any{"subscription_tier": "supergrok_lite"},
		map[string]any{
			grokBillingExtraKey: &xai.BillingSummary{
				Plan:       "supergrok_heavy",
				PeriodType: "weekly",
				StatusCode: http.StatusOK,
				UpdatedAt:  "2030-01-01T00:00:00Z",
			},
		},
	)

	usage := NewGrokQuotaFetcher().BuildUsageInfo(account)

	require.Equal(t, "supergrok_heavy", usage.SubscriptionTier)
	require.Equal(t, "supergrok_heavy", usage.SubscriptionTierRaw)
}

// A tier claim that exists only on the ID token must never be consulted.
func TestGrokTierIDTokenClaimIsIgnored(t *testing.T) {
	t.Parallel()

	account := grokTierAccount(
		"", // no access token at all
		map[string]any{
			"id_token":          makeGrokOAuthJWT(map[string]any{"tier": float64(4)}),
			"subscription_tier": "grok_free",
		},
		nil,
	)
	delete(account.Credentials, "access_token")

	usage := NewGrokQuotaFetcher().BuildUsageInfo(account)

	require.Equal(t, "grok_free", usage.SubscriptionTier)
	require.Equal(t, "grok_free", usage.SubscriptionTierRaw)
}

// ID token is ignored even when an access token is present but carries no claim.
func TestGrokTierIDTokenIgnoredWhenAccessTokenHasNoClaim(t *testing.T) {
	t.Parallel()

	account := grokTierAccount(
		makeGrokOAuthJWT(map[string]any{"sub": "user-2"}),
		map[string]any{
			"id_token":          makeGrokOAuthJWT(map[string]any{"tier": float64(5)}),
			"subscription_tier": "x_basic",
		},
		nil,
	)

	usage := NewGrokQuotaFetcher().BuildUsageInfo(account)

	require.Equal(t, "x_basic", usage.SubscriptionTier)
}

func TestGrokTierNumericClaimMapping(t *testing.T) {
	t.Parallel()

	cases := []struct {
		tier uint64
		want string
	}{
		{0, "free"},
		{1, "supergrok"},
		{2, "x_basic"},
		{3, "x_premium"},
		{4, "x_premium_plus"},
		{5, "supergrok_heavy"},
		{6, "supergrok_lite"},
		{7, "supergrok_plus"},
	}
	for _, tc := range cases {
		require.Equal(t,
			tc.want,
			xai.SubscriptionTierFromJWT(makeGrokOAuthJWT(map[string]any{"tier": float64(tc.tier)})),
			"tier %d", tc.tier,
		)
	}

	// Unknown numeric values degrade to their decimal string rather than a guess.
	require.Equal(t, "9", xai.SubscriptionTierFromJWT(makeGrokOAuthJWT(map[string]any{"tier": float64(9)})))

	// Negative and non-numeric-smelling claims yield no tier.
	require.Equal(t, "", xai.SubscriptionTierFromJWT(makeGrokOAuthJWT(map[string]any{"tier": float64(-1)})))
	require.Equal(t, "", xai.SubscriptionTierFromJWT(makeGrokOAuthJWT(map[string]any{"tier": map[string]any{"x": 1}})))
}

func TestGrokTierStringClaimNormalizesToSnakeCase(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"SuperGrok":        "supergrok",
		" supergrok lite ": "supergrok_lite",
		"X Premium+":       "x_premium_plus",
		"X-Premium":        "x_premium",
		"Grok Basic":       "free",
		"FREE_TIER":        "free",
		"SuperGrok Heavy":  "supergrok_heavy",
		"5":                "supergrok_heavy",
		"7":                "supergrok_plus",
		"  ":               "",
	}
	for raw, want := range cases {
		require.Equal(t, want, xai.SubscriptionTierFromJWT(makeGrokOAuthJWT(map[string]any{"tier": raw})), "tier %q", raw)
	}
}

// The soft quota gate only ever applies to accounts that declare `free`
// explicitly as a Grok OAuth account; everything else fails open.
func TestGrokExplicitFreeSoftGateScope(t *testing.T) {
	t.Parallel()

	free := func(creds, extra map[string]any) *Account {
		return &Account{
			ID:          9,
			Platform:    PlatformGrok,
			Type:        AccountTypeOAuth,
			Credentials: creds,
			Extra:       extra,
		}
	}

	require.False(t, isExplicitGrokFreeOAuthAccount(nil))
	require.True(t, isExplicitGrokFreeOAuthAccount(free(map[string]any{"subscription_tier": "FREE"}, nil)))
	require.True(t, isExplicitGrokFreeOAuthAccount(free(map[string]any{"subscription_tier": " free "}, nil)))
	require.True(t, isExplicitGrokFreeOAuthAccount(free(map[string]any{"plan_type": "Free"}, nil)))
	require.True(t, isExplicitGrokFreeOAuthAccount(free(nil, map[string]any{"subscription_tier": "free"})))
	require.True(t, isExplicitGrokFreeOAuthAccount(free(nil, map[string]any{"plan_type": "FREE"})))

	// Fails closed on anything that is not an explicit `free` literal.
	require.False(t, isExplicitGrokFreeOAuthAccount(free(map[string]any{"subscription_tier": "free_tier"}, nil)))
	require.False(t, isExplicitGrokFreeOAuthAccount(free(map[string]any{"subscription_tier": "grok_free"}, nil)))
	require.False(t, isExplicitGrokFreeOAuthAccount(free(map[string]any{"subscription_tier": "supergrok"}, nil)))
	require.False(t, isExplicitGrokFreeOAuthAccount(free(nil, nil)))

	// Non-OAuth, foreign-platform and unsaved accounts are out of scope.
	apiKey := free(map[string]any{"subscription_tier": "free"}, nil)
	apiKey.Type = AccountTypeAPIKey
	require.False(t, isExplicitGrokFreeOAuthAccount(apiKey))

	foreign := free(map[string]any{"subscription_tier": "free"}, nil)
	foreign.Platform = PlatformOpenAI
	require.False(t, isExplicitGrokFreeOAuthAccount(foreign))

	unsaved := free(map[string]any{"subscription_tier": "free"}, nil)
	unsaved.ID = 0
	require.False(t, isExplicitGrokFreeOAuthAccount(unsaved))
}
