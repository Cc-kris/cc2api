//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

// TestGrokOAuthRefreshWithoutReauthMarkerPerformsNoCleanupWrites pins the AC40
// clause "no marker → zero cleanup writes": a successful Grok OAuth refresh
// persists credentials once (the CAS update) and performs no extra marker
// cleanup (no UpdateExtra, no ClearError, no ClearTempUnschedulable).
func TestGrokOAuthRefreshWithoutReauthMarkerPerformsNoCleanupWrites(t *testing.T) {
	account := &Account{
		ID:          741,
		Platform:    PlatformGrok,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"access_token":  "expired-access",
			"refresh_token": "fixture-refresh",
			"expires_at":    time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
			"base_url":      xai.DefaultCLIBaseURL,
		},
		Extra: map[string]any{"grok_subscription_tier": "pro"},
	}
	extraBefore := shallowCopyMap(account.Extra)

	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}
	invalidator := &tokenCacheInvalidatorStub{}
	cache := &mockTokenCacheForRefreshAPI{lockResult: true}

	service, refresher := buildPathAService(repo, cache, invalidator)
	refresher.credentials = map[string]any{
		"access_token":  "refreshed-access",
		"refresh_token": "refreshed-refresh",
		"expires_at":    time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"base_url":      xai.DefaultCLIBaseURL,
	}

	require.NoError(t, service.refreshWithRetryWithRateGate(context.Background(), account, refresher, refresher, time.Hour, nil))

	// Exactly one durable write: the conditional credentials CAS.
	require.Equal(t, 1, repo.conditionalSuccessCalls)
	require.Equal(t, 1, repo.updateCredentialsCalls)
	require.Equal(t, 1, repo.updateCalls)
	// Zero cleanup writes.
	require.Zero(t, repo.updateExtraCalls, "a refresh without a reauth marker must not write account extra")
	require.Zero(t, repo.setErrorCalls)
	require.Zero(t, repo.clearTempCalls)
	require.Zero(t, repo.setTempUnschedCalls)
	// The marker namespace stays untouched, and no marker key is invented.
	require.Equal(t, extraBefore, account.Extra)
	require.NotContains(t, account.Extra, "grok_needs_reauth")
	require.NotContains(t, account.Extra, "needs_reauth")
	// Cache publication is not a database cleanup write.
	require.Equal(t, 1, invalidator.calls)
	require.Equal(t, "refreshed-access", account.Credentials["access_token"])
}

// TestGrokOAuthTwoConsecutiveRefreshesWithoutReauthMarkerStayWriteFree pins the
// AC40 scenario column "两次刷新": two back-to-back refreshes of a healthy Grok
// OAuth account each persist credentials exactly once and never perform marker
// cleanup. A single refresh could hide a latch that only arms on the second
// pass, so the count is asserted cumulatively.
func TestGrokOAuthTwoConsecutiveRefreshesWithoutReauthMarkerStayWriteFree(t *testing.T) {
	account := &Account{
		ID:          743,
		Platform:    PlatformGrok,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"access_token":  "expired-access",
			"refresh_token": "fixture-refresh",
			"expires_at":    time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
			"base_url":      xai.DefaultCLIBaseURL,
		},
		Extra: map[string]any{"grok_subscription_tier": "pro"},
	}
	extraBefore := shallowCopyMap(account.Extra)

	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}
	invalidator := &tokenCacheInvalidatorStub{}
	cache := &mockTokenCacheForRefreshAPI{lockResult: true}
	service, refresher := buildPathAService(repo, cache, invalidator)

	for round, token := range []string{"refreshed-access-1", "refreshed-access-2"} {
		account.Credentials = map[string]any{
			"access_token":  "expired-access",
			"refresh_token": "fixture-refresh",
			"expires_at":    time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
			"base_url":      xai.DefaultCLIBaseURL,
		}
		refresher.credentials = map[string]any{
			"access_token":  token,
			"refresh_token": "refreshed-refresh-" + string(rune('1'+round)),
			"expires_at":    time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			"base_url":      xai.DefaultCLIBaseURL,
		}

		require.NoError(t, service.refreshWithRetryWithRateGate(context.Background(), account, refresher, refresher, time.Hour, nil))
		require.Equal(t, round+1, repo.conditionalSuccessCalls)
		require.Equal(t, round+1, repo.updateCredentialsCalls)
		require.Equal(t, round+1, repo.updateCalls)
		require.Equal(t, token, account.Credentials["access_token"])
	}

	require.Zero(t, repo.updateExtraCalls, "two refreshes without a reauth marker must not write account extra")
	require.Zero(t, repo.setErrorCalls)
	require.Zero(t, repo.clearTempCalls)
	require.Zero(t, repo.setTempUnschedCalls)
	require.Equal(t, extraBefore, account.Extra)
	require.NotContains(t, account.Extra, "grok_needs_reauth")
	require.Equal(t, 2, invalidator.calls)
}

// TestPostRefreshActionsGrokAccountWithoutMarkersIsWriteFree covers the
// post-refresh hook in isolation: for a healthy Grok OAuth account it only
// refreshes caches and never touches the account row.
func TestPostRefreshActionsGrokAccountWithoutMarkersIsWriteFree(t *testing.T) {
	account := &Account{
		ID:          742,
		Platform:    PlatformGrok,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{"access_token": "at", "refresh_token": "rt"},
		Extra:       map[string]any{},
	}
	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}
	invalidator := &tokenCacheInvalidatorStub{}

	service := NewTokenRefreshService(repo, nil, nil, nil, nil, invalidator, nil, &config.Config{
		TokenRefresh: config.TokenRefreshConfig{MaxRetries: 1, RetryBackoffSeconds: 0},
	}, nil)

	partial := service.postRefreshActions(context.Background(), account)

	require.False(t, partial)
	require.Zero(t, repo.updateCalls)
	require.Zero(t, repo.updateCredentialsCalls)
	require.Zero(t, repo.updateExtraCalls)
	require.Zero(t, repo.setErrorCalls)
	require.Zero(t, repo.clearTempCalls)
	require.Zero(t, repo.setTempUnschedCalls)
	require.Empty(t, account.Extra)
	require.Equal(t, 1, invalidator.calls)
}
