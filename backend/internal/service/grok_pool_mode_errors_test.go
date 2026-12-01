package service

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

type grokPoolErrorAccountRepo struct {
	AccountRepository
	mu                    sync.Mutex
	tempUnschedCalls      int
	lastTempUnschedUntil  time.Time
	lastTempUnschedReason string
	rateLimitedCalls      int
	lastRateLimitReset    time.Time
	updateExtraCalls      int
	lastExtraUpdates      map[string]any
}

func (r *grokPoolErrorAccountRepo) SetTempUnschedulable(_ context.Context, _ int64, until time.Time, reason string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tempUnschedCalls++
	r.lastTempUnschedUntil = until
	r.lastTempUnschedReason = reason
	return nil
}

func (r *grokPoolErrorAccountRepo) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rateLimitedCalls++
	r.lastRateLimitReset = resetAt
	return nil
}

func (r *grokPoolErrorAccountRepo) SetRateLimitedIfLater(_ context.Context, _ int64, resetAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rateLimitedCalls++
	r.lastRateLimitReset = resetAt
	return nil
}

func (r *grokPoolErrorAccountRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updateExtraCalls++
	r.lastExtraUpdates = updates
	return nil
}

func TestGrokPoolModeUpstreamErrorsNeverDefaultCooldownOrRateLimit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		status         int
		headers        http.Header
		body           string
		wantExtraWrite bool
	}{
		{
			name:   "401 unauthorized skips default temp unschedulable",
			status: http.StatusUnauthorized,
			body:   `{"error":{"message":"invalid api key"}}`,
		},
		{
			name:   "402 payment required skips default temp unschedulable",
			status: http.StatusPaymentRequired,
			body:   `{"error":{"message":"insufficient credits"}}`,
		},
		{
			name:   "403 entitlement skips default temp unschedulable",
			status: http.StatusForbidden,
			body:   `{"error":{"message":"subscription required"}}`,
		},
		{
			name:           "429 records observation snapshot without runtime or persistent rate limit",
			status:         http.StatusTooManyRequests,
			headers:        http.Header{"Retry-After": []string{"45"}, "X-Ratelimit-Limit-Requests": []string{"100"}, "X-Ratelimit-Remaining-Requests": []string{"0"}},
			body:           `{"error":{"message":"rate limit exceeded"}}`,
			wantExtraWrite: true,
		},
		{
			name:   "500 upstream error skips default temp unschedulable",
			status: http.StatusInternalServerError,
			body:   `{"error":{"message":"internal error"}}`,
		},
		{
			name:   "503 service unavailable skips default temp unschedulable",
			status: http.StatusServiceUnavailable,
			body:   `{"error":{"message":"service unavailable"}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := &grokPoolErrorAccountRepo{}
			svc := &OpenAIGatewayService{accountRepo: repo}
			account := &Account{
				ID:       8501,
				Platform: PlatformGrok,
				Type:     AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key":   "fixture-pool-key",
					"pool_mode": true,
				},
			}

			svc.handleGrokAccountUpstreamError(context.Background(), account, tc.status, tc.headers, []byte(tc.body))

			require.Zero(t, repo.tempUnschedCalls, "pool mode must not default to temp unschedulable on %d", tc.status)
			require.Zero(t, repo.rateLimitedCalls, "pool mode must not persist rate limit on %d", tc.status)
			require.False(t, svc.isOpenAIAccountRuntimeBlocked(account), "pool mode must not runtime-block scheduling on %d", tc.status)
			if tc.wantExtraWrite {
				require.Equal(t, 1, repo.updateExtraCalls, "pool mode 429 must still persist observation snapshot")
				snap, ok := repo.lastExtraUpdates[grokQuotaSnapshotExtraKey].(*xai.QuotaSnapshot)
				require.True(t, ok)
				require.Equal(t, http.StatusTooManyRequests, snap.StatusCode)
			}
		})
	}
}

func TestGrokPoolMode403HonorsExplicitTempUnschedulableRule(t *testing.T) {
	t.Parallel()

	repo := &grokPoolErrorAccountRepo{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{
		ID:       8502,
		Platform: PlatformGrok,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":                    "fixture-pool-key",
			"pool_mode":                  true,
			"temp_unschedulable_enabled": true,
			"temp_unschedulable_rules": []any{
				map[string]any{
					"error_code":       float64(http.StatusForbidden),
					"keywords":         []any{"subscription"},
					"duration_minutes": float64(7),
				},
			},
		},
	}
	before := time.Now()

	svc.handleGrokAccountUpstreamError(
		context.Background(), account, http.StatusForbidden, nil,
		[]byte(`{"error":{"message":"subscription required"}}`),
	)

	require.Equal(t, 1, repo.tempUnschedCalls)
	require.Greater(t, repo.lastTempUnschedUntil, before.Add(6*time.Minute))
	require.Less(t, repo.lastTempUnschedUntil, before.Add(8*time.Minute))
	require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))

	// An unmatched 403 on a pool-mode account still avoids the 30-minute default cooldown.
	unmatchedRepo := &grokPoolErrorAccountRepo{}
	unmatchedSvc := &OpenAIGatewayService{accountRepo: unmatchedRepo}
	unmatchedSvc.handleGrokAccountUpstreamError(
		context.Background(), account, http.StatusForbidden, nil,
		[]byte(`{"error":{"message":"entitlement denied"}}`),
	)
	require.Zero(t, unmatchedRepo.tempUnschedCalls)
	require.False(t, unmatchedSvc.isOpenAIAccountRuntimeBlocked(account))
}

func TestGrokNormalModeUpstreamErrorsRetainDefaultCooldownsAndRateLimit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		status         int
		headers        http.Header
		body           string
		wantTempMin    time.Duration
		wantTempMax    time.Duration
		wantRateLimite bool
	}{
		{
			name:        "401 unauthorized installs 10m cooldown",
			status:      http.StatusUnauthorized,
			body:        `{"error":{"message":"invalid api key"}}`,
			wantTempMin: 9 * time.Minute,
			wantTempMax: 11 * time.Minute,
		},
		{
			name:        "402 payment required installs 30m cooldown",
			status:      http.StatusPaymentRequired,
			body:        `{"error":{"message":"insufficient credits"}}`,
			wantTempMin: 29 * time.Minute,
			wantTempMax: 31 * time.Minute,
		},
		{
			name:        "403 entitlement installs 30m cooldown",
			status:      http.StatusForbidden,
			body:        `{"error":{"message":"subscription required"}}`,
			wantTempMin: 29 * time.Minute,
			wantTempMax: 31 * time.Minute,
		},
		{
			name:           "429 installs rate limit and snapshot",
			status:         http.StatusTooManyRequests,
			headers:        http.Header{"Retry-After": []string{"45"}},
			body:           `{"error":{"message":"rate limit exceeded"}}`,
			wantRateLimite: true,
		},
		{
			name:        "500 installs 2m cooldown",
			status:      http.StatusInternalServerError,
			body:        `{"error":{"message":"internal error"}}`,
			wantTempMin: time.Minute,
			wantTempMax: 3 * time.Minute,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo := &grokPoolErrorAccountRepo{}
			svc := &OpenAIGatewayService{accountRepo: repo}
			account := &Account{
				ID:          8503,
				Platform:    PlatformGrok,
				Type:        AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "fixture-normal-key"},
			}
			before := time.Now()

			svc.handleGrokAccountUpstreamError(context.Background(), account, tc.status, tc.headers, []byte(tc.body))

			if tc.wantRateLimite {
				require.Equal(t, 1, repo.rateLimitedCalls)
				require.Equal(t, 1, repo.updateExtraCalls)
				require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
				return
			}
			require.Equal(t, 1, repo.tempUnschedCalls)
			require.Greater(t, repo.lastTempUnschedUntil, before.Add(tc.wantTempMin))
			require.Less(t, repo.lastTempUnschedUntil, before.Add(tc.wantTempMax))
			require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
		})
	}
}
