package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestSessionLimitCache_LuaTimeScriptsAndLifecycle(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	now := time.Now().UTC().Truncate(time.Second)
	mr.SetTime(now)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache := NewSessionLimitCache(rdb, 5)
	idleTimeout := 2 * time.Minute

	allowed, err := cache.RegisterSession(ctx, 101, "sess-1", 2, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)

	allowed, err = cache.RegisterSession(ctx, 101, "sess-2", 2, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)

	// Reached maxSessions=2 -> reject new session, allow existing session refresh.
	allowed, err = cache.RegisterSession(ctx, 101, "sess-3", 2, idleTimeout)
	require.NoError(t, err)
	require.False(t, allowed)

	allowed, err = cache.RegisterSession(ctx, 101, "sess-1", 2, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)

	active, err := cache.IsSessionActive(ctx, 101, "sess-1")
	require.NoError(t, err)
	require.True(t, active)

	count, err := cache.GetActiveSessionCount(ctx, 101)
	require.NoError(t, err)
	require.Equal(t, 2, count)

	// Advance past idleTimeout=2m for sess-2, refresh sess-1 before expiry.
	now = now.Add(90 * time.Second)
	mr.SetTime(now)
	mr.FastForward(90 * time.Second)
	require.NoError(t, cache.RefreshSession(ctx, 101, "sess-1", idleTimeout))
	now = now.Add(45 * time.Second)
	mr.SetTime(now)
	mr.FastForward(45 * time.Second)

	counts, err := cache.GetActiveSessionCountBatch(ctx, []int64{101}, map[int64]time.Duration{101: idleTimeout})
	require.NoError(t, err)
	require.Equal(t, 1, counts[101])

	// Advance past default 5m timeout -> sess-1 becomes inactive.
	now = now.Add(6 * time.Minute)
	mr.SetTime(now)
	mr.FastForward(6 * time.Minute)
	active, err = cache.IsSessionActive(ctx, 101, "sess-1")
	require.NoError(t, err)
	require.False(t, active)
}

func TestSessionLimitCache_UnregisterSession_FreesSlotForNewSession(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache := NewSessionLimitCache(rdb, 5)
	const accountID = int64(201)
	idleTimeout := 5 * time.Minute

	allowed, err := cache.RegisterSession(ctx, accountID, "session-A", 1, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)

	allowed, err = cache.RegisterSession(ctx, accountID, "session-B", 1, idleTimeout)
	require.NoError(t, err)
	require.False(t, allowed)

	require.NoError(t, cache.UnregisterSession(ctx, accountID, "session-A"))

	allowed, err = cache.RegisterSession(ctx, accountID, "session-B", 1, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)

	count, err := cache.GetActiveSessionCount(ctx, accountID)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

func TestSessionLimitCache_UnregisterSession_IdempotentAndIsolated(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache := NewSessionLimitCache(rdb, 5)
	const accountID = int64(202)
	idleTimeout := 5 * time.Minute

	require.NoError(t, cache.UnregisterSession(ctx, accountID, "missing"))
	require.NoError(t, cache.UnregisterSession(ctx, accountID, "missing"))
	require.NoError(t, cache.UnregisterSession(ctx, accountID, ""))

	for _, sid := range []string{"session-A", "session-B"} {
		allowed, err := cache.RegisterSession(ctx, accountID, sid, 2, idleTimeout)
		require.NoError(t, err)
		require.True(t, allowed)
	}

	require.NoError(t, cache.UnregisterSession(ctx, accountID, "session-A"))

	active, err := cache.IsSessionActive(ctx, accountID, "session-A")
	require.NoError(t, err)
	require.False(t, active)

	active, err = cache.IsSessionActive(ctx, accountID, "session-B")
	require.NoError(t, err)
	require.True(t, active)
}
