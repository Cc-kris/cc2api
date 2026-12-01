//go:build unit

package service

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

// t20GrokRefreshRepo adds the Grok conditional-failure contract to the shared
// refresh repo stub. Its CAS mirrors the production SQL guard: it only applies
// while the account is still active and its credential document is unchanged.
// beforeErrorCAS runs once, immediately before the guard is evaluated, so a
// test can land a concurrent re-authorization in the window between the
// refresh snapshot and the failure write — exactly the race the CAS exists for.
type t20GrokRefreshRepo struct {
	*tokenRefreshAccountRepo
	errorCASAttempts int
	errorCASApplied  int
	errorMessages    []string
	beforeErrorCAS   func()
}

func (r *t20GrokRefreshRepo) SetGrokOAuthRefreshErrorIfCredentialsUnchanged(
	_ context.Context,
	id int64,
	expectedCredentials map[string]any,
	expectedProxyID *int64,
	message string,
) (bool, error) {
	if hook := r.beforeErrorCAS; hook != nil {
		r.beforeErrorCAS = nil
		hook()
	}
	r.errorCASAttempts++
	r.errorMessages = append(r.errorMessages, message)
	account := r.accountsByID[id]
	if account == nil || account.Platform != PlatformGrok || account.Type != AccountTypeOAuth ||
		account.Status != StatusActive ||
		!reflect.DeepEqual(account.Credentials, expectedCredentials) ||
		!reflect.DeepEqual(account.ProxyID, expectedProxyID) {
		return false, nil
	}
	r.errorCASApplied++
	account.Status = StatusError
	account.Schedulable = false
	account.ErrorMessage = message
	return true, nil
}

func (r *t20GrokRefreshRepo) SetGrokOAuthRefreshTempUnschedulableIfCredentialsUnchanged(
	context.Context, int64, map[string]any, *int64, time.Time, string,
) (bool, error) {
	return false, nil
}

// t20CountingRefresher records how often the provider exchange is actually
// attempted, which is what distinguishes "keeps retrying a revoked credential"
// from "stays blocked without contacting the provider".
type t20CountingRefresher struct {
	*tokenRefresherStub
	calls int
}

func (r *t20CountingRefresher) Refresh(ctx context.Context, account *Account) (map[string]any, error) {
	r.calls++
	return r.tokenRefresherStub.Refresh(ctx, account)
}

func newT20RefreshService(repo *t20GrokRefreshRepo) (*TokenRefreshService, *t20CountingRefresher, *tokenCacheInvalidatorStub) {
	cfg := &config.Config{TokenRefresh: config.TokenRefreshConfig{MaxRetries: 1, RetryBackoffSeconds: 0}}
	invalidator := &tokenCacheInvalidatorStub{}
	svc := NewTokenRefreshService(repo, nil, nil, nil, nil, invalidator, nil, cfg, nil)
	svc.SetRefreshAPI(NewOAuthRefreshAPI(repo, &mockTokenCacheForRefreshAPI{lockResult: true}))
	return svc, &t20CountingRefresher{tokenRefresherStub: &tokenRefresherStub{err: errors.New("invalid_grant")}}, invalidator
}

func t20ReauthAccount() *Account {
	return &Account{
		ID:          780,
		Platform:    PlatformGrok,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"access_token":  "expired-access",
			"refresh_token": "revoked-refresh",
			"expires_at":    time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
			"base_url":      xai.DefaultCLIBaseURL,
		},
		Extra: map[string]any{"grok_subscription_tier": "pro"},
	}
}

// TestGrokT20NeedsReauthStatePersistsAcrossRepeatedRefreshFailures pins the
// AC40 "账号有 needs-reauth；两次刷新" scenario. First failure: a non-retryable
// refresh error is persisted once through the conditional guard. Second
// refresh: the account is no longer schedulable, so the cycle short-circuits
// before any provider exchange and before the guard is re-evaluated — the
// needs-reauth state stays exactly as stored instead of being rewritten every
// cycle or cleared by an unrelated success path.
func TestGrokT20NeedsReauthStatePersistsAcrossRepeatedRefreshFailures(t *testing.T) {
	account := t20ReauthAccount()
	originalCredentials := shallowCopyMap(account.Credentials)

	base := &tokenRefreshAccountRepo{}
	base.accountsByID = map[int64]*Account{account.ID: account}
	repo := &t20GrokRefreshRepo{tokenRefreshAccountRepo: base}
	svc, refresher, invalidator := newT20RefreshService(repo)

	firstErr := svc.refreshWithRetryWithRateGate(context.Background(), account, refresher, refresher, time.Hour, nil)
	require.Error(t, firstErr)
	var permanent *accountPermanentRefreshError
	require.ErrorAs(t, firstErr, &permanent)
	require.True(t, permanent.persistentlyBlocked, "the first failure must persist the reauth state")
	require.Equal(t, 1, refresher.calls)
	require.Equal(t, 1, repo.errorCASAttempts)
	require.Equal(t, 1, repo.errorCASApplied, "the first failure must persist the reauth error")
	require.Equal(t, StatusError, account.Status)
	require.False(t, account.Schedulable)
	require.Contains(t, account.ErrorMessage, "non-retryable")
	require.Contains(t, account.ErrorMessage, "invalid_grant")
	require.Equal(t, originalCredentials, account.Credentials, "a failed refresh must not rewrite credentials")
	firstMessage := account.ErrorMessage

	secondErr := svc.refreshWithRetryWithRateGate(context.Background(), account, refresher, refresher, time.Hour, nil)
	require.ErrorIs(t, secondErr, errRefreshSkipped,
		"a blocked account must short-circuit as skipped, not retry a rotated credential")
	require.Equal(t, 1, refresher.calls, "the second cycle must not contact the provider again")
	require.Equal(t, 1, repo.errorCASAttempts,
		"the second cycle must not re-evaluate the conditional failure write")
	require.Equal(t, 1, repo.errorCASApplied)
	require.Equal(t, StatusError, account.Status, "needs-reauth must persist across refresh attempts")
	require.False(t, account.Schedulable)
	require.Equal(t, firstMessage, account.ErrorMessage,
		"the stored reason must stay stable instead of being rewritten every cycle")
	require.Equal(t, originalCredentials, account.Credentials)

	// Failure-only path: no success writes, no cooldown, no marker cleanup.
	require.Zero(t, repo.updateCredentialsCalls)
	require.Zero(t, repo.conditionalSuccessCalls)
	require.Zero(t, repo.updateExtraCalls)
	require.Zero(t, repo.setTempUnschedCalls)
	require.Zero(t, repo.clearTempCalls)
	require.Zero(t, repo.setErrorCalls)
	require.Equal(t, 1, invalidator.calls, "cache invalidation only happens when the CAS actually applies")
}

// TestGrokT20ReauthorizedCredentialsReleaseTheReauthGuard pins the recovery
// half: re-authorization can land while a failing refresh is already in
// flight. The failure then carries a stale credential snapshot, the conditional
// guard no longer matches, and the old error must not overwrite the fresh
// credentials or invalidate the token cache that now holds them.
func TestGrokT20ReauthorizedCredentialsReleaseTheReauthGuard(t *testing.T) {
	account := t20ReauthAccount()

	base := &tokenRefreshAccountRepo{}
	base.accountsByID = map[int64]*Account{account.ID: account}
	repo := &t20GrokRefreshRepo{tokenRefreshAccountRepo: base}
	svc, refresher, invalidator := newT20RefreshService(repo)

	// Concurrent re-authorization lands between the refresh snapshot and the
	// failure write: fresh tokens, back to active and schedulable.
	repo.beforeErrorCAS = func() {
		account.Credentials = map[string]any{
			"access_token":  "fresh-access",
			"refresh_token": "fresh-refresh",
			"expires_at":    time.Now().Add(4 * time.Hour).UTC().Format(time.RFC3339),
			"base_url":      xai.DefaultCLIBaseURL,
		}
		account.Status = StatusActive
		account.Schedulable = true
		account.ErrorMessage = ""
	}

	err := svc.refreshWithRetryWithRateGate(context.Background(), account, refresher, refresher, time.Hour, nil)
	require.ErrorIs(t, err, errRefreshSkipped,
		"a lost conditional guard is a skip, not a provider containment error")
	require.Equal(t, 1, refresher.calls)
	require.Equal(t, 1, repo.errorCASAttempts)
	require.Zero(t, repo.errorCASApplied)
	require.Equal(t, "fresh-access", account.Credentials["access_token"],
		"a stale failure must never clobber re-authorized credentials")
	require.Equal(t, "fresh-refresh", account.Credentials["refresh_token"])
	require.Equal(t, StatusActive, account.Status)
	require.True(t, account.Schedulable)
	require.Empty(t, account.ErrorMessage, "the reauthorized account must not keep the stale error")
	require.Zero(t, invalidator.calls, "a stale failure must not invalidate the fresh token cache")
	require.Zero(t, repo.updateCredentialsCalls)
	require.Zero(t, repo.updateExtraCalls)
}
