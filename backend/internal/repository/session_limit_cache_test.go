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
