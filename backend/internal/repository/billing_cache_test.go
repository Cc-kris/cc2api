//go:build unit

package repository

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestBillingBalanceKey(t *testing.T) {
	tests := []struct {
		name     string
		userID   int64
		expected string
	}{
		{
			name:     "normal_user_id",
			userID:   123,
			expected: "billing:balance:123",
		},
		{
			name:     "zero_user_id",
			userID:   0,
			expected: "billing:balance:0",
		},
		{
			name:     "negative_user_id",
			userID:   -1,
			expected: "billing:balance:-1",
		},
		{
			name:     "max_int64",
			userID:   math.MaxInt64,
			expected: "billing:balance:9223372036854775807",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := billingBalanceKey(tc.userID)
			require.Equal(t, tc.expected, got)
		})
	}
}

func TestBillingSubKey(t *testing.T) {
	tests := []struct {
		name     string
		userID   int64
		groupID  int64
		expected string
	}{
		{
			name:     "normal_ids",
			userID:   123,
			groupID:  456,
			expected: "billing:sub:123:456",
		},
		{
			name:     "zero_ids",
			userID:   0,
			groupID:  0,
			expected: "billing:sub:0:0",
		},
		{
			name:     "negative_ids",
			userID:   -1,
			groupID:  -2,
			expected: "billing:sub:-1:-2",
		},
		{
			name:     "max_int64_ids",
			userID:   math.MaxInt64,
			groupID:  math.MaxInt64,
			expected: "billing:sub:9223372036854775807:9223372036854775807",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := billingSubKey(tc.userID, tc.groupID)
			require.Equal(t, tc.expected, got)
		})
	}
}

func TestJitteredTTL(t *testing.T) {
	const (
		minTTL = 4*time.Minute + 30*time.Second // 270s = 5min - 30s
		maxTTL = 5*time.Minute + 30*time.Second // 330s = 5min + 30s
	)

	for i := 0; i < 200; i++ {
		ttl := jitteredTTL()
		require.GreaterOrEqual(t, ttl, minTTL, "jitteredTTL() 返回值低于下限: %v", ttl)
		require.LessOrEqual(t, ttl, maxTTL, "jitteredTTL() 返回值超过上限: %v", ttl)
	}
}

func TestJitteredTTL_HasVariation(t *testing.T) {
	// 多次调用应该产生不同的值（验证抖动存在）
	seen := make(map[time.Duration]struct{}, 50)
	for i := 0; i < 50; i++ {
		seen[jitteredTTL()] = struct{}{}
	}
	// 50 次调用中应该至少有 2 个不同的值
	require.Greater(t, len(seen), 1, "jitteredTTL() 应产生不同的 TTL 值")
}

func TestBillingCache_SubscriptionEpochFencesStaleWrite(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache := NewBillingCache(rdb).(*billingCache)
	ctx := context.Background()
	userID := int64(10)
	groupID := int64(20)

	epochBefore, err := cache.GetSubscriptionCacheEpoch(ctx, userID, groupID)
	require.NoError(t, err)
	require.Equal(t, int64(0), epochBefore)

	// Invalidate deletes cached hash and increments the Redis epoch.
	require.NoError(t, cache.InvalidateSubscriptionCache(ctx, userID, groupID))

	epochTTL := mr.TTL(billingSubEpochKey(userID, groupID))
	require.GreaterOrEqual(t, epochTTL, 24*time.Hour, "epoch key TTL must be >= 24h to outlive any queued write")

	epochAfter, err := cache.GetSubscriptionCacheEpoch(ctx, userID, groupID)
	require.NoError(t, err)
	require.Equal(t, int64(1), epochAfter)

	// Delayed write-back carrying pre-invalidation epoch must be refused.
	stale := &service.SubscriptionCacheData{
		Status:       service.SubscriptionStatusActive,
		ExpiresAt:    time.Now().Add(time.Hour).Truncate(time.Second),
		DailyUsage:   1.25,
		WeeklyUsage:  2.5,
		MonthlyUsage: 3.75,
		Version:      1,
	}
	require.NoError(t, cache.SetSubscriptionCacheIfEpoch(ctx, userID, groupID, stale, epochBefore))
	_, err = cache.GetSubscriptionCache(ctx, userID, groupID)
	require.ErrorIs(t, err, redis.Nil, "stale epoch write must not repopulate Redis subscription cache")

	// Fresh load carrying post-invalidation epoch succeeds.
	fresh := &service.SubscriptionCacheData{
		Status:       service.SubscriptionStatusActive,
		ExpiresAt:    time.Now().Add(2 * time.Hour).Truncate(time.Second),
		DailyUsage:   0,
		WeeklyUsage:  0,
		MonthlyUsage: 0,
		Version:      2,
	}
	require.NoError(t, cache.SetSubscriptionCacheIfEpoch(ctx, userID, groupID, fresh, epochAfter))
	got, err := cache.GetSubscriptionCache(ctx, userID, groupID)
	require.NoError(t, err)
	require.Equal(t, fresh.Status, got.Status)
	require.Equal(t, fresh.Version, got.Version)
}
