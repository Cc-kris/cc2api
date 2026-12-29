package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type v12Wave1RateLimitRepo struct {
	AccountRepository
	rateLimitCalls          int
	lastRateLimitID         int64
	lastRateLimitReset      time.Time
	tempUnschedCalls        int
	lastTempReason          string
	setErrorCalls           int
	lastErrorMsg            string
	modelRateLimitCalls     int
	lastModelRateLimitScope string
	lastModelRateLimitReset time.Time
	lastModelRateLimitWhy   string
	modelRateLimitErr       error
	sessionWindowCalls      int
	extraUpdates            []map[string]any
}

func (r *v12Wave1RateLimitRepo) SetRateLimited(_ context.Context, id int64, resetAt time.Time) error {
	r.rateLimitCalls++
	r.lastRateLimitID = id
	r.lastRateLimitReset = resetAt
	return nil
}

func (r *v12Wave1RateLimitRepo) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, reason string) error {
	r.tempUnschedCalls++
	r.lastTempReason = reason
	return nil
}

func (r *v12Wave1RateLimitRepo) SetError(_ context.Context, _ int64, errorMsg string) error {
	r.setErrorCalls++
	r.lastErrorMsg = errorMsg
	return nil
}

func (r *v12Wave1RateLimitRepo) SetModelRateLimit(ctx context.Context, id int64, scope string, resetAt time.Time) error {
	return r.SetModelRateLimitWithReason(ctx, id, scope, resetAt, "")
}

func (r *v12Wave1RateLimitRepo) SetModelRateLimitWithReason(_ context.Context, _ int64, scope string, resetAt time.Time, reason string) error {
	r.modelRateLimitCalls++
	r.lastModelRateLimitScope = scope
	r.lastModelRateLimitReset = resetAt
	r.lastModelRateLimitWhy = reason
	return r.modelRateLimitErr
}

func (r *v12Wave1RateLimitRepo) UpdateSessionWindow(_ context.Context, _ int64, _, _ *time.Time, _ string) error {
	r.sessionWindowCalls++
	return nil
}

func (r *v12Wave1RateLimitRepo) UpdateExtra(_ context.Context, _ int64, updates map[string]any) error {
	r.extraUpdates = append(r.extraUpdates, updates)
	return nil
}

type v12Wave1SettingRepo struct {
	SettingRepository
	data map[string]string
}

func (r *v12Wave1SettingRepo) GetValue(_ context.Context, key string) (string, error) {
	v, ok := r.data[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}

func TestAnthropicWindowLimitPreemptsTempUnschedAndPreservesLaterReset(t *testing.T) {
	t.Run("5h window preempts local 429 temp-unsched rule", func(t *testing.T) {
		resetAt := time.Now().Add(3 * time.Hour).Truncate(time.Second)
		headers := http.Header{}
		headers.Set("anthropic-ratelimit-unified-5h-utilization", "1.02")
		headers.Set("anthropic-ratelimit-unified-5h-reset", strconv.FormatInt(resetAt.Unix(), 10))

		repo := &v12Wave1RateLimitRepo{}
		svc := NewRateLimitService(repo, nil, nil, nil, nil)
		account := &Account{
			ID:       42,
			Type:     AccountTypeOAuth,
			Platform: PlatformAnthropic,
			Credentials: map[string]any{
				"temp_unschedulable_enabled": true,
				"temp_unschedulable_rules": []any{
					map[string]any{
						"error_code":       float64(http.StatusTooManyRequests),
						"keywords":         []any{"rate limit"},
						"duration_minutes": float64(10),
					},
				},
			},
		}

		shouldDisable := svc.HandleUpstreamError(
			context.Background(),
			account,
			http.StatusTooManyRequests,
			headers,
			[]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"This request would exceed your account's rate limit. Please try again later."}}`),
		)

		require.False(t, shouldDisable)
		require.Zero(t, repo.tempUnschedCalls, "official Anthropic window limits must not be shortened by local temp-unsched rules")
		require.Equal(t, 1, repo.rateLimitCalls)
		require.Equal(t, resetAt, repo.lastRateLimitReset)
	})

	t.Run("7d window wins over 5h and preserves later existing reset", func(t *testing.T) {
		now := time.Now()
		reset5h := now.Add(2 * time.Hour).Truncate(time.Second)
		reset7d := now.Add(72 * time.Hour).Truncate(time.Second)
		laterReset := now.Add(96 * time.Hour).Truncate(time.Second)
		headers := http.Header{}
		headers.Set("anthropic-ratelimit-unified-5h-status", "rejected")
		headers.Set("anthropic-ratelimit-unified-5h-reset", strconv.FormatInt(reset5h.Unix(), 10))
		headers.Set("anthropic-ratelimit-unified-7d-utilization", "1.0")
		headers.Set("anthropic-ratelimit-unified-7d-reset", strconv.FormatInt(reset7d.Unix(), 10))

		limit := selectAnthropicExhaustedWindow(headers, now)
		require.NotNil(t, limit)
		require.Equal(t, "7d", limit.window)
		require.Equal(t, "anthropic_7d_window_exhausted", limit.reason)
		require.Equal(t, reset7d, limit.resetAt)

		repo := &v12Wave1RateLimitRepo{}
		svc := NewRateLimitService(repo, nil, nil, nil, nil)
		account := &Account{
			ID:               43,
			Type:             AccountTypeOAuth,
			Platform:         PlatformAnthropic,
			RateLimitResetAt: &laterReset,
		}

		svc.HandleUpstreamError(context.Background(), account, http.StatusTooManyRequests, headers, nil)
		require.Zero(t, repo.rateLimitCalls, "existing later RateLimitResetAt must not be shortened")
		require.Zero(t, repo.tempUnschedCalls)
	})
}

func TestFableCreditsRequiredReasonAndFailureIsolation(t *testing.T) {
	t.Run("persists anthropic_fable_credits_required reason", func(t *testing.T) {
		resetAt := time.Now().Add(29 * 24 * time.Hour).Truncate(time.Second)
		headers := http.Header{}
		headers.Set("anthropic-ratelimit-unified-reset", strconv.FormatInt(resetAt.Unix(), 10))

		repo := &v12Wave1RateLimitRepo{}
		svc := NewRateLimitService(repo, nil, nil, nil, nil)
		account := &Account{ID: 44, Type: AccountTypeOAuth, Platform: PlatformAnthropic}
		body := []byte(`{"type":"error","error":{"details":{"error_code":"credits_required"},"message":"Usage credits are required for this model."}}`)

		shouldDisable := svc.HandleUpstreamError(context.Background(), account, http.StatusTooManyRequests, headers, body, "claude-fable-5[1m]")

		require.False(t, shouldDisable)
		require.Zero(t, repo.rateLimitCalls)
		require.Equal(t, 1, repo.modelRateLimitCalls)
		require.Equal(t, anthropicFableRateLimitKey, repo.lastModelRateLimitScope)
		require.Equal(t, anthropicFableCreditsRequiredReason, repo.lastModelRateLimitWhy)
		require.Equal(t, resetAt, repo.lastModelRateLimitReset)
	})

	t.Run("persistence failure does not widen into whole-account rate limit", func(t *testing.T) {
		repo := &v12Wave1RateLimitRepo{modelRateLimitErr: errors.New("db unavailable")}
		svc := NewRateLimitService(repo, nil, nil, nil, nil)
		account := &Account{ID: 45, Type: AccountTypeOAuth, Platform: PlatformAnthropic}
		body := []byte(`{"type":"error","error":{"details":{"error_code":"credits_required","model":"claude-fable-5"}}}`)

		shouldDisable := svc.HandleUpstreamError(context.Background(), account, http.StatusTooManyRequests, http.Header{}, body, "claude-fable-5")

		require.False(t, shouldDisable)
		require.Zero(t, repo.rateLimitCalls, "Fable model persistence failure must never widen to account-level rate limit")
		require.Equal(t, 1, repo.modelRateLimitCalls)
	})
}

func TestRateLimit_AnthropicNoResetTimeFallback(t *testing.T) {
	t.Run("uses configured fallback seconds", func(t *testing.T) {
		accountRepo := &v12Wave1RateLimitRepo{}
		data, _ := json.Marshal(RateLimit429CooldownSettings{Enabled: true, CooldownSeconds: 12})
		settingSvc := NewSettingService(&v12Wave1SettingRepo{data: map[string]string{
			SettingKeyRateLimit429CooldownSettings: string(data),
		}}, &config.Config{})
		svc := NewRateLimitService(accountRepo, nil, &config.Config{}, nil, nil)
		svc.SetSettingService(settingSvc)

		account := &Account{ID: 45, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
		before := time.Now()
		svc.handle429(context.Background(), account, http.Header{}, []byte(`{"error":{"type":"rate_limit_error","message":"Extra usage required"}}`))
		after := time.Now()

		require.Equal(t, 1, accountRepo.rateLimitCalls)
		require.Equal(t, int64(45), accountRepo.lastRateLimitID)
		require.False(t, accountRepo.lastRateLimitReset.Before(before.Add(12*time.Second)))
		require.False(t, accountRepo.lastRateLimitReset.After(after.Add(12*time.Second)))
	})

	t.Run("disabled fallback skips local mark", func(t *testing.T) {
		accountRepo := &v12Wave1RateLimitRepo{}
		data, _ := json.Marshal(RateLimit429CooldownSettings{Enabled: false, CooldownSeconds: 12})
		settingSvc := NewSettingService(&v12Wave1SettingRepo{data: map[string]string{
			SettingKeyRateLimit429CooldownSettings: string(data),
		}}, &config.Config{})
		svc := NewRateLimitService(accountRepo, nil, &config.Config{}, nil, nil)
		svc.SetSettingService(settingSvc)

		account := &Account{ID: 46, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
		svc.handle429(context.Background(), account, http.Header{}, []byte(`{"error":{"type":"rate_limit_error","message":"Extra usage required"}}`))

		require.Zero(t, accountRepo.rateLimitCalls)
	})

	t.Run("explicit reset header takes precedence over fallback", func(t *testing.T) {
		accountRepo := &v12Wave1RateLimitRepo{}
		svc := NewRateLimitService(accountRepo, nil, &config.Config{}, nil, nil)
		resetAt := time.Now().Add(2 * time.Hour).Truncate(time.Second)
		headers := http.Header{}
		headers.Set("anthropic-ratelimit-unified-reset", strconv.FormatInt(resetAt.Unix(), 10))

		account := &Account{ID: 47, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
		svc.handle429(context.Background(), account, headers, []byte(`{"error":{"type":"rate_limit_error"}}`))

		require.Equal(t, 1, accountRepo.rateLimitCalls)
		require.Equal(t, resetAt, accountRepo.lastRateLimitReset)
	})
}

func TestRateLimit_AntigravityOAuth401RecoveryAndCOW(t *testing.T) {
	t.Run("with refresh_token keeps status active and uses COW on Extra", func(t *testing.T) {
		repo := &v12Wave1RateLimitRepo{}
		svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		originalExtra := map[string]any{"keep": "value"}
		account := &Account{
			ID:       301,
			Platform: PlatformAntigravity,
			Type:     AccountTypeOAuth,
			Status:   StatusActive,
			Credentials: map[string]any{
				"access_token":  "expired-at",
				"refresh_token": "rt-301",
			},
			Extra: originalExtra,
		}

		shouldDisable := svc.HandleUpstreamError(context.Background(), account, http.StatusUnauthorized, http.Header{}, []byte("unauthorized"))

		require.True(t, shouldDisable)
		require.Equal(t, StatusActive, account.Status)
		require.Zero(t, repo.setErrorCalls)
		require.Equal(t, 1, repo.tempUnschedCalls)
		require.Len(t, originalExtra, 1, "must not mutate shared snapshot Extra map in place")
		require.Equal(t, true, account.Extra[antigravityForceTokenRefreshExtraKey])
	})

	t.Run("without refresh_token calls SetError", func(t *testing.T) {
		repo := &v12Wave1RateLimitRepo{}
		svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		account := &Account{
			ID:       302,
			Platform: PlatformAntigravity,
			Type:     AccountTypeOAuth,
			Status:   StatusActive,
			Credentials: map[string]any{
				"access_token": "expired-at",
			},
		}

		shouldDisable := svc.HandleUpstreamError(context.Background(), account, http.StatusUnauthorized, http.Header{}, []byte("unauthorized"))

		require.True(t, shouldDisable)
		require.Equal(t, 1, repo.setErrorCalls)
		require.Zero(t, repo.tempUnschedCalls)
		require.Contains(t, repo.lastErrorMsg, "refresh_token missing")
	})
}

func TestParseOpenCodeGoUsageLimitResetDuration_Boundaries(t *testing.T) {
	tests := []struct {
		name    string
		message string
		want    time.Duration
	}{
		{name: "single seconds", message: "Resets in 45s.", want: 45 * time.Second},
		{name: "single minutes", message: "Resets in 15 mins", want: 15 * time.Minute},
		{name: "single hours", message: "Weekly usage limit reached. Resets in 18 hours.", want: 18 * time.Hour},
		{name: "single days", message: "Weekly usage limit reached. Resets in 2 days.", want: 48 * time.Hour},
		{name: "single weeks", message: "Resets in 1 week.", want: 7 * 24 * time.Hour},
		{name: "composite hr and min", message: "5-hour usage limit reached. Resets in 4hr 59min.", want: 4*time.Hour + 59*time.Minute},
		{name: "full composite", message: "RESETS IN 1w 2d 3h 4m 5s", want: 7*24*time.Hour + 48*time.Hour + 3*time.Hour + 4*time.Minute + 5*time.Second},
		{name: "fractional hours", message: "Resets in 1.5 hours.", want: 90 * time.Minute},
		{name: "missing resets in prefix", message: "Try again in 2 days.", want: 0},
		{name: "zero value rejected", message: "Resets in 0 minutes.", want: 0},
		{name: "unknown unit rejected", message: "Resets in 5 fortnights.", want: 0},
		{name: "overflow rejected", message: "Resets in 99999999999999999999 weeks.", want: 0},
		{name: "empty message", message: "", want: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, parseOpenCodeGoUsageLimitResetDuration(tc.message))
		})
	}

	t.Run("GoUsageLimitError body parsed and unknown error type ignored", func(t *testing.T) {
		before := time.Now()
		got := parseOpenAIRateLimitResetTime([]byte(`{"type":"error","error":{"type":"GoUsageLimitError","message":"5-hour usage limit reached. Resets in 4hr 59min."}}`))
		after := time.Now()
		require.NotNil(t, got)
		actual := time.Unix(*got, 0)
		want := 4*time.Hour + 59*time.Minute
		require.False(t, actual.Before(before.Add(want).Truncate(time.Second)))
		require.False(t, actual.After(after.Add(want)))

		require.Nil(t, parseOpenAIRateLimitResetTime([]byte(`{"error":{"type":"rate_limit_error","message":"Resets in 2 days."}}`)))
	})
}
