//go:build unit

package service

// AC79 (V06 T33) follow-up: refresh *persistence*.
//
// The rotation tests pin BuildUsageInfo's live read of the access token. They
// do not prove that a refresh writes the rotated tier back into the account's
// stored credentials — the value the admin list badge reads. These tests drive
// the real GrokOAuthService.RefreshAccountToken (fake in-process OAuth client,
// no network) through every real persistence path:
//
//   - admin direct route: GrokOAuthService -> BuildAccountCredentials -> Merge
//   - background prewarm: GrokTokenRefresher.Refresh
//   - batch/account refresh: handler/admin (see grok_refresh_persistence_test)
//
// and then assert that BuildUsageInfo and the stored tier agree afterwards.

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

type ac79RefreshOAuthClient struct {
	resp  *xai.TokenResponse
	calls int
}

func (c *ac79RefreshOAuthClient) ExchangeCode(context.Context, string, string, string, string, string) (*xai.TokenResponse, error) {
	return nil, nil
}

func (c *ac79RefreshOAuthClient) RefreshToken(context.Context, string, string, string) (*xai.TokenResponse, error) {
	c.calls++
	return c.resp, nil
}

func (c *ac79RefreshOAuthClient) ConvertSSOToBuild(context.Context, string, string) (*xai.TokenResponse, error) {
	return nil, nil
}

func ac79RefreshAccount(accessToken, storedTier string) *Account {
	return &Account{
		ID:       991,
		Platform: PlatformGrok,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":       accessToken,
			"refresh_token":      "fixture-refresh",
			"subscription_tier":  storedTier,
			"entitlement_status": "active",
		},
	}
}

// persistedGrokAccount mirrors what handler/admin and GrokTokenRefresher write:
// BuildAccountCredentials(tokenInfo) merged over the previous credentials.
func persistedGrokAccount(t *testing.T, svc *GrokOAuthService, account *Account, info *GrokTokenInfo) *Account {
	t.Helper()
	persisted := MergeCredentials(account.Credentials, svc.BuildAccountCredentials(info))
	updated := *account
	updated.Credentials = persisted
	return &updated
}

// A downgrade (Heavy -> free) must persist the new tier, not copy the old one
// back into storage while usage shows free.
func TestGrokRefreshPersistDowngradeWritesRotatedTier(t *testing.T) {
	t.Parallel()

	client := &ac79RefreshOAuthClient{resp: &xai.TokenResponse{
		AccessToken:  makeGrokOAuthJWT(map[string]any{"tier": float64(0), "sub": "user-991"}),
		RefreshToken: "rotated-refresh",
		ExpiresIn:    3600,
	}}
	svc := NewGrokOAuthService(nil, client)
	account := ac79RefreshAccount(makeGrokOAuthJWT(map[string]any{"tier": float64(5)}), "supergrok_heavy")

	info, err := svc.RefreshAccountToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, 1, client.calls)
	require.Equal(t, "free", info.SubscriptionTier,
		"refresh must read the rotated access token, not echo the stored tier")

	updated := persistedGrokAccount(t, svc, account, info)
	require.Equal(t, "free", updated.Credentials["subscription_tier"],
		"the persisted credential is what the admin list badge reads")
	require.Equal(t, "free", NewGrokQuotaFetcher().BuildUsageInfo(updated).SubscriptionTier,
		"usage and stored badge evidence must agree after one refresh")
	require.True(t, isKnownGrokFreeAccount(updated),
		"the free cache route follows the persisted entitlement")
	require.True(t, isExplicitGrokFreeOAuthAccount(updated))
}

// An upgrade (free -> Heavy) must persist too; copying the stored value would
// keep the badge on Free forever.
func TestGrokRefreshPersistUpgradeWritesRotatedTier(t *testing.T) {
	t.Parallel()

	client := &ac79RefreshOAuthClient{resp: &xai.TokenResponse{
		AccessToken:  makeGrokOAuthJWT(map[string]any{"tier": float64(5)}),
		RefreshToken: "rotated-refresh",
		ExpiresIn:    3600,
	}}
	svc := NewGrokOAuthService(nil, client)
	account := ac79RefreshAccount(makeGrokOAuthJWT(map[string]any{"tier": float64(0)}), "free")

	info, err := svc.RefreshAccountToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "supergrok_heavy", info.SubscriptionTier)

	updated := persistedGrokAccount(t, svc, account, info)
	require.Equal(t, "supergrok_heavy", updated.Credentials["subscription_tier"])
	require.Equal(t, "supergrok_heavy", NewGrokQuotaFetcher().BuildUsageInfo(updated).SubscriptionTier)
	require.False(t, isKnownGrokFreeAccount(updated))
	require.False(t, isExplicitGrokFreeOAuthAccount(updated))
}

// A rotated access token without a tier claim leaves storage untouched: the
// stored entitlement is kept and the previous token's claim is not resurrected.
func TestGrokRefreshPersistWithoutClaimKeepsStoredTier(t *testing.T) {
	t.Parallel()

	client := &ac79RefreshOAuthClient{resp: &xai.TokenResponse{
		AccessToken:  makeGrokOAuthJWT(map[string]any{"sub": "user-991"}),
		RefreshToken: "rotated-refresh",
		ExpiresIn:    3600,
	}}
	svc := NewGrokOAuthService(nil, client)
	account := ac79RefreshAccount(makeGrokOAuthJWT(map[string]any{"tier": float64(3)}), "supergrok")

	info, err := svc.RefreshAccountToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "supergrok", info.SubscriptionTier)

	updated := persistedGrokAccount(t, svc, account, info)
	require.Equal(t, "supergrok", updated.Credentials["subscription_tier"])
	require.Equal(t, "supergrok", NewGrokQuotaFetcher().BuildUsageInfo(updated).SubscriptionTier)
}

// The ID token is never authoritative, including across a real refresh where
// the access token lost its claim but the ID token advertises Heavy.
func TestGrokRefreshPersistIgnoresIDTokenTier(t *testing.T) {
	t.Parallel()

	client := &ac79RefreshOAuthClient{resp: &xai.TokenResponse{
		AccessToken:  makeGrokOAuthJWT(map[string]any{"sub": "user-991"}),
		IDToken:      makeGrokOAuthJWT(map[string]any{"tier": float64(5)}),
		RefreshToken: "rotated-refresh",
		ExpiresIn:    3600,
	}}
	svc := NewGrokOAuthService(nil, client)
	account := ac79RefreshAccount(makeGrokOAuthJWT(map[string]any{"tier": float64(0)}), "free")

	info, err := svc.RefreshAccountToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "free", info.SubscriptionTier)

	updated := persistedGrokAccount(t, svc, account, info)
	require.Equal(t, "free", updated.Credentials["subscription_tier"])
	require.Equal(t, "free", NewGrokQuotaFetcher().BuildUsageInfo(updated).SubscriptionTier)
}

// The background prewarm refresher is a second real write path; it must carry
// the rotated tier into the credentials it hands back to the refresher.
func TestGrokTokenRefresherReturnsRotatedTierInCredentials(t *testing.T) {
	t.Parallel()

	client := &ac79RefreshOAuthClient{resp: &xai.TokenResponse{
		AccessToken:  makeGrokOAuthJWT(map[string]any{"tier": float64(6)}),
		RefreshToken: "rotated-refresh",
		ExpiresIn:    3600,
	}}
	svc := NewGrokOAuthService(nil, client)
	account := ac79RefreshAccount(makeGrokOAuthJWT(map[string]any{"tier": float64(5)}), "supergrok_heavy")

	credentials, err := NewGrokTokenRefresher(svc).Refresh(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "supergrok_lite", credentials["subscription_tier"])
	require.NotEqual(t, "supergrok_heavy", credentials["subscription_tier"])

	updated := *account
	updated.Credentials = credentials
	require.Equal(t, "supergrok_lite", NewGrokQuotaFetcher().BuildUsageInfo(&updated).SubscriptionTier)
}

// ExchangeCode / SSO import build a brand-new account's credentials straight
// from the token response; the access-token claim is the only tier evidence.
func TestGrokTokenInfoFromResponseDerivesTierFromAccessTokenOnly(t *testing.T) {
	t.Parallel()

	svc := NewGrokOAuthService(nil, &ac79RefreshOAuthClient{})
	info := svc.tokenInfoFromResponse(&xai.TokenResponse{
		AccessToken: makeGrokOAuthJWT(map[string]any{"tier": float64(1)}),
		IDToken:     makeGrokOAuthJWT(map[string]any{"tier": float64(5)}),
		ExpiresIn:   3600,
	}, "", nil)
	require.Equal(t, "supergrok", info.SubscriptionTier)

	claimless := svc.tokenInfoFromResponse(&xai.TokenResponse{
		AccessToken: makeGrokOAuthJWT(map[string]any{"sub": "user-1"}),
		IDToken:     makeGrokOAuthJWT(map[string]any{"tier": float64(5)}),
		ExpiresIn:   3600,
	}, "", nil)
	require.Empty(t, claimless.SubscriptionTier,
		"an opaque access token leaves the field for the caller's stored fallback")
}
