//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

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
