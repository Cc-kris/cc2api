package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

// TestIsSuccessfulGrokRateLimitRecoveryStatusBoundaries pins the 2xx window used
// before a rate-limit generation is cleared after a successful request.
func TestIsSuccessfulGrokRateLimitRecoveryStatusBoundaries(t *testing.T) {
	limitedAt := time.Now().UTC().Truncate(time.Second)
	resetAt := limitedAt.Add(time.Hour)
	oauth := &Account{
		ID:               701,
		Platform:         PlatformGrok,
		Type:             AccountTypeOAuth,
		RateLimitedAt:    &limitedAt,
		RateLimitResetAt: &resetAt,
	}

	cases := []struct {
		name   string
		status int
		want   bool
	}{
		{name: "just below 2xx", status: http.StatusOK - 1, want: false},
		{name: "first 2xx", status: http.StatusOK, want: true},
		{name: "last 2xx", status: http.StatusMultipleChoices - 1, want: true},
		{name: "first non-2xx", status: http.StatusMultipleChoices, want: false},
		{name: "rate limited", status: http.StatusTooManyRequests, want: false},
		{name: "zero status", status: 0, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isSuccessfulGrokRateLimitRecovery(oauth, &xai.QuotaSnapshot{StatusCode: tc.status}))
		})
	}

	t.Run("nil snapshot is not recovery", func(t *testing.T) {
		require.False(t, isSuccessfulGrokRateLimitRecovery(oauth, nil))
	})

	t.Run("API key account is not recovery", func(t *testing.T) {
		apiKey := *oauth
		apiKey.Type = AccountTypeAPIKey
		require.False(t, isSuccessfulGrokRateLimitRecovery(&apiKey, &xai.QuotaSnapshot{StatusCode: http.StatusOK}))
	})

	t.Run("missing observed generation is not recovery", func(t *testing.T) {
		noLimit := *oauth
		noLimit.RateLimitedAt = nil
		require.False(t, isSuccessfulGrokRateLimitRecovery(&noLimit, &xai.QuotaSnapshot{StatusCode: http.StatusOK}))

		noReset := *oauth
		noReset.RateLimitResetAt = nil
		require.False(t, isSuccessfulGrokRateLimitRecovery(&noReset, &xai.QuotaSnapshot{StatusCode: http.StatusOK}))
	})
}
