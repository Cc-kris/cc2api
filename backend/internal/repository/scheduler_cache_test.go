package repository

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestSchedulerCache_MetadataKeepsModelRateLimitsAndProArgonIsolation(t *testing.T) {
	t.Run("keeps model_rate_limits and strips unused fields", func(t *testing.T) {
		account := service.Account{
			ID:       90,
			Platform: service.PlatformAntigravity,
			Extra: map[string]any{
				"model_rate_limits": map[string]any{
					"gemini-3-flash": map[string]any{
						"rate_limit_reset_at": "2026-05-30T10:10:00Z",
					},
					"antigravity:gemini": map[string]any{
						"rate_limit_reset_at": "2026-05-30T10:10:00Z",
					},
				},
				"unused_large_field": "drop-me",
			},
		}

		got := buildSchedulerMetadataAccount(account)

		limits, ok := got.Extra["model_rate_limits"].(map[string]any)
		require.True(t, ok)
		require.Contains(t, limits, "gemini-3-flash")
		require.Contains(t, limits, "antigravity:gemini")
		require.Nil(t, got.Extra["unused_large_field"])
	})

	t.Run("keeps Pro Argon quota isolation without leaking secrets", func(t *testing.T) {
		account := service.Account{
			ID: 25, Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Schedulable: true,
			Credentials: map[string]any{
				"plan_type": "Pro", "access_token": "secret-access-token", "refresh_token": "secret-refresh-token",
			},
			Extra: map[string]any{
				"model_rate_limits": map[string]any{
					"antigravity:gemini:argon": map[string]any{
						"rate_limit_reset_at": time.Now().Add(time.Hour).Format(time.RFC3339),
					},
				},
			},
		}
		_, payload, err := marshalSchedulerCacheAccount(account)
		require.NoError(t, err)
		var metadata service.Account
		require.NoError(t, json.Unmarshal(payload, &metadata))
		require.Equal(t, "Pro", metadata.GetCredential("plan_type"))
		require.Empty(t, metadata.GetCredential("access_token"))
		require.Empty(t, metadata.GetCredential("refresh_token"))
		require.False(t, metadata.IsSchedulableForModel("gemini-4-argon-low"))
		require.Positive(t, metadata.GetRateLimitRemainingTime("gemini-4-argon-low"))
		require.True(t, metadata.IsSchedulableForModel("gemini-3.8-flash"))
		require.Zero(t, metadata.GetRateLimitRemainingTime("gemini-3.8-flash"))
	})
}
