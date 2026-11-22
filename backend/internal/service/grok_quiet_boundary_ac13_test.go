package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

func TestGrokRateLimitResetAtForAccountQuietPeriodExactBoundaryStillAdapts(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	previousReset := now.Add(-grokRateLimitBackoffQuietPeriod)
	previousLimited := previousReset.Add(-grokRateLimitSustainedCooldown)
	account := &Account{
		ID:               633,
		Platform:         PlatformGrok,
		Type:             AccountTypeOAuth,
		RateLimitedAt:    &previousLimited,
		RateLimitResetAt: &previousReset,
	}
	snapshot := &xai.QuotaSnapshot{
		StatusCode: http.StatusTooManyRequests,
		UpdatedAt:  now.Format(time.RFC3339),
	}

	resetAt, limited := grokRateLimitResetAtForAccount(account, snapshot, now)

	require.True(t, limited)
	require.Equal(t, now.Add(grokRateLimitMaxAdaptiveCooldown), resetAt, "a repeat exactly at the quiet boundary keeps the previous adaptive tier")
}
