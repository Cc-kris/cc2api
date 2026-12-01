//go:build unit

package service

// AC79 (V06 T33) follow-up: token rotation.
//
// The ledger records AC79 as 局部 with two open gaps: "缓存过期" (cache expiry)
// and "页面证据" (page evidence). These tests close the cache/derivation side:
// the tier shown for an account must follow the *current* access token, with
// no memoized value surviving a rotation, while a rotated token that carries
// no tier claim must preserve the stored entitlement instead of resurrecting
// the previous claim. Gate and cache-route decisions stay on stored evidence
// and never widen from an unverified JWT claim (tech-design.md:184).
//
// Synthetic fixtures only: no network, no provider, no DB.

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func grokRotationUsage(account *Account) string {
	return NewGrokQuotaFetcher().BuildUsageInfo(account).SubscriptionTier
}

// Rotating the access token in place (the same *Account the process and the
// 5-minute UI cache hold) must re-derive the tier on the next read. A free ->
// paid -> free rotation proves there is no sticky first-seen value.
func TestGrokTierRotationRederivesFromCurrentAccessToken(t *testing.T) {
	t.Parallel()

	account := grokTierAccount(
		makeGrokOAuthJWT(map[string]any{"tier": float64(0)}),
		map[string]any{"subscription_tier": "free"},
		nil,
	)
	require.Equal(t, "free", grokRotationUsage(account))

	account.Credentials["access_token"] = makeGrokOAuthJWT(map[string]any{"tier": float64(3)})
	require.Equal(t, "x_premium", grokRotationUsage(account),
		"a paid rotation must not be masked by the free value read before it")

	account.Credentials["access_token"] = makeGrokOAuthJWT(map[string]any{"tier": float64(5)})
	require.Equal(t, "supergrok_heavy", grokRotationUsage(account))

	account.Credentials["access_token"] = makeGrokOAuthJWT(map[string]any{"tier": float64(0)})
	require.Equal(t, "free", grokRotationUsage(account),
		"a downgrade rotation must not keep the previous paid tier")
}

// After rotating to a token with no `tier` claim, the stored credential is the
// only remaining evidence. It must preserve the stored value, not the tier
// derived from the token that was just replaced.
func TestGrokTierRotationWithoutClaimPreservesStoredNotPriorClaim(t *testing.T) {
	t.Parallel()

	account := grokTierAccount(
		makeGrokOAuthJWT(map[string]any{"tier": float64(3)}),
		map[string]any{"subscription_tier": "supergrok"},
		nil,
	)
	require.Equal(t, "x_premium", grokRotationUsage(account))

	account.Credentials["access_token"] = makeGrokOAuthJWT(map[string]any{"sub": "user-1"})
	require.Equal(t, "supergrok", grokRotationUsage(account),
		"a claim-less rotation falls back to storage, never to the prior claim's x_premium")
}

// Rotation also replaces the ID token; the ID token stays non-authoritative
// before and after, including when it alone carries a numeric tier.
func TestGrokTierRotationKeepsIDTokenNonAuthoritative(t *testing.T) {
	t.Parallel()

	account := grokTierAccount(
		makeGrokOAuthJWT(map[string]any{"tier": float64(0)}),
		map[string]any{
			"subscription_tier": "free",
			"id_token":          makeGrokOAuthJWT(map[string]any{"tier": float64(5)}),
		},
		nil,
	)
	require.Equal(t, "free", grokRotationUsage(account))

	// Rotate both tokens: the access token loses its claim while the new ID
	// token advertises Heavy. Stored entitlement wins.
	account.Credentials["access_token"] = makeGrokOAuthJWT(map[string]any{"sub": "user-1"})
	account.Credentials["id_token"] = makeGrokOAuthJWT(map[string]any{"tier": float64(5)})
	require.Equal(t, "free", grokRotationUsage(account),
		"the rotated ID token must not become authoritative when the access token has no claim")
}

// The soft gate and the free cache route read stored evidence, not the JWT, so
// a rotation that carries only a claim cannot flip either decision. Once the
// stored entitlement itself changes (what a rotation writes), both follow.
func TestGrokTierRotationGateAndCacheRouteStayOnStoredEvidence(t *testing.T) {
	t.Parallel()

	account := grokTierAccount(
		makeGrokOAuthJWT(map[string]any{"tier": float64(0)}),
		map[string]any{"subscription_tier": "free"},
		nil,
	)
	require.True(t, isExplicitGrokFreeOAuthAccount(account))
	require.True(t, isKnownGrokFreeAccount(account))

	// Claim now says paid, storage still says free: the gate is unchanged
	// because it deliberately ignores unverified claims.
	account.Credentials["access_token"] = makeGrokOAuthJWT(map[string]any{"tier": float64(3)})
	require.True(t, isExplicitGrokFreeOAuthAccount(account))
	require.True(t, isKnownGrokFreeAccount(account),
		"the cache route must not recompute from the rotated JWT alone")

	// Claim says free, storage says paid: no gate and no free cache identity.
	account.Credentials["access_token"] = makeGrokOAuthJWT(map[string]any{"tier": float64(0)})
	account.Credentials["subscription_tier"] = "supergrok"
	require.False(t, isExplicitGrokFreeOAuthAccount(account))
	require.False(t, isKnownGrokFreeAccount(account),
		"an unverified free claim must not widen the free cache route")

	// Storage follows the entitlement (as a rotation that rewrites the tier
	// would): both decisions flip back together.
	account.Credentials["subscription_tier"] = "free"
	require.True(t, isExplicitGrokFreeOAuthAccount(account))
	require.True(t, isKnownGrokFreeAccount(account))
}
