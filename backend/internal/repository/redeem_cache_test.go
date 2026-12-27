//go:build unit

package repository

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestRedeemRateLimitKey(t *testing.T) {
	tests := []struct {
		name     string
		userID   int64
		expected string
	}{
		{
			name:     "normal_user_id",
			userID:   123,
			expected: "redeem:ratelimit:v2:123",
		},
		{
			name:     "zero_user_id",
			userID:   0,
			expected: "redeem:ratelimit:v2:0",
		},
		{
			name:     "negative_user_id",
			userID:   -1,
			expected: "redeem:ratelimit:v2:-1",
		},
		{
			name:     "max_int64",
			userID:   math.MaxInt64,
			expected: "redeem:ratelimit:v2:9223372036854775807",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := redeemRateLimitKey(tc.userID)
			require.Equal(t, tc.expected, got)
		})
	}
}

func TestRedeemLockKey(t *testing.T) {
	tests := []struct {
		name     string
		code     string
		expected string
	}{
		{
			name:     "normal_code",
			code:     "ABC123",
			expected: "redeem:lock:ABC123",
		},
		{
			name:     "empty_code",
			code:     "",
			expected: "redeem:lock:",
		},
		{
			name:     "code_with_special_chars",
			code:     "CODE-2024:test",
			expected: "redeem:lock:CODE-2024:test",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := redeemLockKey(tc.code)
			require.Equal(t, tc.expected, got)
		})
	}
}

func TestRedeemCache_GetRedeemAttemptCountRepairsMissingTTLWithoutIncrement(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache := NewRedeemCache(rdb)
	ctx := context.Background()
	userID := int64(42)
	key := redeemRateLimitKey(userID)

	// Missing key returns 0 without creating it.
	count, err := cache.GetRedeemAttemptCount(ctx, userID)
	require.NoError(t, err)
	require.Equal(t, 0, count)
	require.False(t, mr.Exists(key))

	// Seed a permanently-locked key (count = 30, PTTL == -1 / no TTL).
	require.NoError(t, mr.Set(key, "30"))
	require.Equal(t, time.Duration(0), mr.TTL(key), "key should start with no TTL")

	count, err = cache.GetRedeemAttemptCount(ctx, userID)
	require.NoError(t, err)
	require.Equal(t, 30, count, "read check must return exact count without incrementing")

	repairedTTL := mr.TTL(key)
	require.Greater(t, repairedTTL, 9*time.Minute, "missing TTL must be repaired to fixed window")
	require.LessOrEqual(t, repairedTTL, redeemRateLimitWindow)

	// Existing TTL must be preserved (fixed window, not sliding).
	mr.SetTTL(key, 2*time.Minute)
	count, err = cache.GetRedeemAttemptCount(ctx, userID)
	require.NoError(t, err)
	require.Equal(t, 30, count)
	require.LessOrEqual(t, mr.TTL(key), 2*time.Minute, "existing TTL must not be extended on read")
}
