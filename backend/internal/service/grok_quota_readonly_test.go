//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

type grokMonitoringRefreshExecutor struct {
	calls int
}

func (e *grokMonitoringRefreshExecutor) CanRefresh(*Account) bool { return true }
func (e *grokMonitoringRefreshExecutor) NeedsRefresh(*Account, time.Duration) bool {
	return true
}
func (e *grokMonitoringRefreshExecutor) Refresh(context.Context, *Account) (map[string]any, error) {
	e.calls++
	return map[string]any{"access_token": "refreshed-token"}, nil
}
func (e *grokMonitoringRefreshExecutor) CacheKey(*Account) string { return "grok-monitor-test" }

func TestGrokBatchBillingReadsExistingTokenWithoutRefreshing(t *testing.T) {
	for _, tc := range []struct {
		name       string
		invalid    bool
		invalidate func(*Account)
	}{
		{name: "valid"},
		{name: "expired", invalid: true, invalidate: func(a *Account) {
			a.Credentials["expires_at"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
		}},
		{name: "missing", invalid: true, invalidate: func(a *Account) {
			a.Credentials["access_token"] = " "
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := healthyGrokQuotaOAuthAccount(40)
			if tc.invalidate != nil {
				tc.invalidate(account)
			}
			repo := &tokenRefreshAccountRepo{}
			repo.accountsByID = map[int64]*Account{account.ID: account}
			cache := &grokTokenCacheForProviderTest{}
			provider := NewGrokTokenProvider(repo, cache)
			executor := &grokMonitoringRefreshExecutor{}
			provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)
			upstream := &grokHybridUpstream{}
			svc := NewGrokQuotaService(repo, nil, provider, upstream, nil)

			result, err := svc.probeBatchBilling(t.Context(), account)
			if tc.invalid {
				require.Error(t, err)
				require.Nil(t, result)
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)
				require.NotNil(t, result.Billing)
				require.False(t, result.Persisted)
			}
			require.Zero(t, executor.calls, "monitoring must not invoke OAuth refresh")
			require.Zero(t, repo.updateCredentialsCalls, "monitoring must not write credentials")
			require.Zero(t, repo.updateCalls, "monitoring must not update the account")
			require.Zero(t, cache.getCalls, "monitoring must not read the token cache")
			require.Empty(t, cache.setToken, "monitoring must not write the token cache")
			requests, _ := upstream.snapshot()
			if tc.invalid {
				require.Empty(t, requests, "invalid credentials must stop before billing requests")
			} else {
				require.Len(t, requests, 2)
			}
		})
	}
}

type grokMonitorAccountRepo struct {
	tokenRefreshAccountRepo
	loads int
}

func (r *grokMonitorAccountRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	r.loads++
	return r.tokenRefreshAccountRepo.GetByID(ctx, id)
}

func grokAccountWithStaleBilling() *Account {
	account := healthyGrokQuotaOAuthAccount(41)
	account.Extra = map[string]any{grokBillingExtraKey: &xai.BillingSummary{
		StatusCode: http.StatusOK,
		UpdatedAt:  time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
	}}
	return account
}

func TestV09T69GrokQuotaMonitorDoesNotMaskProbeErrors(t *testing.T) {
	for _, tc := range []struct {
		name        string
		invalidate  func(*Account)
		wantReason  string
		wantMessage string
	}{
		{
			name: "expired",
			invalidate: func(a *Account) {
				a.Credentials["expires_at"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
			},
			wantReason:  "GROK_QUOTA_TOKEN_UNAVAILABLE",
			wantMessage: errGrokOAuthAccessTokenExpired.Error(),
		},
		{
			name:        "missing",
			invalidate:  func(a *Account) { delete(a.Credentials, "access_token") },
			wantReason:  "GROK_QUOTA_TOKEN_UNAVAILABLE",
			wantMessage: errGrokOAuthAccessTokenMissing.Error(),
		},
		{
			name:        "billing rejected",
			wantReason:  "GROK_QUOTA_PROBE_UPSTREAM_ERROR",
			wantMessage: "billing returned 403",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := grokAccountWithStaleBilling()
			if tc.invalidate != nil {
				tc.invalidate(account)
			}
			repo := &grokMonitorAccountRepo{}
			repo.accountsByID = map[int64]*Account{account.ID: account}
			cache := &grokTokenCacheForProviderTest{}
			provider := NewGrokTokenProvider(repo, cache)
			executor := &grokMonitoringRefreshExecutor{}
			provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)
			upstream := &grokHybridUpstream{billingStatus: http.StatusForbidden}
			usage := &AccountUsageService{
				accountRepo:      repo,
				grokQuotaFetcher: NewGrokQuotaFetcher(),
				grokQuotaService: NewGrokQuotaService(repo, nil, provider, upstream, nil),
				cache:            NewUsageCache(),
			}

			for call := range 2 {
				got, err := usage.GetUsageForAccount(t.Context(), account)
				require.Error(t, err, "call %d must preserve the failed billing probe", call+1)
				require.Nil(t, got, "a failed probe must not return the stale billing snapshot")
				require.Equal(t, tc.wantReason, infraerrors.Reason(err))
				require.Equal(t, tc.wantMessage, infraerrors.Message(err))
			}
			require.Zero(t, repo.loads, "preloaded account must not be fetched again")
			requests, _ := upstream.snapshot()
			if tc.invalidate != nil {
				require.Empty(t, requests, "invalid credentials must stop before billing requests")
			} else {
				require.Len(t, requests, 4, "each failed monitor probe must retry both billing windows")
			}

			monitor := NewChannelMonitorService(nil, nil, repo, usage)
			m := &ChannelMonitor{Mode: MonitorModeQuota, Provider: account.Platform, AccountID: &account.ID}
			for range 2 {
				snapshot := monitor.GetQuotaSnapshot(t.Context(), m)
				require.Equal(t, "failed", snapshot.State)
				require.Empty(t, snapshot.Summary)
			}
			require.Equal(t, 1, repo.loads, "only the cold monitor lookup loads the account")
			require.Zero(t, executor.calls)
			require.Zero(t, repo.updateCredentialsCalls)
			require.Zero(t, repo.updateCalls)
			require.Zero(t, repo.updateExtraCalls)
			require.Zero(t, cache.getCalls)
			require.Empty(t, cache.setToken)
			if tc.invalidate != nil {
				requests, _ := upstream.snapshot()
				require.Empty(t, requests, "invalid credentials must stop before billing requests")
			}
		})
	}
}

func TestGrokQuotaOrdinaryReadFallsBackUnlessForced(t *testing.T) {
	account := grokAccountWithStaleBilling()
	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}
	usage := &AccountUsageService{
		accountRepo:      repo,
		grokQuotaFetcher: NewGrokQuotaFetcher(),
		grokQuotaService: NewGrokQuotaService(repo, nil, nil, nil, nil), // fail before any upstream call
	}

	got, err := usage.GetUsage(t.Context(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.NotNil(t, got.GrokBilling)

	got, err = usage.GetUsage(t.Context(), account.ID, true)
	require.Error(t, err)
	require.Equal(t, "GROK_QUOTA_NOT_CONFIGURED", infraerrors.Reason(err))
	require.Nil(t, got)
}

func TestGrokQuotaReadOnlyBypassesSchedulingWithoutWriting(t *testing.T) {
	tests := []struct {
		name  string
		block func(*Account, time.Time)
	}{
		{"disabled", func(a *Account, _ time.Time) { a.Status = StatusDisabled }},
		{"payment", func(a *Account, until time.Time) {
			a.TempUnschedulableUntil, a.TempUnschedulableReason = &until, "payment_required"
		}},
		{"rate", func(a *Account, until time.Time) {
			observed := until.Add(-2 * time.Hour)
			a.RateLimitedAt, a.RateLimitResetAt = &observed, &until
		}},
		{"overload", func(a *Account, until time.Time) { a.OverloadUntil = &until }},
		{"manual", func(a *Account, _ time.Time) { a.Schedulable = false }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := healthyGrokQuotaOAuthAccount(1)
			tc.block(a, time.Now().Add(time.Hour))
			before := *a
			repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{a.ID: a}}}
			upstream := &grokHybridUpstream{}
			svc := NewGrokQuotaService(repo, nil, NewGrokTokenProvider(repo, nil), upstream, nil)
			result, err := svc.QueryQuotaReadOnly(context.Background(), a.ID)
			require.NoError(t, err)
			require.Equal(t, "hybrid_probe", result.Source)
			require.NotNil(t, result.Billing)
			require.NotNil(t, result.Snapshot)
			require.False(t, result.Persisted)
			require.Zero(t, repo.updateCalls)
			require.Zero(t, repo.rateLimitedCalls)
			require.Zero(t, repo.tempUnschedCalls)
			require.Zero(t, repo.recoveryClearCalls)
			require.Equal(t, before, *a)
			requests, _ := upstream.snapshot()
			require.Len(t, requests, 3)
			for _, req := range requests {
				require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
			}
		})
	}
}

func TestGrokQuotaReadOnlyPaidBillingSkipsActiveProbe(t *testing.T) {
	account := healthyGrokQuotaOAuthAccount(52)
	repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{account.ID: account},
	}}
	usagePercent := 25.0
	upstream := &grokHybridUpstream{weeklyUsagePercent: &usagePercent}
	svc := NewGrokQuotaService(repo, nil, NewGrokTokenProvider(repo, nil), upstream, nil)

	result, err := svc.QueryQuotaReadOnly(t.Context(), account.ID)
	require.NoError(t, err)
	require.Equal(t, "billing_probe", result.Source)
	require.NotNil(t, result.Billing)
	require.NotNil(t, result.Billing.UsagePercent)
	require.InDelta(t, usagePercent, *result.Billing.UsagePercent, 1e-9)
	require.Nil(t, result.Snapshot)
	require.False(t, result.Persisted)
	require.Zero(t, repo.updateCalls)
	require.Zero(t, repo.rateLimitedCalls)
	require.Zero(t, repo.tempUnschedCalls)
	require.Zero(t, repo.recoveryClearCalls)

	requests, _ := upstream.snapshot()
	require.Len(t, requests, 2)
	for _, req := range requests {
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, "/v1/billing", req.URL.Path)
		require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
	}
}

func TestGrokQuotaReadOnlyReturns429ObservationWithoutCooldown(t *testing.T) {
	a := healthyGrokQuotaOAuthAccount(1)
	repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accountsByID: map[int64]*Account{a.ID: a}}}
	upstream := grokTestModesTransport{do: func(req *http.Request, _ string, _ int64) (*http.Response, error) {
		if req.Method == http.MethodGet {
			return grokTestModeReply(http.StatusForbidden, `{"error":"fixture"}`), nil
		}
		resp := grokTestModeReply(http.StatusTooManyRequests, `{"error":"fixture"}`)
		resp.Header = http.Header{"Retry-After": {"42"}}
		return resp, nil
	}}
	svc := NewGrokQuotaService(repo, nil, NewGrokTokenProvider(repo, nil), upstream, nil)
	result, err := svc.QueryQuotaReadOnly(context.Background(), a.ID)
	require.NoError(t, err)
	require.False(t, result.Persisted)
	require.Equal(t, http.StatusTooManyRequests, result.StatusCode)
	require.NotNil(t, result.Snapshot.RetryAfterSeconds)
	require.Equal(t, 42, *result.Snapshot.RetryAfterSeconds)
	require.Zero(t, repo.updateCalls)
	require.Zero(t, repo.rateLimitedCalls)
	require.Zero(t, repo.recoveryClearCalls)
}

func TestGrokQuotaBillingDoesNotRetryCancellationOrRedirect(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		err    error
	}{
		{"transport cancellation", 0, context.Canceled},
		{"transport deadline", 0, context.DeadlineExceeded},
		{"redirect", http.StatusTemporaryRedirect, nil},
		{"internal server error", http.StatusInternalServerError, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			upstream := grokTestModesTransport{do: func(req *http.Request, _ string, _ int64) (*http.Response, error) {
				calls++
				require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
				if tc.err != nil {
					return nil, tc.err
				}
				return grokTestModeReply(tc.status, `{"error":"sensitive-upstream-fixture"}`), nil
			}}
			s := &GrokQuotaService{httpUpstream: upstream}
			_, _, err := s.fetchBilling(context.Background(), healthyGrokQuotaOAuthAccount(1), "fixture", "", true)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "sensitive-upstream-fixture")
			require.Equal(t, 1, calls)
		})
	}
}

func TestGrokQuotaBillingCancellationStopsRetryWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	upstream := grokTestModesTransport{do: func(*http.Request, string, int64) (*http.Response, error) {
		calls++
		cancel()
		return nil, errors.New("fixture transport error")
	}}
	s := &GrokQuotaService{httpUpstream: upstream}
	_, _, err := s.fetchBilling(ctx, healthyGrokQuotaOAuthAccount(1), "fixture", "", true)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, calls)
}
