package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func newAPIKeyConcurrencyTestCache(t *testing.T, slotTTLMinutes int) (*concurrencyCache, *miniredis.Miniredis, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	raw := NewConcurrencyCache(rdb, slotTTLMinutes, slotTTLMinutes*60)
	cache, ok := raw.(*concurrencyCache)
	require.True(t, ok)
	var _ service.APIKeyConcurrencyCache = cache
	return cache, mr, rdb
}

func TestConcurrencyCache_APIKeySlot_TrackReleaseBatchAndTTL(t *testing.T) {
	ctx := context.Background()
	cache, mr, rdb := newAPIKeyConcurrencyTestCache(t, 15)

	apiKeyID := int64(300)
	emptyAPIKeyID := int64(301)
	wantKey := "concurrency:apikey:300"

	require.NoError(t, cache.TrackAPIKeySlot(ctx, apiKeyID, "req-1"))
	require.NoError(t, cache.TrackAPIKeySlot(ctx, apiKeyID, "req-2"))
	require.True(t, mr.Exists(wantKey), "expected Redis key %s", wantKey)

	ttl := mr.TTL(wantKey)
	require.Greater(t, ttl, time.Duration(0))
	require.LessOrEqual(t, ttl, 15*time.Minute)

	counts, err := cache.GetAPIKeyConcurrencyBatch(ctx, []int64{apiKeyID, emptyAPIKeyID})
	require.NoError(t, err)
	require.Equal(t, map[int64]int{apiKeyID: 2, emptyAPIKeyID: 0}, counts)

	require.NoError(t, cache.ReleaseAPIKeySlot(ctx, apiKeyID, "req-1"))
	counts, err = cache.GetAPIKeyConcurrencyBatch(ctx, []int64{apiKeyID})
	require.NoError(t, err)
	require.Equal(t, 1, counts[apiKeyID])

	// Simulate an expired member older than slotTTLSeconds and verify batch read prunes it.
	now, err := rdb.Time(ctx).Result()
	require.NoError(t, err)
	expiredScore := float64(now.Unix() - int64(cache.slotTTLSeconds) - 10)
	require.NoError(t, rdb.ZAdd(ctx, wantKey, redis.Z{Score: expiredScore, Member: "stale-req"}).Err())

	counts, err = cache.GetAPIKeyConcurrencyBatch(ctx, []int64{apiKeyID})
	require.NoError(t, err)
	require.Equal(t, 1, counts[apiKeyID])

	require.NoError(t, cache.ReleaseAPIKeySlot(ctx, apiKeyID, "req-2"))
	counts, err = cache.GetAPIKeyConcurrencyBatch(ctx, []int64{apiKeyID})
	require.NoError(t, err)
	require.Equal(t, 0, counts[apiKeyID])
}

func TestConcurrencyCache_CleanupStaleProcessSlots_SkipsStatsOnlyAPIKeySlots(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newAPIKeyConcurrencyTestCache(t, 15)

	// API Key slots are stats-only and self-heal via score pruning and TTL;
	// CleanupStaleProcessSlots operates on account/user active indexes rather than scanning concurrency:apikey:*.
	apiKeyKey := "concurrency:apikey:903"
	now, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)
	require.NoError(t, rdb.ZAdd(ctx, apiKeyKey,
		redis.Z{Score: float64(now), Member: "oldproc-3"},
		redis.Z{Score: float64(now), Member: "keep-3"},
	).Err())

	require.NoError(t, cache.CleanupStaleProcessSlots(ctx, "keep-"))

	members, err := rdb.ZRange(ctx, apiKeyKey, 0, -1).Result()
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"keep-3", "oldproc-3"}, members)
}
