package repository

import (
	"context"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestConcurrencyCache_WSIngressLeaseLifecycleAndActiveIndex_V12R65(t *testing.T) {
	ctx := context.Background()
	cache, mr, rdb := newConcurrencyIndexTestCache(t, 15, 900)

	const apiKeyID = int64(4201)

	// Acquire up to cap=2.
	ok, err := cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "lease-1", 60)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "lease-2", 60)
	require.NoError(t, err)
	require.True(t, ok)

	// Cap exceeded rejects 3rd concurrent lease.
	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "lease-3", 60)
	require.NoError(t, err)
	require.False(t, ok)

	// Active index contains apiKeyID.
	_, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, "4201").Result()
	require.NoError(t, err)

	// Refresh extends existing lease and returns false for unknown lease.
	refreshed, err := cache.RefreshWSIngressSlot(ctx, apiKeyID, "lease-1", 60)
	require.NoError(t, err)
	require.True(t, refreshed)

	refreshed, err = cache.RefreshWSIngressSlot(ctx, apiKeyID, "missing-lease", 60)
	require.NoError(t, err)
	require.False(t, refreshed)

	// Release one slot frees capacity for lease-3 while keeping active index alive.
	require.NoError(t, cache.ReleaseWSIngressSlot(ctx, apiKeyID, "lease-1"))
	_, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, "4201").Result()
	require.NoError(t, err)

	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "lease-3", 60)
	require.NoError(t, err)
	require.True(t, ok)

	// Releasing all remaining slots removes apiKeyID from active index.
	require.NoError(t, cache.ReleaseWSIngressSlot(ctx, apiKeyID, "lease-2"))
	require.NoError(t, cache.ReleaseWSIngressSlot(ctx, apiKeyID, "lease-3"))
	// Extra release is idempotent and never errors.
	require.NoError(t, cache.ReleaseWSIngressSlot(ctx, apiKeyID, "lease-3"))

	_, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, "4201").Result()
	require.ErrorIs(t, err, redis.Nil)

	// Expiration test: miniredis fast-forward expires slot and allows new acquire + index reconciliation.
	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 1, "lease-exp", 2)
	require.NoError(t, err)
	require.True(t, ok)

	mr.FastForward(5 * time.Second)
	refreshed, err = cache.RefreshWSIngressSlot(ctx, apiKeyID, "lease-exp", 60)
	require.NoError(t, err)
	require.False(t, refreshed, "expired lease must fail refresh so renewer triggers lease loss")

	require.NoError(t, cache.CleanupExpiredAccountSlotKeys(ctx))
	_, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, "4201").Result()
	require.ErrorIs(t, err, redis.Nil, "expired WS ingress active index member must be reconciled")

	// Stale process cleanup removes dead process prefix slots while preserving live prefix slots.
	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 4, "deadproc:lease-a", 60)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 4, "liveproc:lease-b", 60)
	require.NoError(t, err)
	require.True(t, ok)

	require.NoError(t, cache.CleanupStaleProcessSlots(ctx, "liveproc:"))
	refreshedDead, err := cache.RefreshWSIngressSlot(ctx, apiKeyID, "deadproc:lease-a", 60)
	require.NoError(t, err)
	require.False(t, refreshedDead, "dead process WS ingress slot must be cleaned up")
	refreshedLive, err := cache.RefreshWSIngressSlot(ctx, apiKeyID, "liveproc:lease-b", 60)
	require.NoError(t, err)
	require.True(t, refreshedLive, "live process WS ingress slot must remain active")
}
